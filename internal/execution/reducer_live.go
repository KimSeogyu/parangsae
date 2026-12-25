package execution

import (
	"context"
	"fmt"
	"maps"
	"time"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type singleHost struct {
	cfg           SingleRealmConfig
	realmDir      string
	reg           *spec.Registry
	interner      spec.MutableInterner
	state         *runtime.RuntimeState
	wal           *FramedLog
	header        WALHeader
	ports         VenuePorts
	watchdog      *Watchdog
	metaCache     *SessionMetaCache
	receipt       forward.ReceiptPayloadV2
	lastReconcile map[spec.Realm]int64
	nonces        map[spec.VenueID]uint64
	cancelRetry   map[string]*cancelRetryState
	lastCompactUs int64
	startAvailUs  int64
	clockOffsetUs int64
	onchain       *OnChainCLOBTracker
	nowFn         func() int64
	ipc           *RealmIPCServer
}

func RunLiveSingleRealm(ctx context.Context, cfg SingleRealmConfig) error {
	if err := validateSingleRealmConfig(cfg); err != nil {
		return err
	}
	reg, err := loadConfigRegistry(cfg.SpecDir, cfg.Registry)
	if err != nil {
		return err
	}
	if _, err := validateRealmUniverse(cfg.Realm, reg, cfg.Universe); err != nil {
		return err
	}
	realmDir := RealmDir(cfg.RealmRoot, cfg.Realm)
	if err := CheckHedgeGroupRefAbsent(realmDir); err != nil {
		return err
	}
	if err := EnsureRealmDirs(realmDir); err != nil {
		return err
	}
	lock, err := AcquireRealmLock(realmDir)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()
	if cfg.BootstrapFromBroker {
		if err := CheckRealmEmptyForBootstrap(realmDir); err != nil {
			return err
		}
	}
	h, err := initSingleHost(ctx, cfg, realmDir, reg)
	if err != nil {
		return err
	}
	defer func() {
		if h.ipc != nil {
			_ = h.ipc.Close()
		}
		_ = h.wal.Close()
	}()
	return h.runLoop(ctx)
}

func validateSingleRealmConfig(cfg SingleRealmConfig) error {
	if cfg.RealmRoot == "" || (cfg.SpecDir == "" && cfg.Registry == nil) || cfg.PortFactory == nil || cfg.StrategyFactory == nil {
		return UsageError("missing required SingleRealmConfig field")
	}
	if !cfg.SelectsByFilings && len(cfg.Universe) == 0 {
		return UsageError("universe cannot be empty unless SelectsByFilings is true")
	}
	return nil
}

func validateRealmUniverse(realm spec.Realm, reg *spec.Registry, ids []spec.InstrumentID) (spec.MarketType, error) {
	if len(ids) == 0 {
		return "", nil
	}
	if realm.VenueID != spec.VenueIDBinance {
		return ids[0].MarketType, nil
	}
	return validateBinanceUniverse(reg, ids)
}

func validateBinanceUniverse(reg *spec.Registry, ids []spec.InstrumentID) (spec.MarketType, error) {
	quotesByBase := make(map[spec.AssetID]spec.AssetID)
	mkt := ids[0].MarketType
	for _, id := range ids {
		if id.MarketType != mkt {
			return "", UsageError("BINANCE realm cannot mix spot and perp market types")
		}
		base, quote, ok := resolveBinanceBaseQuote(reg, id)
		if !ok {
			continue
		}
		if base == spec.AssetID("BNB") {
			return "", UsageError("BINANCE realm forbids BNB base asset sharing BNB fee pool")
		}
		if prev, seen := quotesByBase[base]; seen && prev != quote {
			return "", UsageError(fmt.Sprintf("BINANCE multi-quote conflict on base %s (%s vs %s)", base, prev, quote))
		}
		quotesByBase[base] = quote
	}
	return mkt, nil
}

func resolveBinanceBaseQuote(reg *spec.Registry, id spec.InstrumentID) (spec.AssetID, spec.AssetID, bool) {
	if reg != nil {
		if inst, err := reg.Instrument(id, ""); err == nil {
			if l, lerr := reg.ListingAt(id, "", 0); lerr == nil && inst.BaseCurrency != "" && l.QuoteAsset != "" {
				return inst.BaseCurrency, l.QuoteAsset, true
			}
		}
	}
	return splitSlashPair(id.NativeSymbol)
}

func splitSlashPair(sym string) (spec.AssetID, spec.AssetID, bool) {
	for i := 0; i < len(sym); i++ {
		if sym[i] == '/' || sym[i] == '-' {
			return spec.AssetID(sym[:i]), spec.AssetID(sym[i+1:]), true
		}
	}
	return "", "", false
}

func initSingleHost(ctx context.Context, cfg SingleRealmConfig, realmDir string, reg *spec.Registry) (*singleHost, error) {
	mkt, err := validateRealmUniverse(cfg.Realm, reg, cfg.Universe)
	if err != nil {
		return nil, err
	}
	ports, err := cfg.PortFactory(cfg.Realm, mkt)
	if err != nil {
		return nil, err
	}
	h := &singleHost{
		cfg: cfg, realmDir: realmDir, reg: reg, ports: ports,
		interner: spec.NewMutableInternerFrom(nil), cancelRetry: make(map[string]*cancelRetryState),
		clockOffsetUs: cfg.ClockOffsetUs,
		nowFn:         func() int64 { return time.Now().UTC().UnixMicro() },
	}
	for _, id := range cfg.Universe {
		h.interner.Intern(id, cfg.Boards[id])
	}
	if err := h.finishInit(ctx); err != nil {
		return nil, err
	}
	return h, nil
}

func (h *singleHost) nowUs() int64 {
	return h.nowFn()
}

func (h *singleHost) finishInit(ctx context.Context) error {
	nowUs := h.nowUs()
	strat := h.cfg.StrategyFactory()
	snap, fresh, err := loadOrCreateFreshSingleSnap(h.realmDir, h.cfg.StrategyID, strat, nowUs)
	if err != nil {
		return err
	}
	verified, err := verifySingleReceipt(h, strat, snap, fresh)
	if err != nil {
		return err
	}
	h.receipt = verified.Payload
	if err := reconcileInitialVenueMeta(ctx, h.ports.Exec, h.reg, metaSyncArgs{interner: h.interner, ids: h.cfg.Universe, nowUs: nowUs}); err != nil {
		return err
	}
	h.header = WALHeader{
		Env: h.cfg.Realm.Env, Venue: h.cfg.Realm.VenueID, Account: h.cfg.Realm.AccountID,
		StrategyID: h.cfg.StrategyID, CanonicalSpecSHA256: h.receipt.CanonicalSpecSHA256,
		StrategyCodeSHA256: h.receipt.StrategyCodeSHA256,
	}
	var bootReq *ledger.BootstrapRequest
	if fresh {
		snap.CanonicalSpecSHA256 = h.header.CanonicalSpecSHA256
		snap.StrategyCodeSHA256 = h.header.StrategyCodeSHA256
		bootReq, err = h.prepareFreshBootstrap(ctx, nowUs)
		if err != nil {
			return err
		}
	}
	wal, recs, err := setupSingleWALAndState(h.realmDir, snap, h.header, fresh)
	if err != nil {
		return err
	}
	h.wal = wal
	if err := h.initRuntimeAndWatchdog(snap, recs, fresh, nowUs); err != nil {
		_ = h.wal.Close()
		return err
	}
	if err := h.bootstrapOrRecover(ctx, bootReq, nowUs); err != nil {
		_ = h.wal.Close()
		return err
	}
	h.ipc, err = StartRealmIPC(RealmSockPath(h.realmDir), func(req IPCFlattenRequest) IPCFlattenResponse {
		return h.handleOnlineIPCFlatten(ctx, req)
	})
	if err != nil {
		_ = h.wal.Close()
		return err
	}
	return nil
}

func (h *singleHost) initRuntimeAndWatchdog(snap RealmSnapshot, recs []WALRecord, fresh bool, nowUs int64) error {
	st, err := buildSingleRuntimeState(singleStateReq{cfg: h.cfg, reg: h.reg, interner: h.interner, snap: snap, fresh: fresh})
	if err != nil {
		return err
	}
	if err := replaySingleRealmStep1(st, h.interner, recs); err != nil {
		return err
	}
	venue, err := h.reg.Venue(h.cfg.Realm.VenueID)
	if err != nil {
		return err
	}
	wd, err := NewWatchdog(venue, h.cfg.MaxDailyLoss)
	if err != nil {
		return err
	}
	nonces := maps.Clone(snap.LastNonceByVenue)
	if nonces == nil {
		nonces = make(map[spec.VenueID]uint64)
	}
	onchain := NewOnChainCLOBTracker(0, "", 0)
	onchain.RestoreFromStep1(snap, recs, h.cfg.Realm.VenueID, nowUs)
	nonces[h.cfg.Realm.VenueID] = max(nonces[h.cfg.Realm.VenueID], onchain.LastNonce())
	h.state = st
	h.watchdog = wd
	h.onchain = onchain
	h.lastReconcile = restoreLastReconciledLedgerUs(snap, st)
	h.nonces = nonces
	h.lastCompactUs = nowUs
	h.startAvailUs = snap.LastAvailUs
	if h.cfg.SelectsByFilings {
		h.metaCache = NewSessionMetaCache(h.ports.Exec, h.reg, h.interner, h.receipt.CostModel.JudgedTemplateFloors)
	}
	return nil
}

func (h *singleHost) prepareFreshBootstrap(ctx context.Context, nowUs int64) (*ledger.BootstrapRequest, error) {
	if !h.cfg.BootstrapFromBroker {
		return nil, VerifyBrokerFlatWhenNotBootstrapping(ctx, h.ports.Exec, h.cfg.Universe)
	}
	req, _, err := BuildBootstrapFromBroker(ctx, h.ports.Exec, BootstrapBuildReq{
		Realm: h.cfg.Realm, DefaultSleeveID: "DEFAULT", Universe: h.cfg.Universe,
		Boards: h.cfg.Boards, Registry: h.reg, AssetSpecProvider: h.cfg.AssetSpecProvider, NowUs: nowUs,
	})
	if err != nil {
		return nil, err
	}
	if err := checkBootstrapReceiptCap(h.receipt, h.cfg.Realm.VenueID, h.cfg.Universe, req.SettledBalances); err != nil {
		return nil, err
	}
	return &req, nil
}

func (h *singleHost) bootstrapOrRecover(ctx context.Context, bootReq *ledger.BootstrapRequest, nowUs int64) error {
	if bootReq != nil {
		f, err := buildBootstrapLedgerFact(*bootReq, nowUs, fmt.Sprintf("bootstrap:%s", h.cfg.Realm))
		if err != nil {
			return err
		}
		if err := h.commitAndStepControl(f, WALKindLedgerEvent, spec.StateNone); err != nil {
			return err
		}
	}
	step2 := h.newStep2Context()
	if err := RunStep2Reconcile(ctx, step2); err != nil {
		return err
	}
	h.clockOffsetUs = step2.ClockOffsetUs
	if h.onchain != nil && h.onchain.LastNonce() > h.nonces[h.cfg.Realm.VenueID] {
		h.nonces[h.cfg.Realm.VenueID] = h.onchain.LastNonce()
	}
	if err := h.handleResetHaltIfRequested(nowUs); err != nil {
		return err
	}
	return h.runStep3AndStartWatchdog(ctx, nowUs)
}

func (h *singleHost) handleResetHaltIfRequested(nowUs int64) error {
	if !h.cfg.ResetHalt || !h.state.IsHalted(h.cfg.Realm) {
		return nil
	}
	reasons := h.state.HaltReasons(h.cfg.Realm)
	if reasons&runtime.HaltReconcileUnknown != 0 {
		return UsageError("--reset-halt refused while unresolved unknown orders exist")
	}
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, ReasonCode: "halt_cleared",
		RealmKey: h.cfg.Realm.String(),
	})
	return h.commitAndStepControl(f, WALKindHalt, spec.StateNone)
}
