package execution

import (
	"context"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type groupIPCReq struct {
	req    IPCFlattenRequest
	respCh chan IPCFlattenResponse
}

type groupHost struct {
	cfg            HedgeGroupLiveConfig
	doc            HedgeGroupConfigDoc
	groupDir       string
	primary        spec.Realm
	realms         []spec.Realm
	reg            *spec.Registry
	interner       spec.MutableInterner
	state          *runtime.RuntimeState
	wal            *FramedLog
	header         WALHeader
	ports          map[spec.Realm]VenuePorts
	watchdogs      map[spec.Realm]*Watchdog
	metaCaches     map[spec.Realm]*SessionMetaCache
	receipt        *forward.VerifiedReceiptV2
	coord          CoordinatorSnapshot
	lastCoordBytes string
	lastReconcile  map[spec.Realm]int64
	clockOffsets   map[spec.Realm]int64
	onchain        map[spec.VenueID]*OnChainCLOBTracker
	nonces         map[spec.VenueID]uint64
	prevSpotQty    map[string]fixed.Int128
	pendingLiqU    map[string]string
	ingestSeq      uint64
	lastCompactUs  int64
	startAvailUs   int64
	nowFn          func() int64
	ipcs           []*RealmIPCServer
	ipcCh          chan groupIPCReq
}

type groupHostInitReq struct {
	cfg      HedgeGroupLiveConfig
	doc      HedgeGroupConfigDoc
	groupDir string
	realms   []spec.Realm
	reg      *spec.Registry
}

func RunLiveHedgeGroup(ctx context.Context, cfg HedgeGroupLiveConfig) error {
	if err := validateHedgeGroupLiveCfg(cfg); err != nil {
		return err
	}
	reg, err := loadConfigRegistry(cfg.SpecDir, cfg.Registry)
	if err != nil {
		return err
	}
	doc, err := ParseHedgeGroupConfig(cfg.HedgeGroupPath, cfg.Env)
	if err != nil {
		return err
	}
	nowUs := time.Now().UTC().UnixMicro()
	if err := validateHedgeGroupRegistryRules(doc, reg, nowUs); err != nil {
		return err
	}
	groupDir := HedgeGroupDir(cfg.RealmRoot, cfg.Env, doc.HedgeGroupID)
	realms := groupSortedRealms(doc)
	locks, err := AcquireHedgeGroupLocks(groupDir, cfg.RealmRoot, realms)
	if err != nil {
		return err
	}
	defer func() { _ = locks.Release() }()
	h, err := initGroupHost(ctx, groupHostInitReq{cfg: cfg, doc: doc, groupDir: groupDir, realms: realms, reg: reg})
	if err != nil {
		return err
	}
	defer func() {
		closeMemberIPCServers(h.ipcs)
		_ = h.wal.Close()
	}()
	return h.runLoop(ctx)
}

func validateHedgeGroupLiveCfg(cfg HedgeGroupLiveConfig) error {
	if !cfg.Env.Valid() || cfg.RealmRoot == "" || (cfg.SpecDir == "" && cfg.Registry == nil) ||
		cfg.HedgeGroupPath == "" || cfg.StrategyID == "" || cfg.StrategyFactory == nil || cfg.PortFactory == nil {
		return UsageError("missing required HedgeGroupLiveConfig field")
	}
	return nil
}

func initGroupHost(ctx context.Context, r groupHostInitReq) (*groupHost, error) {
	h := &groupHost{
		cfg: r.cfg, doc: r.doc, groupDir: r.groupDir, primary: r.realms[0], realms: r.realms, reg: r.reg,
		interner: spec.NewMutableInternerFrom(nil), ports: make(map[spec.Realm]VenuePorts, len(r.realms)),
		watchdogs: make(map[spec.Realm]*Watchdog, len(r.realms)), metaCaches: make(map[spec.Realm]*SessionMetaCache),
		lastReconcile: make(map[spec.Realm]int64), clockOffsets: make(map[spec.Realm]int64),
		onchain: make(map[spec.VenueID]*OnChainCLOBTracker), nonces: make(map[spec.VenueID]uint64),
		prevSpotQty: make(map[string]fixed.Int128), pendingLiqU: make(map[string]string),
		nowFn: func() int64 { return time.Now().UTC().UnixMicro() },
		ipcCh: make(chan groupIPCReq, 8),
	}
	if err := h.preparePortsAndRefs(ctx); err != nil {
		return nil, err
	}
	if err := h.finishGroupInit(ctx); err != nil {
		return nil, err
	}
	return h, nil
}

func (h *groupHost) preparePortsAndRefs(ctx context.Context) error {
	if h.cfg.BootstrapFromBroker {
		dirs := make([]string, 0, len(h.realms))
		for _, r := range h.realms {
			dirs = append(dirs, RealmDir(h.cfg.RealmRoot, r))
		}
		if err := CheckHedgeGroupEmptyForBootstrap(h.groupDir, dirs); err != nil {
			return err
		}
	}
	if err := verifyMemberRefsForGroup(h.cfg.RealmRoot, h.realms, h.doc.HedgeGroupID); err != nil {
		return err
	}
	byRealm := legsByRealm(h.doc)
	nowUs := h.nowFn()
	for _, r := range h.realms {
		ids := legIDs(byRealm[r])
		ports, err := h.cfg.PortFactory(r, ids[0].MarketType)
		if err != nil {
			return err
		}
		h.ports[r] = ports
		for _, leg := range byRealm[r] {
			h.interner.Intern(leg.InstrumentID, leg.Board)
		}
		if err := reconcileInitialVenueMeta(ctx, ports.Exec, h.reg, metaSyncArgs{
			interner: h.interner, ids: ids, nowUs: nowUs,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (h *groupHost) finishGroupInit(ctx context.Context) error {
	nowUs := h.nowFn()
	strat := h.cfg.StrategyFactory()
	snap, fresh, err := loadOrCreateFreshGroupSnap(groupSnapLoadReq{
		groupDir: h.groupDir, strategyID: h.cfg.StrategyID, groupID: h.doc.HedgeGroupID, strat: strat, nowUs: nowUs,
	})
	if err != nil {
		return err
	}
	if err := h.verifyGroupReceipt(groupReceiptArgs{strat: strat, snap: snap, fresh: fresh, nowUs: nowUs}); err != nil {
		return err
	}
	var bootReqs []ledger.BootstrapRequest
	if fresh {
		bootReqs, err = h.prepareFreshGroupBootstraps(ctx, strat, snap, nowUs)
		if err != nil {
			return err
		}
	}
	if err := bindMemberRefsForGroup(memberBindArgs{
		realmRoot: h.cfg.RealmRoot, groupDir: h.groupDir, groupID: h.doc.HedgeGroupID, realms: h.realms, nowUs: nowUs,
	}); err != nil {
		return err
	}
	return h.openGroupWALAndRecover(ctx, groupWALOpenRecoverArgs{snap: snap, fresh: fresh, bootReqs: bootReqs, nowUs: nowUs})
}

type groupReceiptArgs struct {
	strat runtime.Strategy
	snap  RealmSnapshot
	fresh bool
	caps  map[spec.Realm]map[spec.AssetID]fixed.Int128
	fx    map[string]runtime.FXSnapshot
	nowUs int64
}

func (h *groupHost) verifyGroupReceipt(a groupReceiptArgs) error {
	if h.cfg.ReceiptPath == "" {
		h.header = WALHeader{
			Magic: walMagicGroup, Env: h.cfg.Env, HedgeGroupID: h.doc.HedgeGroupID,
			StrategyID: h.cfg.StrategyID, CanonicalSpecSHA256: forward.SHA256Bytes([]byte(a.strat.CanonicalSpec())),
			StrategyCodeSHA256: h.cfg.ExpectedVersions.Strategy,
		}
		return nil
	}
	fxMap := a.fx
	if len(fxMap) == 0 {
		fxMap = a.snap.LastFX
	}
	v, err := VerifyHedgeGroupReceiptCompatibility(HedgeGroupReceiptReq{
		ReceiptPath: h.cfg.ReceiptPath, TrialLogPath: h.cfg.TrialLogPath, ExpectedVersions: h.cfg.ExpectedVersions,
		Doc: h.doc, StrategyID: h.cfg.StrategyID, CanonicalSpec: a.strat.CanonicalSpec(),
		AssetClass: h.cfg.AssetClass, SelectsByFilings: h.cfg.SelectsByFilings,
		Registry: h.reg, AssetSpecProvider: h.cfg.AssetSpecProvider,
		MemberInitialCapitals: a.caps, FX: NewFXLookup(fxMap, a.nowUs), IsFreshRealm: a.fresh, NowUs: a.nowUs,
	})
	if err != nil {
		return err
	}
	h.receipt = v
	h.header = WALHeader{
		Magic: walMagicGroup, Env: h.cfg.Env, HedgeGroupID: h.doc.HedgeGroupID,
		StrategyID: h.cfg.StrategyID, CanonicalSpecSHA256: v.Payload.CanonicalSpecSHA256,
		StrategyCodeSHA256: v.Payload.StrategyCodeSHA256,
	}
	return nil
}

func (h *groupHost) prepareFreshGroupBootstraps(ctx context.Context, strat runtime.Strategy, snap RealmSnapshot, nowUs int64) ([]ledger.BootstrapRequest, error) {
	byRealm := legsByRealm(h.doc)
	if !h.cfg.BootstrapFromBroker {
		for _, r := range h.realms {
			if err := VerifyBrokerFlatWhenNotBootstrapping(ctx, h.ports[r].Exec, legIDs(byRealm[r])); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	reqs := make([]ledger.BootstrapRequest, 0, len(h.realms))
	caps := make(map[spec.Realm]map[spec.AssetID]fixed.Int128, len(h.realms))
	bootFX := mergeFXSnapshots(snap.LastFX, nil, nowUs)
	for _, r := range h.realms {
		boards := make(map[spec.InstrumentID]spec.Board)
		for _, leg := range byRealm[r] {
			if leg.Board != "" {
				boards[leg.InstrumentID] = leg.Board
			}
		}
		req, bal, err := BuildBootstrapFromBroker(ctx, h.ports[r].Exec, BootstrapBuildReq{
			Realm: r, DefaultSleeveID: h.doc.Legs[0].SleeveID, Universe: legIDs(byRealm[r]),
			Boards: boards, Registry: h.reg, AssetSpecProvider: h.cfg.AssetSpecProvider, NowUs: nowUs,
		})
		if err != nil {
			return nil, err
		}
		reqs = append(reqs, req)
		caps[r] = req.SettledBalances
		bootFX = mergeFXSnapshots(bootFX, bal.FX, nowUs)
	}
	if err := h.verifyGroupReceipt(groupReceiptArgs{strat: strat, snap: snap, fresh: true, caps: caps, fx: bootFX, nowUs: nowUs}); err != nil {
		return nil, err
	}
	return reqs, nil
}

func mergeFXSnapshots(dst map[string]runtime.FXSnapshot, src map[string]FXReport, nowUs int64) map[string]runtime.FXSnapshot {
	out := make(map[string]runtime.FXSnapshot, len(dst)+len(src))
	for k, v := range dst {
		out[k] = v
	}
	for pair, r := range src {
		ts := r.TsUtcUs
		if ts == 0 {
			ts = nowUs
		}
		out[pair] = runtime.FXSnapshot{Rate: r.Rate, TsUtcUs: ts}
	}
	return out
}

type groupWALOpenRecoverArgs struct {
	snap     RealmSnapshot
	fresh    bool
	bootReqs []ledger.BootstrapRequest
	nowUs    int64
}

func (h *groupHost) openGroupWALAndRecover(ctx context.Context, a groupWALOpenRecoverArgs) error {
	if a.fresh {
		a.snap.CanonicalSpecSHA256 = h.header.CanonicalSpecSHA256
		a.snap.StrategyCodeSHA256 = h.header.StrategyCodeSHA256
	}
	wal, recs, err := setupGroupWALAndState(groupWALOpenArgs{
		groupDir: h.groupDir, primaryRealm: h.primary, snap: a.snap, expectedHdr: h.header, fresh: a.fresh,
	})
	if err != nil {
		return err
	}
	h.wal = wal
	if err := h.buildGroupRuntimeAndWatchdogs(groupStep1Args{
		snap: a.snap, recs: recs, fresh: a.fresh, nowUs: a.nowUs,
	}); err != nil {
		_ = wal.Close()
		return err
	}
	if err := h.recoverAndBindGroupIPC(ctx, a.bootReqs, a.nowUs); err != nil {
		_ = wal.Close()
		return err
	}
	return nil
}
