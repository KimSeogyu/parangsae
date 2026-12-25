package execution

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestRegressionHedgeGroupRefRefusal(t *testing.T) {
	reg := loadTestRegistry(t)
	root := t.TempDir()
	realm := mustRealm(t, "paper/KRX/hgref")
	id := mustInst(t, "KRX:equity:005930")
	dir := RealmDir(root, realm)
	if err := EnsureRealmDirs(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hedge_group.ref"), []byte("hg-1"), 0o600); err != nil {
		t.Fatal(err)
	}
	exec := newMockExecPort(reg, []spec.InstrumentID{id}, map[spec.InstrumentID]spec.Board{id: spec.BoardKOSPI})
	exec.bal.Cash[spec.AssetKRW] = mustInt128(t, "1000000")
	exec.bal.ProjectedTotal[spec.AssetKRW] = mustInt128(t, "1000000")

	if _, err := RunEmergencyFlatten(context.Background(), EmergencyFlattenRequest{
		RealmRoot: root, Realm: realm, SpecDir: testSpecDir(t),
		ReduceOnly: true, ForceVenueState: true,
		PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) { return VenuePorts{Exec: exec}, nil },
	}); !errors.Is(err, ErrUsage) {
		t.Errorf("RunEmergencyFlatten must refuse realm with hedge_group.ref (got err=%v)", err)
	}

	if err := RunLiveSingleRealm(context.Background(), SingleRealmConfig{
		Realm: realm, RealmRoot: root, SpecDir: testSpecDir(t), StrategyID: "s1",
		StrategyFactory:   func() runtime.Strategy { return &intentScriptStrategy{specJSON: "{}"} },
		ReportingCurrency: spec.AssetKRW, BarInterval: "1d",
		Universe: []spec.InstrumentID{id}, Boards: map[spec.InstrumentID]spec.Board{id: spec.BoardKOSPI},
		BootstrapFromBroker: true, Once: true,
		PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) { return VenuePorts{Exec: exec}, nil },
	}); !errors.Is(err, ErrUsage) {
		t.Errorf("RunLiveSingleRealm must refuse realm with hedge_group.ref (got err=%v)", err)
	}
}

func TestRegressionMultiSleeveUnknownSubmitODNOSerialization(t *testing.T) {
	reg := loadTestRegistry(t)
	realm := mustRealm(t, "paper/KRX/odno")
	id := mustInst(t, "KRX:equity:005930")
	interner := spec.NewMutableInternerFrom(nil)
	key := interner.Intern(id, spec.BoardKOSPI)
	host, err := NewMultiSleeveHost(realm, reg, interner, nil)
	if err != nil {
		t.Fatal(err)
	}
	entryA := SleeveConfigEntry{
		SleeveID: "alpha", StrategyID: "stratA", Universe: []spec.InstrumentID{id},
		Boards: map[string]spec.Board{id.String(): spec.BoardKOSPI}, ReportingCurrency: spec.AssetKRW,
		BarInterval: "1d", AllocatedCapital: MoneyLimit{Asset: spec.AssetKRW, Amount: mustInt128(t, "500000")},
	}
	entryB := SleeveConfigEntry{
		SleeveID: "beta", StrategyID: "stratB", Universe: []spec.InstrumentID{id},
		Boards: map[string]spec.Board{id.String(): spec.BoardKOSPI}, ReportingCurrency: spec.AssetKRW,
		BarInterval: "1d", AllocatedCapital: MoneyLimit{Asset: spec.AssetKRW, Amount: mustInt128(t, "500000")},
	}
	host.Sleeves["alpha"], _ = initReplaySleeveHost(RealmSnapshot{}, entryA, replayHostDeps{
		realm: realm, reg: reg, interner: interner, fac: func() runtime.Strategy { return &intentScriptStrategy{specJSON: "{}"} },
	})
	host.Sleeves["beta"], _ = initReplaySleeveHost(RealmSnapshot{}, entryB, replayHostDeps{
		realm: realm, reg: reg, interner: interner, fac: func() runtime.Strategy { return &intentScriptStrategy{specJSON: "{}"} },
	})

	t0 := int64(1_770_000_000_000_000)
	ts := timeline.Timestamps{SourceEvent: t0, SourceAvailable: t0, LocalReceived: t0}
	pre := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: realm.String(), SleeveID: "alpha", ClientOrderID: "cid-a",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "1"), LimitPrice: mustInt128(t, "70000"), SubmittedAtUs: t0,
	})
	if err := host.CommitAndStepControl(nil, pre, WALKindPreSubmit, spec.StateDispatching); err != nil {
		t.Fatal(err)
	}
	unk := timeline.NewControlFact(ts, timeline.FactOrderUnknown, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: realm.String(), SleeveID: "alpha", ClientOrderID: "cid-a",
	})
	if err := host.CommitAndStepControl(nil, unk, WALKindEvent, spec.StateUnknownSubmit); err != nil {
		t.Fatal(err)
	}
	if !AnyUnassignedODNO(host) {
		t.Fatalf("AnyUnassignedODNO must return true while alpha holds StateUnknownSubmit without VenueOrderID")
	}
}

func TestRegressionReplayMultiSleeveSuppressedBarrierParity(t *testing.T) {
	reg := loadTestRegistry(t)
	realm := mustRealm(t, "paper/KRX/msbar")
	id := mustInst(t, "KRX:equity:005930")
	root := t.TempDir()
	realmDir := RealmDir(root, realm)
	if err := EnsureRealmDirs(realmDir); err != nil {
		t.Fatal(err)
	}

	doc := SleevesConfigDoc{
		SchemaVersion: 1, Realm: realm,
		Sleeves: []SleeveConfigEntry{
			{
				SleeveID: "alpha", StrategyID: "stratA", Universe: []spec.InstrumentID{id},
				Boards: map[string]spec.Board{id.String(): spec.BoardKOSPI}, ReportingCurrency: spec.AssetKRW,
				BarInterval: "1d", AllocatedCapital: MoneyLimit{Asset: spec.AssetKRW, Amount: mustInt128(t, "500000")},
			},
			{
				SleeveID: "beta", StrategyID: "stratB", Universe: []spec.InstrumentID{id},
				Boards: map[string]spec.Board{id.String(): spec.BoardKOSPI}, ReportingCurrency: spec.AssetKRW,
				BarInterval: "1d", AllocatedCapital: MoneyLimit{Asset: spec.AssetKRW, Amount: mustInt128(t, "500000")},
			},
		},
	}
	cfgPath := writeTestSleevesConfig(t, doc)
	t0 := int64(1_770_000_000_000_000)

	exec := newMockExecPort(reg, []spec.InstrumentID{id}, map[spec.InstrumentID]spec.Board{id: spec.BoardKOSPI})
	exec.bal.Cash[spec.AssetKRW] = mustInt128(t, "1000000")
	exec.bal.ProjectedTotal[spec.AssetKRW] = mustInt128(t, "1000000")

	interner := spec.NewMutableInternerFrom(nil)
	key := interner.Intern(id, spec.BoardKOSPI)
	host, err := NewMultiSleeveHost(realm, reg, interner, nil)
	if err != nil {
		t.Fatal(err)
	}
	fac := func() runtime.Strategy {
		return &intentScriptStrategy{
			specJSON: "{}",
			onDecision: func(_ int64, _ runtime.PortfolioView) ([]runtime.Intent, error) {
				return []runtime.Intent{{
					IntentID: "i1", Action: runtime.IntentSubmit, Realm: realm,
					InstrumentID: id, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFGTC,
					Qty: mustInt128(t, "1"), LimitPrice: mustInt128(t, "70000"),
				}}, nil
			},
		}
	}
	for _, e := range doc.Sleeves {
		host.Sleeves[e.SleeveID], _ = initReplaySleeveHost(RealmSnapshot{}, e, replayHostDeps{
			realm: realm, reg: reg, interner: interner, fac: fac,
		})
	}
	hdr := WALHeader{
		Env: spec.EnvPaper, Venue: spec.VenueIDKRX, Account: "msbar",
		Sleeves: map[string]WALSleeveHeader{
			"alpha": {StrategyID: "stratA"},
			"beta":  {StrategyID: "stratB"},
		},
	}
	if err := SaveSnapshotAtomic(RealmSnapshotPath(realmDir), RealmSnapshot{
		SnapshotWALSeq: 0, InternedInstruments: interner.Entries(),
	}); err != nil {
		t.Fatal(err)
	}
	wal, err := CreateFramedLog(RealmActiveWALPath(realmDir), hdr)
	if err != nil {
		t.Fatal(err)
	}
	m := &multiHost{
		cfg: MultiSleeveLiveConfig{Realm: realm, RealmRoot: root, SpecDir: testSpecDir(t), SleevesConfigPath: cfgPath},
		doc: doc, realmDir: realmDir, reg: reg, host: host, wal: wal, header: hdr,
		ports: VenuePorts{Exec: exec}, nonces: map[spec.VenueID]uint64{},
		lastReconcile: map[spec.Realm]int64{}, cancelRetry: map[string]*cancelRetryState{},
		nowFn: func() int64 { return t0 },
	}
	bootReq := ledger.BootstrapRequest{
		AvailUs: t0, SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(t, "1000000")},
		SleeveAllocations: map[string]map[spec.AssetID]fixed.Int128{
			"alpha": {spec.AssetKRW: mustInt128(t, "500000")},
			"beta":  {spec.AssetKRW: mustInt128(t, "500000")},
		},
		Correlation: spec.CorrelationEnvelope{Realm: realm},
	}
	bf, _ := buildBootstrapLedgerFact(bootReq, t0, "boot:msbar")
	_ = host.CommitAndStepControl(wal, bf, WALKindLedgerEvent, spec.StateNone)

	bar := timeline.BarPayload{
		Open: mustInt128(t, "70000"), High: mustInt128(t, "70000"), Low: mustInt128(t, "70000"),
		Close: mustInt128(t, "70000"), Volume: mustInt128(t, "100"),
	}
	ts1 := timeline.Timestamps{SourceEvent: t0 + 1000, SourceAvailable: t0 + 1000, LocalReceived: t0 + 1000}
	_ = m.commitAndStepMultiFact(context.Background(), timeline.NewBarFact(ts1, key, bar))

	pre := timeline.NewControlFact(ts1, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: realm.String(), SleeveID: "alpha", ClientOrderID: "cid-hold",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "1"), LimitPrice: mustInt128(t, "70000"), SubmittedAtUs: t0 + 1000,
	})
	_ = host.CommitAndStepControl(wal, pre, WALKindPreSubmit, spec.StateDispatching)

	ts2 := timeline.Timestamps{SourceEvent: t0 + 2000, SourceAvailable: t0 + 2000, LocalReceived: t0 + 2000}
	_ = m.commitAndStepMultiFact(context.Background(), timeline.NewHorizonWatermarkFact(ts2, 0, true))
	_ = wal.Close()

	liveAlphaSnap, _ := host.Sleeves["alpha"].State.Snapshot()
	rep, err := ReplayMultiSleeveForensic(realmDir, MultiSleeveReplayConfig{
		Registry:          reg,
		SleevesConfigPath: cfgPath,
		StrategyFactories: map[string]func() runtime.Strategy{"stratA": fac, "stratB": fac},
	})
	if err != nil {
		t.Fatalf("ReplayMultiSleeveForensic: %v", err)
	}
	repAlpha := rep.SleeveStates["alpha"]
	if repAlpha.DecisionSeq != liveAlphaSnap.DecisionSeq || repAlpha.RollingHash != liveAlphaSnap.RollingHash {
		t.Fatalf("ReplayMultiSleeveForensic diverged on suppressed barrier: live(DecisionSeq=%d Hash=%x) vs replay(DecisionSeq=%d Hash=%x)",
			liveAlphaSnap.DecisionSeq, liveAlphaSnap.RollingHash, repAlpha.DecisionSeq, repAlpha.RollingHash)
	}
}

func TestRegressionCompactMultiSleeveDisjointInternedInstruments(t *testing.T) {
	reg := loadTestRegistry(t)
	realm := mustRealm(t, "paper/KRX/msdisj")
	idA := mustInst(t, "KRX:etf:069500")
	idB := mustInst(t, "KRX:etf:148070")
	root := t.TempDir()
	realmDir := RealmDir(root, realm)
	_ = EnsureRealmDirs(realmDir)

	doc := SleevesConfigDoc{
		SchemaVersion: 1, Realm: realm,
		Sleeves: []SleeveConfigEntry{
			{
				SleeveID: "alpha", StrategyID: "stratA", Universe: []spec.InstrumentID{idA},
				Boards: map[string]spec.Board{idA.String(): spec.BoardETF}, ReportingCurrency: spec.AssetKRW,
				BarInterval: "1d", AllocatedCapital: MoneyLimit{Asset: spec.AssetKRW, Amount: mustInt128(t, "500000")},
			},
			{
				SleeveID: "beta", StrategyID: "stratB", Universe: []spec.InstrumentID{idB},
				Boards: map[string]spec.Board{idB.String(): spec.BoardETF}, ReportingCurrency: spec.AssetKRW,
				BarInterval: "1d", AllocatedCapital: MoneyLimit{Asset: spec.AssetKRW, Amount: mustInt128(t, "500000")},
			},
		},
	}
	interner := spec.NewMutableInternerFrom(nil)
	keyA := interner.Intern(idA, spec.BoardETF)
	keyB := interner.Intern(idB, spec.BoardETF)

	host, _ := NewMultiSleeveHost(realm, reg, interner, nil)
	for _, e := range doc.Sleeves {
		host.Sleeves[e.SleeveID], _ = initReplaySleeveHost(RealmSnapshot{}, e, replayHostDeps{
			realm: realm, reg: reg, interner: interner, fac: func() runtime.Strategy { return &intentScriptStrategy{specJSON: "{}"} },
		})
	}
	t0 := int64(1_770_000_000_000_000)
	ts := timeline.Timestamps{SourceEvent: t0, SourceAvailable: t0, LocalReceived: t0}
	bar := timeline.BarPayload{
		Open: mustInt128(t, "30000"), High: mustInt128(t, "30000"), Low: mustInt128(t, "30000"),
		Close: mustInt128(t, "30000"), Volume: mustInt128(t, "100"),
	}
	_, _ = runtime.Step(host.Sleeves["alpha"].State, timeline.NewBarFact(ts, keyA, bar))
	_, _ = runtime.Step(host.Sleeves["beta"].State, timeline.NewBarFact(ts, keyB, bar))

	hdr := WALHeader{
		Env: spec.EnvPaper, Venue: spec.VenueIDKRX, Account: "msdisj",
		Sleeves: map[string]WALSleeveHeader{
			"alpha": {StrategyID: "stratA"},
			"beta":  {StrategyID: "stratB"},
		},
	}
	wal, _ := CreateFramedLog(RealmActiveWALPath(realmDir), hdr)
	newWAL, err := CompactMultiSleeve(CompactMultiRequest{
		RealmDir: realmDir, WAL: wal, Host: host, Header: hdr,
		LastReconciledLedgerUs: map[spec.Realm]int64{}, Nonces: map[spec.VenueID]uint64{},
		NowUs: t0 + 1000, RetentionDays: 30,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = newWAL.Close()
	snap, err := LoadAndVerifySnapshot(RealmSnapshotPath(realmDir))
	if err != nil {
		t.Fatal(err)
	}
	hasB := false
	for _, e := range snap.InternedInstruments {
		if e.ID == idB {
			hasB = true
		}
	}
	if !hasB {
		t.Fatalf("CompactMultiSleeve dropped beta's interned instrument %s from snapshot.InternedInstruments: %+v", idB, snap.InternedInstruments)
	}
}

func TestRegressionMultiSleeveFlattenIncludesSystemSleeve(t *testing.T) {
	reg := loadTestRegistry(t)
	realm := mustRealm(t, "paper/KRX/msflat")
	id := mustInst(t, "KRX:equity:005930")
	root := t.TempDir()
	realmDir := RealmDir(root, realm)
	_ = EnsureRealmDirs(realmDir)

	doc := SleevesConfigDoc{
		SchemaVersion: 1, Realm: realm,
		Sleeves: []SleeveConfigEntry{
			{
				SleeveID: "alpha", StrategyID: "stratA", Universe: []spec.InstrumentID{id},
				Boards: map[string]spec.Board{id.String(): spec.BoardKOSPI}, ReportingCurrency: spec.AssetKRW,
				BarInterval: "1d", AllocatedCapital: MoneyLimit{Asset: spec.AssetKRW, Amount: mustInt128(t, "500000")},
			},
			{
				SleeveID: "beta", StrategyID: "stratB", Universe: []spec.InstrumentID{id},
				Boards: map[string]spec.Board{id.String(): spec.BoardKOSPI}, ReportingCurrency: spec.AssetKRW,
				BarInterval: "1d", AllocatedCapital: MoneyLimit{Asset: spec.AssetKRW, Amount: mustInt128(t, "500000")},
			},
		},
	}
	cfgPath := writeTestSleevesConfig(t, doc)
	interner := spec.NewMutableInternerFrom(nil)
	interner.Intern(id, spec.BoardKOSPI)
	host, _ := NewMultiSleeveHost(realm, reg, interner, nil)
	for _, e := range doc.Sleeves {
		host.Sleeves[e.SleeveID], _ = initReplaySleeveHost(RealmSnapshot{}, e, replayHostDeps{
			realm: realm, reg: reg, interner: interner, fac: func() runtime.Strategy { return &intentScriptStrategy{specJSON: "{}"} },
		})
	}
	t0 := int64(1_770_000_000_000_000)
	bootReq := ledger.BootstrapRequest{
		AvailUs: t0, SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(t, "1000000")},
		SleeveAllocations: map[string]map[spec.AssetID]fixed.Int128{
			"alpha": {spec.AssetKRW: mustInt128(t, "500000")},
			"beta":  {spec.AssetKRW: mustInt128(t, "500000")},
		},
		Correlation: spec.CorrelationEnvelope{Realm: realm},
	}
	bf, _ := buildBootstrapLedgerFact(bootReq, t0, "boot:msflat")
	_ = host.CommitAndStepControl(nil, bf, WALKindLedgerEvent, spec.StateNone)
	for _, pair := range []struct {
		sid string
		cid string
	}{{"alpha", "ca"}, {"beta", "cb"}} {
		_, _ = host.PhysicalGL.ApplyFill(ledger.FillPosting{
			AvailUs: t0 + 1000, SleeveID: pair.sid, InstrumentID: id, Side: spec.SideBuy,
			Qty: mustInt128(t, "3"), Price: mustInt128(t, "70000"), MarkPrice: mustInt128(t, "70000"),
			FeeAsset: spec.AssetKRW, Correlation: spec.CorrelationEnvelope{Realm: realm, SleeveID: pair.sid, ClientOrderID: pair.cid},
		})
	}
	splitPayload, _ := json.Marshal(timeline.CorpActionPayload{
		Kind: timeline.CorpActionReverseSplit, Num: 1, Den: 2,
		Override: &timeline.CorpActionAllocationOverride{NewShares: mustInt128(t, "3")},
	})
	_ = host.ApplyVenueLedgerEvent(nil, DowntimeLedgerEvent{
		VenueEventID: "ca:split:flat", EventKind: "corp_action", InstrumentID: id, AvailUs: t0 + 2000, PayloadJSON: splitPayload,
	})

	hdr := WALHeader{
		Env: spec.EnvPaper, Venue: spec.VenueIDKRX, Account: "msflat",
		Sleeves: map[string]WALSleeveHeader{
			"alpha": {StrategyID: "stratA"},
			"beta":  {StrategyID: "stratB"},
		},
	}
	wal, _ := CreateFramedLog(RealmActiveWALPath(realmDir), hdr)
	defer func() { _ = wal.Close() }()
	exec := newMockExecPort(reg, []spec.InstrumentID{id}, map[spec.InstrumentID]spec.Board{id: spec.BoardKOSPI})
	exec.bal.Cash[spec.AssetKRW] = mustInt128(t, "580000")
	exec.bal.ProjectedTotal[spec.AssetKRW] = mustInt128(t, "580000")
	exec.bal.Marks[id] = MarkReport{Price: mustInt128(t, "140000")}
	exec.positions = []VenuePositionReport{{InstrumentID: id, SignedQty: mustInt128(t, "3"), MarkPrice: mustInt128(t, "140000")}}

	m := &multiHost{
		cfg: MultiSleeveLiveConfig{Realm: realm, RealmRoot: root, SpecDir: testSpecDir(t), SleevesConfigPath: cfgPath},
		doc: doc, realmDir: realmDir, reg: reg, host: host, wal: wal, header: hdr,
		ports: VenuePorts{Exec: exec}, nonces: map[spec.VenueID]uint64{},
		lastReconcile: map[spec.Realm]int64{}, cancelRetry: map[string]*cancelRetryState{},
		nowFn: func() int64 { return t0 + 3000 },
	}
	res, err := flattenMultiHostOnline(context.Background(), m, fixed.MustBps(100))
	if err != nil {
		t.Fatalf("flattenMultiHostOnline: %v", err)
	}
	var totalSubmitted fixed.Int128
	for _, s := range exec.submitted {
		totalSubmitted, _ = totalSubmitted.Add(s.Qty)
	}
	if totalSubmitted.Cmp(mustInt128(t, "3")) != 0 {
		t.Fatalf("flattenMultiHostOnline omitted SYSTEM residual share: submittedOrders=%d totalQty=%s (want 3)", res.FlattenedOrders, totalSubmitted)
	}
}

func TestRegressionFailedBootstrapDoesNotLeaveDirtyRealm(t *testing.T) {
	reg := loadTestRegistry(t)
	root := t.TempDir()
	realm := mustRealm(t, "paper/BINANCE/dirtyboot")
	btcSpot := mustInst(t, "BINANCE:spot:BTCUSDT")
	exec := newMockExecPort(reg, []spec.InstrumentID{btcSpot}, map[spec.InstrumentID]spec.Board{btcSpot: spec.BoardSPOT})
	exec.bal.Cash[spec.AssetUSDT] = mustInt128(t, "10000")
	exec.openOrders = []OrderStatusReport{{ClientOrderID: "open1", InstrumentID: btcSpot, State: spec.StateAcked}}

	cfg := SingleRealmConfig{
		Realm: realm, RealmRoot: root, SpecDir: testSpecDir(t), StrategyID: "s1",
		StrategyFactory:   func() runtime.Strategy { return &intentScriptStrategy{specJSON: "{}"} },
		ReportingCurrency: spec.AssetUSDT, BarInterval: "1d",
		Universe: []spec.InstrumentID{btcSpot}, Boards: map[spec.InstrumentID]spec.Board{btcSpot: spec.BoardSPOT},
		BootstrapFromBroker: true, Once: true,
		PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) { return VenuePorts{Exec: exec}, nil },
	}
	if err := RunLiveSingleRealm(context.Background(), cfg); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage when openOrders exist, got %v", err)
	}
	exec.openOrders = nil
	if err := RunLiveSingleRealm(context.Background(), cfg); err != nil {
		t.Fatalf("failed bootstrap left dirty realm blocking retry: %v", err)
	}
}

func TestRegressionOpenForensicDetectsMissingSegmentGap(t *testing.T) {
	root := t.TempDir()
	realm := mustRealm(t, "paper/BINANCE/gapseg")
	dir := RealmDir(root, realm)
	_ = EnsureRealmDirs(dir)
	_ = SaveSnapshotAtomic(RealmSnapshotPath(dir), RealmSnapshot{StrategyID: "s1", SnapshotWALSeq: 0})
	hdr := WALHeader{Env: spec.EnvPaper, Venue: spec.VenueIDBinance, Account: "gapseg", StrategyID: "s1", BaseSeq: 5}
	w, _ := CreateFramedLog(RealmActiveWALPath(dir), hdr)
	_, _ = w.AppendAndSync(WALRecord{Kind: WALKindEvent, PayloadJSON: json.RawMessage(`{"reason_code":"warmup_start"}`)})
	_ = w.Close()
	if _, err := OpenForensic(dir, "", nil); err == nil {
		t.Fatalf("OpenForensic must reject WAL with SnapshotWALSeq=0 and BaseSeq=5 (missing seqs 1..5)")
	}
}

func TestRegressionStep2HaltDropsMultiSleevePendingQueue(t *testing.T) {
	reg := loadTestRegistry(t)
	realm := mustRealm(t, "paper/KRX/s2drop")
	id := mustInst(t, "KRX:equity:005930")
	root := t.TempDir()
	dir := RealmDir(root, realm)
	_ = EnsureRealmDirs(dir)

	interner := spec.NewMutableInternerFrom(nil)
	interner.Intern(id, spec.BoardKOSPI)
	host, _ := NewMultiSleeveHost(realm, reg, interner, nil)
	entry := SleeveConfigEntry{
		SleeveID: "alpha", StrategyID: "stratA", Universe: []spec.InstrumentID{id},
		Boards: map[string]spec.Board{id.String(): spec.BoardKOSPI}, ReportingCurrency: spec.AssetKRW,
		BarInterval: "1d", AllocatedCapital: MoneyLimit{Asset: spec.AssetKRW, Amount: mustInt128(t, "500000")},
	}
	host.Sleeves["alpha"], _ = initReplaySleeveHost(RealmSnapshot{}, entry, replayHostDeps{
		realm: realm, reg: reg, interner: interner, fac: func() runtime.Strategy { return &intentScriptStrategy{specJSON: "{}"} },
	})
	hdr := WALHeader{
		Env: spec.EnvPaper, Venue: spec.VenueIDKRX, Account: "s2drop",
		Sleeves: map[string]WALSleeveHeader{"alpha": {StrategyID: "stratA"}},
	}
	wal, _ := CreateFramedLog(RealmActiveWALPath(dir), hdr)
	defer func() { _ = wal.Close() }()

	t0 := int64(1_770_000_000_000_000)
	bf, _ := buildBootstrapLedgerFact(ledger.BootstrapRequest{
		AvailUs: t0, SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(t, "500000")},
		SleeveAllocations: map[string]map[spec.AssetID]fixed.Int128{"alpha": {spec.AssetKRW: mustInt128(t, "500000")}},
		Correlation:       spec.CorrelationEnvelope{Realm: realm},
	}, t0, "boot:s2drop")
	_ = host.CommitAndStepControl(wal, bf, WALKindLedgerEvent, spec.StateNone)
	_ = host.Queue.Enqueue(wal, PendingDispatchItem{
		BoundIntent: runtime.BoundIntent{
			ClientOrderID: "queued-1",
			Intent: runtime.Intent{
				IntentID: "qi1", Action: runtime.IntentSubmit, Realm: realm, SleeveID: "alpha",
				InstrumentID: id, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFGTC,
				Qty: mustInt128(t, "1"), LimitPrice: mustInt128(t, "70000"),
			},
		},
	}, t0+1000)

	exec := newMockExecPort(reg, []spec.InstrumentID{id}, map[spec.InstrumentID]spec.Board{id: spec.BoardKOSPI})
	exec.bal.Cash[spec.AssetKRW] = mustInt128(t, "100000")
	exec.bal.ProjectedTotal[spec.AssetKRW] = mustInt128(t, "100000")
	s2 := &Step2Context{
		Realm: realm, WAL: wal, Interner: interner, Registry: reg, Exec: exec,
		AlertSink: &mockAlertSink{}, Universe: []spec.InstrumentID{id},
		LastReconciledLedgerUs: map[spec.Realm]int64{realm: t0},
		NowFn:                  func() int64 { return t0 + 2000 },
		Sleeves:                host,
	}
	_ = RunStep2Reconcile(context.Background(), s2)
	if host.Queue.Len() != 0 {
		t.Fatalf("Step 2 halt on multi-sleeve host must drop PendingDispatchQueue (got len=%d)", host.Queue.Len())
	}
}
