package execution

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type multiHost struct {
	cfg           MultiSleeveLiveConfig
	doc           SleevesConfigDoc
	realmDir      string
	reg           *spec.Registry
	host          *MultiSleeveHost
	wal           *FramedLog
	header        WALHeader
	ports         VenuePorts
	metaCaches    map[string]*SessionMetaCache
	receipts      map[string]forward.ReceiptPayloadV2
	lastReconcile map[spec.Realm]int64
	nonces        map[spec.VenueID]uint64
	cancelRetry   map[string]*cancelRetryState
	lastCompactUs int64
	startAvailUs  int64
	nowFn         func() int64
	ipc           *RealmIPCServer
}

func RunLiveMultiSleeve(ctx context.Context, cfg MultiSleeveLiveConfig) error {
	if cfg.RealmRoot == "" || (cfg.SpecDir == "" && cfg.Registry == nil) || cfg.SleevesConfigPath == "" || cfg.PortFactory == nil {
		return UsageError("missing required MultiSleeveLiveConfig field")
	}
	doc, err := ParseSleevesConfig(cfg.SleevesConfigPath, cfg.Realm)
	if err != nil {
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
	m, err := initMultiHost(ctx, cfg, doc, realmDir)
	if err != nil {
		return err
	}
	defer func() {
		if m.ipc != nil {
			_ = m.ipc.Close()
		}
		_ = m.wal.Close()
	}()
	return m.runLoop(ctx)
}

func initMultiHost(ctx context.Context, cfg MultiSleeveLiveConfig, doc SleevesConfigDoc, realmDir string) (*multiHost, error) {
	reg, err := loadConfigRegistry(cfg.SpecDir, cfg.Registry)
	if err != nil {
		return nil, err
	}
	interner := spec.NewMutableInternerFrom(nil)
	msHost, err := NewMultiSleeveHost(cfg.Realm, reg, interner, nil)
	if err != nil {
		return nil, err
	}
	msHost.AlertSink = cfg.AlertSink
	m := &multiHost{
		cfg: cfg, doc: doc, realmDir: realmDir, reg: reg, host: msHost,
		metaCaches: make(map[string]*SessionMetaCache), receipts: make(map[string]forward.ReceiptPayloadV2),
		cancelRetry: make(map[string]*cancelRetryState),
		nowFn:       func() int64 { return time.Now().UTC().UnixMicro() },
	}
	if err := m.finishMultiInit(ctx); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *multiHost) finishMultiInit(ctx context.Context) error {
	nowUs := m.nowFn()
	snap, fresh, err := loadOrCreateFreshMultiSnap(m.realmDir, nowUs)
	if err != nil {
		return err
	}
	if err := m.initSleeves(snap, fresh, nowUs); err != nil {
		return err
	}
	allIDs := m.host.AllInstruments()
	mkt, _ := validateRealmUniverse(m.cfg.Realm, m.reg, allIDs)
	ports, err := m.cfg.PortFactory(m.cfg.Realm, mkt)
	if err != nil {
		return err
	}
	m.ports = ports
	if err := reconcileInitialVenueMeta(ctx, ports.Exec, m.reg, metaSyncArgs{interner: m.host.Interner, ids: allIDs, nowUs: nowUs}); err != nil {
		return err
	}
	for sid, rec := range m.receipts {
		if m.cfg.StrategyMeta[m.host.Sleeves[sid].StrategyID].SelectsByFilings {
			m.metaCaches[sid] = NewSessionMetaCache(ports.Exec, m.reg, m.host.Interner, rec.CostModel.JudgedTemplateFloors)
		}
	}
	return m.setupWALRecoverAndIPC(ctx, snap, fresh, nowUs)
}

func (m *multiHost) initSleeves(snap RealmSnapshot, fresh bool, nowUs int64) error {
	sleeveHdrs := make(map[string]WALSleeveHeader, len(m.doc.Sleeves))
	venue, err := m.reg.Venue(m.cfg.Realm.VenueID)
	if err != nil {
		return err
	}
	_ = venue
	for _, entry := range m.doc.Sleeves {
		sl, rec, err := m.buildOneSleeve(entry, snap, fresh, nowUs)
		if err != nil {
			return err
		}
		m.host.Sleeves[entry.SleeveID] = sl
		m.receipts[entry.SleeveID] = rec
		sleeveHdrs[entry.SleeveID] = WALSleeveHeader{
			StrategyID: entry.StrategyID, CanonicalSpecSHA256: rec.CanonicalSpecSHA256,
			StrategyCodeSHA256: rec.StrategyCodeSHA256,
		}
	}
	m.header = WALHeader{
		Env: m.cfg.Realm.Env, Venue: m.cfg.Realm.VenueID, Account: m.cfg.Realm.AccountID, Sleeves: sleeveHdrs,
	}
	if fresh {
		populateFreshMultiSnap(snap, m.host)
		return nil
	}
	if glSnap, ok := snap.Accounts[m.cfg.Realm]; ok {
		if err := m.host.PhysicalGL.Restore(glSnap); err != nil {
			return err
		}
	}
	if ids := snap.AppliedLedgerEventIDs[m.cfg.Realm]; ids != nil {
		m.host.AppliedEventIDs = maps.Clone(ids)
	}
	RestoreInternerFromEntries(m.host.Interner, snap.InternedInstruments)
	return nil
}

func populateFreshMultiSnap(snap RealmSnapshot, host *MultiSleeveHost) {
	if snap.Sleeves == nil {
		return
	}
	for _, sid := range host.SortedSleeveIDs() {
		sl := host.Sleeves[sid]
		stSnap, err := sl.State.Snapshot()
		if err != nil {
			continue
		}
		snap.Sleeves[sid] = SleeveSnapshotState{
			StrategyID: sl.StrategyID, CanonicalSpecSHA256: sl.CanonicalSpecSHA256,
			StrategyCodeSHA256: sl.StrategyCodeSHA256, RuntimeState: stSnap,
		}
	}
}

func (m *multiHost) buildOneSleeve(entry SleeveConfigEntry, snap RealmSnapshot, fresh bool, nowUs int64) (*SleeveHost, forward.ReceiptPayloadV2, error) {
	venue, err := m.reg.Venue(m.cfg.Realm.VenueID)
	if err != nil {
		return nil, forward.ReceiptPayloadV2{}, err
	}
	meta, ok := m.cfg.StrategyMeta[entry.StrategyID]
	if !ok || meta.Factory == nil {
		return nil, forward.ReceiptPayloadV2{}, UsageError(fmt.Sprintf("missing StrategyMeta for %q", entry.StrategyID))
	}
	boards := parseBoardMap(entry.Boards)
	for _, id := range entry.Universe {
		m.host.Interner.Intern(id, boards[id])
	}
	rec, err := verifySleeveReceipt(m, entry, sleeveReceiptArgs{meta: meta, strat: meta.Factory(), boards: boards, snap: snap, fresh: fresh, nowUs: nowUs})
	if err != nil {
		return nil, forward.ReceiptPayloadV2{}, err
	}
	st, err := buildSleeveState(m, entry, snap, fresh)
	if err != nil {
		return nil, forward.ReceiptPayloadV2{}, err
	}
	wd, err := NewWatchdog(venue, &entry.MaxDailyLoss)
	if err != nil {
		return nil, forward.ReceiptPayloadV2{}, err
	}
	return &SleeveHost{
		SleeveID: entry.SleeveID, StrategyID: entry.StrategyID, State: st,
		Universe: entry.Universe, Boards: boards, AllocatedCapital: entry.AllocatedCapital,
		MaxOrderNotional: entry.MaxOrderNotional, MaxDailyLoss: entry.MaxDailyLoss,
		MaxSlippageBps: entry.MaxSlippageBps, Watchdog: wd,
		CanonicalSpecSHA256: rec.CanonicalSpecSHA256, StrategyCodeSHA256: rec.StrategyCodeSHA256,
	}, rec, nil
}

type sleeveReceiptArgs struct {
	meta   StrategyRuntimeMeta
	strat  runtime.Strategy
	boards map[spec.InstrumentID]spec.Board
	snap   RealmSnapshot
	fresh  bool
	nowUs  int64
}

func parseBoardMap(in map[string]spec.Board) map[spec.InstrumentID]spec.Board {
	out := make(map[spec.InstrumentID]spec.Board, len(in))
	for k, b := range in {
		if id, err := spec.ParseInstrumentID(k); err == nil {
			out[id] = b
		}
	}
	return out
}

func verifySleeveReceipt(m *multiHost, entry SleeveConfigEntry, a sleeveReceiptArgs) (forward.ReceiptPayloadV2, error) {
	if entry.ReceiptPath == "" {
		return forward.ReceiptPayloadV2{
			StrategyID: entry.StrategyID, CanonicalSpecSHA256: forward.SHA256Bytes([]byte(a.strat.CanonicalSpec())),
			StrategyCodeSHA256: a.meta.Expected.Strategy, ReportingCurrency: entry.ReportingCurrency,
		}, nil
	}
	initCap := map[spec.AssetID]fixed.Int128{entry.AllocatedCapital.Asset: entry.AllocatedCapital.Amount}
	v, err := VerifyReceiptAndOnlineCompatibility(ReceiptCompatRequest{
		ReceiptPath: entry.ReceiptPath, TrialLogPath: entry.TrialLogPath, ExpectedVersions: a.meta.Expected,
		Realm: m.cfg.Realm, StrategyID: entry.StrategyID, CanonicalSpec: a.strat.CanonicalSpec(),
		AssetClass: a.meta.AssetClass, SelectsByFilings: a.meta.SelectsByFilings,
		ReportingCurrency: entry.ReportingCurrency, BarInterval: entry.BarInterval,
		Universe: entry.Universe, Boards: a.boards, Registry: m.reg,
		InitialCapital: initCap, MaxOrderNotional: &entry.MaxOrderNotional,
		FX: NewFXLookup(a.snap.LastFX, a.nowUs), IsFreshRealm: a.fresh, NowUs: a.nowUs,
	})
	if err != nil {
		return forward.ReceiptPayloadV2{}, err
	}
	return v.Payload, nil
}

func buildSleeveState(m *multiHost, entry SleeveConfigEntry, snap RealmSnapshot, fresh bool) (*runtime.RuntimeState, error) {
	meta := m.cfg.StrategyMeta[entry.StrategyID]
	rcfg := runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: m.reg, Interner: m.host.Interner,
		DefaultRealm: m.cfg.Realm, DefaultSleeveID: entry.SleeveID,
		ReportingCurrency: entry.ReportingCurrency, BarInterval: entry.BarInterval,
		MarginRules: map[spec.VenueID]spec.MarginRule{m.cfg.Realm.VenueID: lookupMarginRule(nil, m.cfg.Realm.VenueID)},
	}
	st, err := runtime.NewRuntimeState(rcfg, meta.Factory())
	if err != nil {
		return nil, err
	}
	if !fresh {
		if err := restoreSleeveSnapshot(st, snap, entry.SleeveID); err != nil {
			return nil, err
		}
	}
	return st, nil
}

func loadOrCreateFreshMultiSnap(realmDir string, nowUs int64) (RealmSnapshot, bool, error) {
	snapPath := RealmSnapshotPath(realmDir)
	if _, err := os.Lstat(snapPath); errors.Is(err, os.ErrNotExist) {
		return RealmSnapshot{
			SavedAtUtcUs: nowUs, SnapshotWALSeq: 0,
			Accounts: make(map[spec.Realm]ledger.GLSnapshot), Sleeves: make(map[string]SleeveSnapshotState),
		}, true, nil
	} else if err != nil {
		return RealmSnapshot{}, false, err
	}
	snap, err := LoadAndVerifySnapshot(snapPath)
	return snap, false, err
}
