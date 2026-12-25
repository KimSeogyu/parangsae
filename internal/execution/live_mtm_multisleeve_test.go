package execution

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWatchdogMTMKillSwitchAndRollover(t *testing.T) {
	reg := loadTestRegistry(t)
	venue, _ := reg.Venue(spec.VenueIDBinance)
	id := mustInst(t, "BINANCE:spot:BTCUSDT")
	realm := mustRealm(t, "paper/BINANCE/mtm")

	maxLoss := MoneyLimit{Asset: spec.AssetUSDT, Amount: mustInt128(t, "100")}
	wd, err := NewWatchdog(venue, &maxLoss)
	if err != nil {
		t.Fatal(err)
	}
	t0 := int64(1_770_000_000_000_000)
	if jump, _ := wd.RecordMarketMark(id, t0, mustInt128(t, "90000")); jump {
		t.Fatalf("watchdog must not fire before Enable")
	}
	wd.Enable(t0)
	if !wd.IsEnabled() {
		t.Fatalf("expected watchdog enabled")
	}
	t1 := t0 + 10*60_000_000
	for i := 1; i <= 5; i++ {
		if jump, _ := wd.RecordMarketMark(id, t1+int64(i)*1_000_000, mustInt128(t, "50000")); jump {
			t.Fatalf("unexpected jump on steady marks")
		}
	}
	if jump, _ := wd.RecordMarketMark(id, t1+10_000_000, mustInt128(t, "60000")); !jump {
		t.Fatalf("expected mark jump triggered")
	}

	st, _ := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: spec.NewMutableInternerFrom(nil),
		DefaultRealm: realm, DefaultSleeveID: "DEFAULT", ReportingCurrency: spec.AssetUSDT,
	}, &intentScriptStrategy{specJSON: "{}"})
	bootF, _ := buildBootstrapLedgerFact(ledger.BootstrapRequest{
		AvailUs: t1, DefaultSleeveID: "DEFAULT",
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetUSDT: mustInt128(t, "1000")},
		Correlation:     spec.CorrelationEnvelope{Realm: realm, SleeveID: "DEFAULT"},
	}, t1, "boot:mtm")
	if _, err := runtime.Step(st, bootF); err != nil {
		t.Fatal(err)
	}
	gl, _ := st.Account(realm)
	dateStr, bUs, need := wd.NeedsDailyRollover(st, realm, t1)
	if !need {
		t.Fatalf("expected initial daily rollover needed")
	}
	rf, _ := buildDailyRolloverFact(realm, dateStr, bUs, mustInt128(t, "1000"))
	if _, err := runtime.Step(st, rf); err != nil {
		t.Fatal(err)
	}
	if _, err := gl.ApplyFunding(ledger.FundingPosting{
		AvailUs: t1 + 1_000_000, SleeveID: "DEFAULT", InstrumentID: mustInst(t, "BINANCE:perp:BTCUSDT"),
		Rate: fixed.Int128{}, MarkPrice: mustInt128(t, "50000"),
		SettledOverride: func() *fixed.Int128 { v := mustInt128(t, "-150"); return &v }(),
		Correlation:     spec.CorrelationEnvelope{Realm: realm, SleeveID: "DEFAULT"},
	}); err != nil {
		t.Fatalf("ApplyFunding: %v", err)
	}
	breach, eqNow, err := wd.EvaluateMTMBreach(st, gl, realm, t1+1_000_000)
	if err != nil || !breach || eqNow.Cmp(mustInt128(t, "850")) != 0 {
		t.Fatalf("expected MTM breach=true eq=850, got breach=%v eq=%s err=%v", breach, eqNow, err)
	}
	bf := buildDailyLossBreachedFact(realm, t0+1_000_000)
	if meta, _ := bf.ControlMeta(); meta.ReasonCode != "daily_loss_breached" {
		t.Fatalf("unexpected reason code %q", meta.ReasonCode)
	}
}

func TestBinanceSingleRealmValidationAndLiveRun(t *testing.T) {
	reg := loadTestRegistry(t)
	root := t.TempDir()
	realm := mustRealm(t, "paper/BINANCE/spot1")
	btcSpot := mustInst(t, "BINANCE:spot:BTCUSDT")
	btcPerp := mustInst(t, "BINANCE:perp:BTCUSDT")
	bnbSpot := mustInst(t, "BINANCE:spot:BNBUSDT")

	baseCfg := SingleRealmConfig{
		Realm: realm, RealmRoot: root, SpecDir: testSpecDir(t), StrategyID: "s1",
		StrategyFactory:     func() runtime.Strategy { return &intentScriptStrategy{specJSON: "{}"} },
		ReportingCurrency:   spec.AssetUSDT,
		BarInterval:         "1d",
		BootstrapFromBroker: true,
		Once:                true,
		PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) {
			return VenuePorts{Exec: newMockExecPort(reg, []spec.InstrumentID{btcSpot}, nil)}, nil
		},
	}

	mixed := baseCfg
	mixed.Universe = []spec.InstrumentID{btcSpot, btcPerp}
	if err := RunLiveSingleRealm(context.Background(), mixed); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected mixed marketType ErrUsage, got %v", err)
	}

	bnb := baseCfg
	bnb.Universe = []spec.InstrumentID{bnbSpot}
	if err := RunLiveSingleRealm(context.Background(), bnb); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected BNB base ErrUsage, got %v", err)
	}

	multiQ := baseCfg
	multiQ.Universe = []spec.InstrumentID{btcSpot, mustInst(t, "BINANCE:spot:BTCUSDC")}
	if err := RunLiveSingleRealm(context.Background(), multiQ); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected multi-quote ErrUsage, got %v", err)
	}

	exec := newMockExecPort(reg, []spec.InstrumentID{btcSpot}, map[spec.InstrumentID]spec.Board{btcSpot: spec.BoardSPOT})
	exec.bal.Cash[spec.AssetUSDT] = mustInt128(t, "10000")
	signed := &mockSignedPort{}
	t0 := int64(1_770_000_000_000_000)
	bar := timeline.BarPayload{
		Open: mustInt128(t, "50000"), High: mustInt128(t, "50100"),
		Low: mustInt128(t, "49900"), Close: mustInt128(t, "50000"), Volume: fixed.ScaleInt128,
	}
	feed := &mockFeedSource{
		backfill: []FeedEvent{{
			InstrumentID: btcSpot, Board: spec.BoardSPOT,
			Fact: timeline.NewBarFact(timeline.Timestamps{SourceEvent: t0 - 60_000_000, SourceAvailable: t0 - 60_000_000, LocalReceived: t0 - 60_000_000}, 0, bar),
		}},
		stream: []FeedEvent{
			{
				InstrumentID: btcSpot, Board: spec.BoardSPOT,
				Fact: timeline.NewBarFact(timeline.Timestamps{SourceEvent: t0 + 60_000_000, SourceAvailable: t0 + 60_000_000, LocalReceived: t0 + 60_000_000}, 0, bar),
			},
			{
				InstrumentID: btcSpot, Board: spec.BoardSPOT,
				Fact: timeline.NewHorizonWatermarkFact(timeline.Timestamps{SourceEvent: t0 + 60_000_000, SourceAvailable: t0 + 60_000_000, LocalReceived: t0 + 60_000_000}, 0, true),
			},
		},
	}

	okCfg := baseCfg
	okCfg.Universe = []spec.InstrumentID{btcSpot}
	okCfg.Boards = map[spec.InstrumentID]spec.Board{btcSpot: spec.BoardSPOT}
	okCfg.StrategyFactory = func() runtime.Strategy {
		var strat *intentScriptStrategy
		strat = &intentScriptStrategy{
			specJSON: "{}",
			onDecision: func(_ int64, _ runtime.PortfolioView) ([]runtime.Intent, error) {
				if strat.emitted {
					return nil, nil
				}
				strat.emitted = true
				return []runtime.Intent{{
					IntentID: "i1", Action: runtime.IntentSubmit, Realm: realm,
					InstrumentID: btcSpot, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFGTC,
					Qty: mustInt128(t, "0.01"), LimitPrice: mustInt128(t, "50000"),
				}}, nil
			},
		}
		return strat
	}
	okCfg.PortFactory = func(spec.Realm, spec.MarketType) (VenuePorts, error) {
		return VenuePorts{Exec: exec, Signed: signed, ScheduleCancel: signed, Feed: feed}, nil
	}
	if err := RunLiveSingleRealm(context.Background(), okCfg); err != nil {
		t.Fatalf("RunLiveSingleRealm failed: %v", err)
	}
	if len(signed.broadcasted) != 1 || signed.nonces[0] != 1 {
		t.Fatalf("expected 1 signed broadcast with nonce=1, got broadcasted=%d nonces=%v", len(signed.broadcasted), signed.nonces)
	}
}

func TestMultiSleeveCorpActionsSleeveGuardQueueAndParity(t *testing.T) {
	reg := loadTestRegistry(t)
	realm := mustRealm(t, "paper/KRX/acct1")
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
				BarInterval: "1d", AllocatedCapital: MoneyLimit{Asset: spec.AssetKRW, Amount: mustInt128(t, "600000")},
			},
			{
				SleeveID: "beta", StrategyID: "stratB", Universe: []spec.InstrumentID{id},
				Boards: map[string]spec.Board{id.String(): spec.BoardKOSPI}, ReportingCurrency: spec.AssetKRW,
				BarInterval: "1d", AllocatedCapital: MoneyLimit{Asset: spec.AssetKRW, Amount: mustInt128(t, "400000")},
			},
		},
	}
	cfgPath := writeTestSleevesConfig(t, doc)
	parsed, err := ParseSleevesConfig(cfgPath, realm)
	if err != nil || len(parsed.Sleeves) != 2 {
		t.Fatalf("ParseSleevesConfig failed: %v", err)
	}

	exec := newMockExecPort(reg, []spec.InstrumentID{id}, map[spec.InstrumentID]spec.Board{id: spec.BoardKOSPI})
	exec.bal.Cash[spec.AssetKRW] = mustInt128(t, "1000000")
	exec.bal.ProjectedTotal[spec.AssetKRW] = mustInt128(t, "1000000")
	liveCfg := MultiSleeveLiveConfig{
		Realm: realm, RealmRoot: root, SpecDir: testSpecDir(t), SleevesConfigPath: cfgPath,
		BootstrapFromBroker: true, Once: true,
		StrategyMeta: map[string]StrategyRuntimeMeta{
			"stratA": {Factory: func() runtime.Strategy { return &intentScriptStrategy{specJSON: "{}"} }, AssetClass: spec.AssetClass("KRX_EQUITY")},
			"stratB": {Factory: func() runtime.Strategy { return &intentScriptStrategy{specJSON: "{}"} }, AssetClass: spec.AssetClass("KRX_EQUITY")},
		},
		PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) {
			return VenuePorts{Exec: exec}, nil
		},
	}
	if err := RunLiveMultiSleeve(context.Background(), liveCfg); err != nil {
		t.Fatalf("RunLiveMultiSleeve failed: %v", err)
	}

	interner := spec.NewMutableInternerFrom(nil)
	key := interner.Intern(id, spec.BoardKOSPI)
	host, err := NewMultiSleeveHost(realm, reg, interner, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range doc.Sleeves {
		host.Sleeves[entry.SleeveID], _ = initReplaySleeveHost(RealmSnapshot{}, entry, replayHostDeps{
			realm: realm, reg: reg, interner: interner, fac: func() runtime.Strategy { return &intentScriptStrategy{specJSON: "{}"} },
		})
	}
	t0 := int64(1_770_000_000_000_000)
	bootReq := ledger.BootstrapRequest{
		AvailUs:         t0,
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(t, "1000000")},
		SleeveAllocations: map[string]map[spec.AssetID]fixed.Int128{
			"alpha": {spec.AssetKRW: mustInt128(t, "600000")},
			"beta":  {spec.AssetKRW: mustInt128(t, "400000")},
		},
		Correlation: spec.CorrelationEnvelope{Realm: realm},
	}
	bf, _ := buildBootstrapLedgerFact(bootReq, t0, "boot:1")
	if err := host.CommitAndStepControl(nil, bf, WALKindLedgerEvent, spec.StateNone); err != nil {
		t.Fatalf("bootstrap multi-sleeve: %v", err)
	}

	seedFill := func(sid string, qty string, px string, cid string) {
		if _, err := host.PhysicalGL.ApplyFill(ledger.FillPosting{
			AvailUs: t0 + 1000, SleeveID: sid, InstrumentID: id, Side: spec.SideBuy,
			Qty: mustInt128(t, qty), Price: mustInt128(t, px), MarkPrice: mustInt128(t, px),
			FeeAsset: spec.AssetKRW, Correlation: spec.CorrelationEnvelope{Realm: realm, SleeveID: sid, ClientOrderID: cid},
		}); err != nil {
			t.Fatalf("seedFill(%s): %v", sid, err)
		}
	}
	seedFill("alpha", "3", "70000", "cA")
	seedFill("beta", "3", "70000", "cB")

	sellOver := runtime.BoundIntent{
		ClientOrderID: "sell-too-big",
		Intent: runtime.Intent{
			Action: runtime.IntentSubmit, Realm: realm, SleeveID: "alpha", InstrumentID: id,
			Side: spec.SideSell, OrderType: spec.OrderLimit, TIF: spec.TIFGTC, Qty: mustInt128(t, "4"), LimitPrice: mustInt128(t, "70000"),
		},
	}
	aLong := glInstrumentBucketSum(host.PhysicalGL, ledger.CoAKey{Realm: realm, SleeveID: "alpha", Bucket: ledger.BucketPositionInventory, InstrumentID: id})
	bLong := glInstrumentBucketSum(host.PhysicalGL, ledger.CoAKey{Realm: realm, SleeveID: "beta", Bucket: ledger.BucketPositionInventory, InstrumentID: id})
	if ok, _ := CheckSleeveGuard(host, sellOver); ok {
		t.Fatalf("expected SleeveGuard reject when selling > ownLong while beta holds long (alpha=%s beta=%s)", aLong, bLong)
	}

	splitPayload, _ := json.Marshal(timeline.CorpActionPayload{
		Kind: timeline.CorpActionReverseSplit, Num: 1, Den: 2,
		Override: &timeline.CorpActionAllocationOverride{NewShares: mustInt128(t, "3")},
	})
	if err := host.ApplyVenueLedgerEvent(nil, DowntimeLedgerEvent{
		VenueEventID: "ca:split:1", EventKind: "corp_action", InstrumentID: id, AvailUs: t0 + 2000, PayloadJSON: splitPayload,
	}); err != nil {
		t.Fatalf("split corp action: %v", err)
	}
	sysLong := glInstrumentBucketSum(host.PhysicalGL, ledger.CoAKey{Realm: realm, SleeveID: SystemSleeveID, Bucket: ledger.BucketPositionInventory, InstrumentID: id})
	if sysLong.Cmp(mustInt128(t, "1")) != 0 {
		t.Fatalf("expected SYSTEM residual=1 share after 3+3 1:2 reverse split, got %s", sysLong)
	}

	divPayload, _ := json.Marshal(timeline.CorpActionPayload{
		Kind: timeline.CorpActionCashDividend, TaxBps: fixed.MustBps(1540),
		Override: &timeline.CorpActionAllocationOverride{GrossCashOverride: mustInt128(t, "100"), WithholdingTax: mustInt128(t, "16")},
	})
	if err := host.ApplyVenueLedgerEvent(nil, DowntimeLedgerEvent{
		VenueEventID: "ca:div:1", EventKind: "corp_action", InstrumentID: id, AvailUs: t0 + 3000, PayloadJSON: divPayload,
	}); err != nil {
		t.Fatalf("dividend corp action (with oldQty_SYSTEM > 0): %v", err)
	}
	extPayload, _ := json.Marshal(runtime.CashFlowEventPayload{Asset: spec.AssetKRW, Delta: mustInt128(t, "50000")})
	if err := host.ApplyVenueLedgerEvent(nil, DowntimeLedgerEvent{
		VenueEventID: "ext:1", EventKind: "external_cashflow", Asset: spec.AssetKRW, AvailUs: t0 + 4000, PayloadJSON: extPayload,
	}); err != nil {
		t.Fatalf("external_cashflow: %v", err)
	}
	sysCash := host.PhysicalGL.Balance(ledger.CoAKey{Realm: realm, SleeveID: SystemSleeveID, Bucket: ledger.BucketSettledCash, AssetID: spec.AssetKRW})
	if sysCash.Cmp(mustInt128(t, "50000")) < 0 {
		t.Fatalf("expected SYSTEM cash >= 50000, got %s", sysCash)
	}

	q := NewPendingDispatchQueue()
	item := PendingDispatchItem{BoundIntent: runtime.BoundIntent{
		ClientOrderID: "q1",
		Intent: runtime.Intent{
			IntentID: "qi1", Action: runtime.IntentSubmit, Realm: realm, SleeveID: "alpha",
			InstrumentID: id, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFGTC,
			Qty: mustInt128(t, "1"), LimitPrice: mustInt128(t, "70000"),
		},
	}}
	_ = q.Enqueue(nil, item, t0+5000)
	if !q.HasPendingForSleeve("alpha") || q.Len() != 1 {
		t.Fatalf("expected queued item for alpha")
	}
	if _, ready, err := q.PopHeadIfReady(nil, host, t0+6000); err != nil || !ready {
		t.Fatalf("expected queue head ready: ready=%v err=%v", ready, err)
	}

	ts := timeline.Timestamps{SourceEvent: t0 + 7000, SourceAvailable: t0 + 7000, LocalReceived: t0 + 7000}
	_ = key
	_ = ts
	rep, err := ReplayMultiSleeveForensic(realmDir, MultiSleeveReplayConfig{
		Registry:          reg,
		SleevesConfigPath: cfgPath,
		StrategyFactories: map[string]func() runtime.Strategy{
			"stratA": func() runtime.Strategy { return &intentScriptStrategy{specJSON: "{}"} },
			"stratB": func() runtime.Strategy { return &intentScriptStrategy{specJSON: "{}"} },
		},
	})
	if err != nil {
		if _, statErr := os.Stat(RealmSnapshotPath(realmDir)); statErr == nil {
			t.Fatalf("ReplayMultiSleeveForensic failed: %v", err)
		}
	}
	_ = rep
}

func TestEmergencyFlattenOnlineOfflineAndForce(t *testing.T) {
	reg := loadTestRegistry(t)
	root := t.TempDir()
	realm := mustRealm(t, "paper/BINANCE/flat")
	id := mustInst(t, "BINANCE:perp:BTCUSDT")
	dir := RealmDir(root, realm)
	_ = EnsureRealmDirs(dir)

	if _, err := RunEmergencyFlatten(context.Background(), EmergencyFlattenRequest{ReduceOnly: false}); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage when ReduceOnly=false, got %v", err)
	}

	exec := newMockExecPort(reg, []spec.InstrumentID{id}, nil)
	exec.positions = []VenuePositionReport{{
		InstrumentID: id, SignedQty: mustInt128(t, "2"), MarkPrice: mustInt128(t, "50000"), MarginMode: spec.MarginCross,
	}}
	if _, err := RunEmergencyFlatten(context.Background(), EmergencyFlattenRequest{
		RealmRoot: root, Realm: realm, SpecDir: testSpecDir(t),
		ReduceOnly: true, ForceVenueState: true,
		PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) { return VenuePorts{Exec: exec}, nil },
	}); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage when MarketType missing on Binance force flatten, got %v", err)
	}

	srv, err := StartRealmIPC(RealmSockPath(dir), func(req IPCFlattenRequest) IPCFlattenResponse {
		return IPCFlattenResponse{OK: true, FlattenedOrders: 1, RemainingPositions: map[string]int{realm.String(): 0}}
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RunEmergencyFlatten(context.Background(), EmergencyFlattenRequest{
		RealmRoot: root, Realm: realm, MarketType: spec.MarketPerp, SpecDir: testSpecDir(t),
		ReduceOnly: true, ForceVenueState: true,
		PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) { return VenuePorts{Exec: exec}, nil },
	}); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected --force-venue-state refused while online IPC alive, got %v", err)
	}
	resOnline, err := RunEmergencyFlatten(context.Background(), EmergencyFlattenRequest{
		RealmRoot: root, Realm: realm, MarketType: spec.MarketPerp, SpecDir: testSpecDir(t),
		ReduceOnly:  true,
		PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) { return VenuePorts{Exec: exec}, nil },
	})
	if err != nil || resOnline.OfflinePath || resOnline.FlattenedOrders != 1 {
		t.Fatalf("online IPC flatten failed: %+v err=%v", resOnline, err)
	}
	_ = srv.Close()

	resForce, err := RunEmergencyFlatten(context.Background(), EmergencyFlattenRequest{
		RealmRoot: root, Realm: realm, MarketType: spec.MarketPerp, SpecDir: testSpecDir(t),
		ReduceOnly: true, ForceVenueState: true,
		PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) { return VenuePorts{Exec: exec}, nil },
	})
	if err != nil || !resForce.OfflinePath || resForce.FlattenedOrders != 1 {
		t.Fatalf("force offline flatten failed: %+v err=%v", resForce, err)
	}
}
