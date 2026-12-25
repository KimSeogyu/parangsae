package execution

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestSingleRealmCancel3WayResetHaltAndOfflineFlatten(t *testing.T) {
	reg := loadTestRegistry(t)
	root := t.TempDir()
	realm := mustRealm(t, "paper/BINANCE/c3w")
	btcPerp := mustInst(t, "BINANCE:perp:BTCUSDT")
	dir := RealmDir(root, realm)
	_ = EnsureRealmDirs(dir)
	interner := spec.NewMutableInternerFrom(nil)
	key := interner.Intern(btcPerp, spec.BoardPERP)
	t0 := int64(1_770_000_000_000_000)

	st, _ := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: realm, DefaultSleeveID: "DEFAULT", ReportingCurrency: spec.AssetUSDT,
	}, &intentScriptStrategy{specJSON: "{}"})
	bootF, _ := buildBootstrapLedgerFact(ledger.BootstrapRequest{
		AvailUs: t0, DefaultSleeveID: "DEFAULT",
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetUSDT: mustInt128(t, "10000")},
		Positions: []ledger.BootstrapPosition{{
			SleeveID: "DEFAULT", InstrumentID: btcPerp, SignedQty: fixed.ScaleInt128,
			AvgEntry: mustInt128(t, "50000"), MarginMode: spec.MarginCross, InitialMargin: mustInt128(t, "5000"),
		}},
		Correlation: spec.CorrelationEnvelope{Realm: realm, SleeveID: "DEFAULT"},
	}, t0, "boot:c3w")
	_, _ = runtime.Step(st, bootF)

	exec := newMockExecPort(reg, []spec.InstrumentID{btcPerp}, map[spec.InstrumentID]spec.Board{btcPerp: spec.BoardPERP})
	exec.bal.Cash[spec.AssetUSDT] = mustInt128(t, "5000")
	exec.bal.Marks[btcPerp] = MarkReport{Price: mustInt128(t, "50000")}
	exec.positions = []VenuePositionReport{{
		InstrumentID: btcPerp, SignedQty: fixed.ScaleInt128, EntryPrice: mustInt128(t, "50000"),
		MarkPrice: mustInt128(t, "50000"), MarginMode: spec.MarginCross, InitialMargin: mustInt128(t, "5000"),
	}}

	ts := timeline.Timestamps{SourceEvent: t0 + 1000, SourceAvailable: t0 + 1000, LocalReceived: t0 + 1000}
	wm := timeline.NewHorizonWatermarkFact(ts, 0, true)
	_, _ = runtime.Step(st, wm)
	extF := timeline.NewControlFact(ts, timeline.FactExternalOrderSubmitted, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "ext-work",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "49000"), SubmittedAtUs: t0 + 1000,
	})
	_, _ = runtime.Step(st, extF)
	ackF := timeline.NewControlFact(ts, timeline.FactOrderAck, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: realm.String(), SleeveID: "DEFAULT",
		ClientOrderID: "ext-work", VenueOrderID: "V-WORK",
	})
	_, _ = runtime.Step(st, ackF)

	hdr := WALHeader{Env: spec.EnvPaper, Venue: spec.VenueIDBinance, Account: "c3w", StrategyID: "s1", CanonicalSpecSHA256: forwardTestSHA("{}")}
	wal, _ := CreateFramedLog(RealmActiveWALPath(dir), hdr)
	stSnap, _ := st.Snapshot()
	snap := RealmSnapshot{StrategyID: "s1", CanonicalSpecSHA256: hdr.CanonicalSpecSHA256, SnapshotWALSeq: 0}
	applyRuntimeSnapshotToRealm(&snap, stSnap)
	_ = SaveSnapshotAtomic(RealmSnapshotPath(dir), snap)

	h := &singleHost{
		cfg:      SingleRealmConfig{Realm: realm, RealmRoot: root, SpecDir: testSpecDir(t), MaxSlippageBps: fixed.MustBps(200), ResetHalt: true},
		realmDir: dir, reg: reg, interner: interner, state: st, wal: wal,
		ports: VenuePorts{Exec: exec}, nonces: map[spec.VenueID]uint64{}, cancelRetry: map[string]*cancelRetryState{},
		nowFn: func() int64 { return t0 + 5_000_000 },
	}
	if err := h.dispatchCancelIntent(context.Background(), runtime.BoundIntent{
		Intent: runtime.Intent{Action: runtime.IntentCancel, TargetClientOrderID: "ext-work"},
	}); err != nil {
		t.Fatalf("dispatchCancelIntent: %v", err)
	}
	if len(exec.canceled) != 1 || exec.canceled[0].VenueOrderID != "V-WORK" {
		t.Fatalf("expected working cancel dispatched, got %+v", exec.canceled)
	}
	exec.orderByCID["ext-work"] = OrderStatusReport{
		ClientOrderID: "ext-work", VenueOrderID: "V-WORK", InstrumentID: btcPerp, State: spec.StateCanceled,
	}
	_ = wal.Close()

	exec.submitErr = nil
	resOff, err := RunEmergencyFlatten(context.Background(), EmergencyFlattenRequest{
		RealmRoot: root, Realm: realm, MarketType: spec.MarketPerp, SpecDir: testSpecDir(t),
		ReduceOnly: true, MaxSlippageBps: fixed.MustBps(100),
		PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) {
			exec.positions = nil
			return VenuePorts{Exec: exec}, nil
		},
	})
	if err != nil || !resOff.OfflinePath || resOff.FlattenedOrders != 1 {
		t.Fatalf("WAL-backed offline flatten failed: res=%+v err=%v", resOff, err)
	}
}

func TestMultiSleeveSpinoffSettlementBorrowInterestCompactParity(t *testing.T) {
	reg := loadTestRegistry(t)
	realm := mustRealm(t, "paper/KRX/ms2")
	parentID := mustInst(t, "KRX:equity:005930")
	childID := mustInst(t, "KRX:equity:000660")
	root := t.TempDir()
	realmDir := RealmDir(root, realm)
	_ = EnsureRealmDirs(realmDir)

	doc := SleevesConfigDoc{
		SchemaVersion: 1, Realm: realm,
		Sleeves: []SleeveConfigEntry{
			{
				SleeveID: "alpha", StrategyID: "stratA", Universe: []spec.InstrumentID{parentID, childID},
				Boards:            map[string]spec.Board{parentID.String(): spec.BoardKOSPI, childID.String(): spec.BoardKOSPI},
				ReportingCurrency: spec.AssetKRW, BarInterval: "1d",
				AllocatedCapital: MoneyLimit{Asset: spec.AssetKRW, Amount: mustInt128(t, "500000")},
			},
			{
				SleeveID: "beta", StrategyID: "stratB", Universe: []spec.InstrumentID{parentID, childID},
				Boards:            map[string]spec.Board{parentID.String(): spec.BoardKOSPI, childID.String(): spec.BoardKOSPI},
				ReportingCurrency: spec.AssetKRW, BarInterval: "1d",
				AllocatedCapital: MoneyLimit{Asset: spec.AssetKRW, Amount: mustInt128(t, "500000")},
			},
		},
	}
	cfgPath := writeTestSleevesConfig(t, doc)
	interner := spec.NewMutableInternerFrom(nil)
	interner.Intern(parentID, spec.BoardKOSPI)
	interner.Intern(childID, spec.BoardKOSPI)
	host, _ := NewMultiSleeveHost(realm, reg, interner, nil)
	for _, e := range doc.Sleeves {
		host.Sleeves[e.SleeveID], _ = initReplaySleeveHost(RealmSnapshot{}, e, replayHostDeps{
			realm: realm, reg: reg, interner: interner, fac: func() runtime.Strategy { return &intentScriptStrategy{specJSON: "{}"} },
		})
	}

	hdr := WALHeader{
		Env: spec.EnvPaper, Venue: spec.VenueIDKRX, Account: "ms2",
		Sleeves: map[string]WALSleeveHeader{
			"alpha": {StrategyID: "stratA"},
			"beta":  {StrategyID: "stratB"},
		},
	}
	wal, _ := CreateFramedLog(RealmActiveWALPath(realmDir), hdr)
	t0 := int64(1_770_000_000_000_000)
	bootReq := ledger.BootstrapRequest{
		AvailUs: t0, SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(t, "1000000")},
		SleeveAllocations: map[string]map[spec.AssetID]fixed.Int128{
			"alpha": {spec.AssetKRW: mustInt128(t, "500000")},
			"beta":  {spec.AssetKRW: mustInt128(t, "500000")},
		},
		Correlation: spec.CorrelationEnvelope{Realm: realm},
	}
	bf, _ := buildBootstrapLedgerFact(bootReq, t0, "boot:ms2")
	_ = host.CommitAndStepControl(wal, bf, WALKindLedgerEvent, spec.StateNone)

	commitFill := func(sid, cid string, tsUs int64) {
		key := interner.Intern(parentID, spec.BoardKOSPI)
		ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
		qty := mustInt128(t, "2")
		px := mustInt128(t, "10000")
		disp := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
			RealmKey: realm.String(), SleeveID: sid, ClientOrderID: cid,
			Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit),
			TIF: encodeTIFUint8(spec.TIFGTC), Qty: qty, LimitPrice: px, SubmittedAtUs: tsUs,
		})
		_ = host.CommitAndStepControl(wal, disp, WALKindPreSubmit, spec.StateDispatching)
		ack := timeline.NewControlFact(ts, timeline.FactOrderAck, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: realm.String(),
			SleeveID: sid, ClientOrderID: cid, VenueOrderID: "V-" + cid,
		})
		_ = host.CommitAndStepControl(wal, ack, WALKindEvent, spec.StateAcked)
		fill := timeline.NewControlFact(ts, timeline.FactOrderFill, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: realm.String(),
			SleeveID: sid, ClientOrderID: cid, VenueOrderID: "V-" + cid,
			FeeAsset: string(spec.AssetKRW), Qty: qty, Price: px,
		})
		_ = host.CommitAndStepControl(wal, fill, WALKindFill, spec.StateFilled)
	}
	commitFill("alpha", "ord-a1", t0+100)
	commitFill("beta", "ord-b1", t0+200)

	spinPayload, _ := json.Marshal(timeline.CorpActionPayload{
		Kind: timeline.CorpActionSpinoff, Num: 1, Den: 3, EntitlementInstrumentID: childID.String(),
	})
	if err := host.ApplyVenueLedgerEvent(wal, DowntimeLedgerEvent{
		VenueEventID: "spin:1", EventKind: "corp_action", InstrumentID: parentID, AvailUs: t0 + 500, PayloadJSON: spinPayload,
	}); err != nil {
		t.Fatalf("spinoff: %v", err)
	}
	if sysChild := glInstrumentBucketSum(host.PhysicalGL, ledger.CoAKey{
		Realm: realm, SleeveID: SystemSleeveID, Bucket: ledger.BucketPositionInventory, InstrumentID: childID,
	}); sysChild.Cmp(mustInt128(t, "1")) != 0 {
		t.Fatalf("expected SYSTEM residual spinoff child=1, got %s", sysChild)
	}

	maturedUs := t0 + 5*24*3600*1_000_000
	snapBeforeSettle, _ := host.PhysicalGL.Snapshot()
	var totalPending fixed.Int128
	for _, ps := range snapBeforeSettle.PendingSettlements {
		if ps.Asset == spec.AssetKRW && ps.RemainingAmount.Sign() > 0 {
			totalPending, _ = totalPending.Add(ps.RemainingAmount)
		}
	}
	if totalPending.Sign() > 0 {
		settlePayload, _ := json.Marshal(runtime.SettlementMaturedPayload{Asset: spec.AssetKRW, Amount: totalPending})
		if err := host.ApplyVenueLedgerEvent(wal, DowntimeLedgerEvent{
			VenueEventID: "settle:1", EventKind: "settlement_matured", Asset: spec.AssetKRW, AvailUs: maturedUs, PayloadJSON: settlePayload,
		}); err != nil {
			t.Fatalf("settlement_matured: %v", err)
		}
	}

	intPayload, _ := json.Marshal(runtime.InterestOverridePayload{Asset: spec.AssetKRW, Amount: mustInt128(t, "1001")})
	if err := host.ApplyVenueLedgerEvent(wal, DowntimeLedgerEvent{
		VenueEventID: "int:1", EventKind: "interest_settled", Asset: spec.AssetKRW, AvailUs: maturedUs + 1000, PayloadJSON: intPayload,
	}); err != nil {
		t.Fatalf("interest_settled: %v", err)
	}
	newWAL, err := CompactMultiSleeve(CompactMultiRequest{
		RealmDir: realmDir, WAL: wal, Host: host, Header: hdr,
		LastReconciledLedgerUs: map[spec.Realm]int64{}, Nonces: map[spec.VenueID]uint64{},
		NowUs: maturedUs + 2000, RetentionDays: 30,
	})
	if err != nil {
		t.Fatalf("CompactMultiSleeve: %v", err)
	}
	_ = newWAL.Close()

	rep, err := ReplayMultiSleeveForensic(realmDir, MultiSleeveReplayConfig{
		Registry:          reg,
		SleevesConfigPath: cfgPath,
		StrategyFactories: map[string]func() runtime.Strategy{
			"stratA": func() runtime.Strategy { return &intentScriptStrategy{specJSON: "{}"} },
			"stratB": func() runtime.Strategy { return &intentScriptStrategy{specJSON: "{}"} },
		},
	})
	if err != nil {
		t.Fatalf("ReplayMultiSleeveForensic after CompactMultiSleeve: %v", err)
	}
	livePhys, _ := host.PhysicalGL.Snapshot()
	if len(rep.PhysicalGL.Balances) != len(livePhys.Balances) {
		t.Fatalf("multi-sleeve replay GL balance count mismatch: replay=%d live=%d", len(rep.PhysicalGL.Balances), len(livePhys.Balances))
	}
	for k, want := range livePhys.Balances {
		if got := rep.PhysicalGL.Balances[k]; got.Cmp(want) != 0 {
			t.Fatalf("multi-sleeve GL balance mismatch for %+v: replay=%s live=%s", k, got, want)
		}
	}
	for _, sid := range []string{"alpha", "beta"} {
		liveSnap, err := host.Sleeves[sid].State.Snapshot()
		if err != nil {
			t.Fatalf("snapshot sleeve %s: %v", sid, err)
		}
		if rep.SleeveStates[sid].RollingHash != liveSnap.RollingHash {
			t.Fatalf("sleeve %s RollingHash mismatch: replay=%d live=%d", sid, rep.SleeveStates[sid].RollingHash, liveSnap.RollingHash)
		}
	}
}

type maxCapTestPosRule struct {
	limit fixed.Int128
}

func (r maxCapTestPosRule) MaxPositionAbsQty(spec.PositionRiskContext) (*fixed.Int128, error) {
	v := r.limit
	return &v, nil
}

func TestExecutionEdgeCoverage(t *testing.T) {
	reg := loadTestRegistry(t)
	realm := mustRealm(t, "paper/KRX/edge1")
	id := mustInst(t, "KRX:equity:005930")
	interner := spec.NewMutableInternerFrom(nil)
	interner.Intern(id, spec.BoardKOSPI)
	alerts := &mockAlertSink{}
	host, err := NewMultiSleeveHost(realm, reg, interner, nil)
	if err != nil {
		t.Fatalf("NewMultiSleeveHost: %v", err)
	}
	host.AlertSink = alerts
	entry := SleeveConfigEntry{
		SleeveID: "alpha", StrategyID: "stratA", Universe: []spec.InstrumentID{id},
		Boards:            map[string]spec.Board{id.String(): spec.BoardKOSPI},
		ReportingCurrency: spec.AssetKRW, BarInterval: "1d",
		AllocatedCapital: MoneyLimit{Asset: spec.AssetKRW, Amount: mustInt128(t, "500000")},
	}
	host.Sleeves["alpha"], err = initReplaySleeveHost(RealmSnapshot{}, entry, replayHostDeps{
		realm: realm, reg: reg, interner: interner, fac: func() runtime.Strategy { return &intentScriptStrategy{specJSON: "{}"} },
	})
	if err != nil {
		t.Fatalf("initReplaySleeveHost: %v", err)
	}

	t0 := int64(1_770_000_000_000_000)
	q := NewPendingDispatchQueue()
	_ = q.Enqueue(nil, PendingDispatchItem{BoundIntent: runtime.BoundIntent{
		ClientOrderID: "q-sell",
		Intent: runtime.Intent{
			IntentID: "qs", Action: runtime.IntentSubmit, Realm: realm, SleeveID: "alpha",
			InstrumentID: id, Side: spec.SideSell, OrderType: spec.OrderLimit, TIF: spec.TIFGTC, Qty: mustInt128(t, "1"),
		},
	}}, t0)
	_ = q.Enqueue(nil, PendingDispatchItem{BoundIntent: runtime.BoundIntent{
		ClientOrderID: "q-buy",
		Intent: runtime.Intent{
			IntentID: "qb", Action: runtime.IntentSubmit, Realm: realm, SleeveID: "alpha",
			InstrumentID: id, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFGTC, Qty: mustInt128(t, "1"),
		},
	}}, t0+1)
	if err := q.DropOppositeSide(nil, host, dropOppositeReq{id: id, side: spec.SideBuy, nowUs: t0 + 2}); err != nil {
		t.Fatalf("DropOppositeSide: %v", err)
	}
	if q.Len() != 1 || q.Items()[0].BoundIntent.ClientOrderID != "q-buy" {
		t.Fatalf("expected only q-buy retained after DropOppositeSide, got %+v", q.Items())
	}

	borrowPayload, _ := json.Marshal(runtime.BorrowFeeOverridePayload{InstrumentID: id, Amount: mustInt128(t, "100")})
	if err := host.ApplyVenueLedgerEvent(nil, DowntimeLedgerEvent{
		VenueEventID: "bf:zero", EventKind: "borrow_fee_settled", InstrumentID: id, AvailUs: t0 + 10, PayloadJSON: borrowPayload,
	}); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage on borrow_fee_settled with 0 shorts, got %v", err)
	}
	if !host.Sleeves["alpha"].State.IsHalted(realm) || len(alerts.events) == 0 || alerts.events[len(alerts.events)-1].Code != "borrow_fee_no_shorts" {
		t.Fatalf("expected HaltManual + borrow_fee_no_shorts alert, halted=%v alerts=%+v", host.Sleeves["alpha"].State.IsHalted(realm), alerts.events)
	}

	root := t.TempDir()
	exec := newMockExecPort(reg, []spec.InstrumentID{id}, map[spec.InstrumentID]spec.Board{id: spec.BoardKOSPI})
	exec.bal.Marks[id] = MarkReport{Price: mustInt128(t, "70000")}
	if err := RunLiveSingleRealm(context.Background(), SingleRealmConfig{
		Realm: realm, RealmRoot: root, Registry: reg, StrategyID: "filings-test",
		SelectsByFilings: true, ReportingCurrency: spec.AssetKRW, BarInterval: "1d",
		StrategyFactory: func() runtime.Strategy { return &strictJSONStrategy{} },
		Once:            true, PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) { return VenuePorts{Exec: exec}, nil },
	}); err != nil {
		t.Fatalf("RunLiveSingleRealm with SelectsByFilings + empty Universe + Registry fallback: %v", err)
	}

	bRealm := mustRealm(t, "paper/BINANCE/posrule")
	btc := mustInst(t, "BINANCE:perp:BTCUSDT")
	bDir := RealmDir(t.TempDir(), bRealm)
	_ = EnsureRealmDirs(bDir)
	bInterner := spec.NewMutableInternerFrom(nil)
	bInterner.Intern(btc, "")
	bState, _ := runtime.NewRuntimeState(runtime.RunConfig{Mode: runtime.RunModeOnline, Registry: reg, Interner: bInterner, DefaultRealm: bRealm, DefaultSleeveID: "DEFAULT"}, &strictJSONStrategy{})
	bWAL, _ := CreateFramedLog(RealmActiveWALPath(bDir), WALHeader{Env: spec.EnvPaper, Venue: spec.VenueIDBinance, Account: "posrule"})
	defer func() { _ = bWAL.Close() }()
	bExec := newMockExecPort(reg, []spec.InstrumentID{btc}, nil)
	bExec.positions = []VenuePositionReport{{InstrumentID: btc, SignedQty: mustInt128(t, "5"), MarkPrice: mustInt128(t, "50000")}}
	bExec.bal.Marks[btc] = MarkReport{Price: mustInt128(t, "50000")}
	if err := (&Step2Context{
		Realm: bRealm, State: bState, WAL: bWAL, Interner: bInterner, Registry: reg, Exec: bExec,
		Universe: []spec.InstrumentID{btc}, PositionRules: []spec.PositionRiskRule{maxCapTestPosRule{limit: mustInt128(t, "2")}},
		NowFn: func() int64 { return t0 + 100 },
	}).evaluatePositionRiskRules(context.Background(), bExec.bal, bExec.positions); err != nil {
		t.Fatalf("evaluatePositionRiskRules: %v", err)
	}
	if len(bExec.submitted) != 1 || !bExec.submitted[0].ReduceOnly || bExec.submitted[0].Qty.Cmp(mustInt128(t, "3")) != 0 {
		t.Fatalf("expected 1 ReduceOnly trim order for qty=3, got %+v", bExec.submitted)
	}
}

func forwardTestSHA(s string) string {
	return "sha256:" + s
}

type strictJSONStrategy struct {
	count int
}

func (s *strictJSONStrategy) OnFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}

func (s *strictJSONStrategy) OnDecision(int64, runtime.PortfolioView) ([]runtime.Intent, error) {
	return nil, nil
}

func (s *strictJSONStrategy) OnWarmupFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}

func (s *strictJSONStrategy) Ready() bool           { return true }
func (s *strictJSONStrategy) CanonicalSpec() string { return "{}" }
func (s *strictJSONStrategy) Snapshot() ([]byte, error) {
	return json.Marshal(struct {
		Count int `json:"count"`
	}{Count: s.count})
}

func (s *strictJSONStrategy) Restore(data []byte) error {
	var st struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return err
	}
	s.count = st.Count
	return nil
}

func TestLiveCrashRecoveryAndZeroBootstrapPositions(t *testing.T) {
	reg := loadTestRegistry(t)
	root := t.TempDir()
	realm := mustRealm(t, "paper/BINANCE/crashrec")
	btcPerp := mustInst(t, "BINANCE:perp:BTCUSDT")
	exec := newMockExecPort(reg, []spec.InstrumentID{btcPerp}, map[spec.InstrumentID]spec.Board{btcPerp: spec.BoardPERP})
	exec.bal.Cash[spec.AssetUSDT] = mustInt128(t, "10000")
	exec.positions = []VenuePositionReport{
		{InstrumentID: btcPerp, SignedQty: fixed.Int128{}, MarginMode: spec.MarginCross},
	}

	req, _, err := BuildBootstrapFromBroker(context.Background(), exec, BootstrapBuildReq{
		Realm: realm, DefaultSleeveID: "DEFAULT", Universe: []spec.InstrumentID{btcPerp}, Registry: reg, NowUs: 1_770_000_000_000_000,
	})
	if err != nil || len(req.Positions) != 0 {
		t.Fatalf("expected zero-qty position skipped, got len=%d err=%v", len(req.Positions), err)
	}
	gl, _ := ledger.NewGLControl(realm, reg, spec.NewMutableInternerFrom(nil), nil)
	if _, err := gl.ApplyBootstrap(req); err != nil {
		t.Fatalf("ApplyBootstrap failed with zero-qty broker report: %v", err)
	}

	exec.positions = nil
	cfg := SingleRealmConfig{
		Realm: realm, RealmRoot: root, SpecDir: testSpecDir(t), StrategyID: "strict",
		StrategyFactory:     func() runtime.Strategy { return &strictJSONStrategy{count: 1} },
		ReportingCurrency:   spec.AssetUSDT,
		BarInterval:         "1d",
		Universe:            []spec.InstrumentID{btcPerp},
		Boards:              map[spec.InstrumentID]spec.Board{btcPerp: spec.BoardPERP},
		BootstrapFromBroker: true,
		Once:                true,
		PortFactory:         func(spec.Realm, spec.MarketType) (VenuePorts, error) { return VenuePorts{Exec: exec}, nil },
	}
	if err := RunLiveSingleRealm(context.Background(), cfg); err != nil {
		t.Fatalf("fresh RunLiveSingleRealm: %v", err)
	}
	cfg.BootstrapFromBroker = false
	if err := RunLiveSingleRealm(context.Background(), cfg); err != nil {
		t.Fatalf("restart RunLiveSingleRealm: %v", err)
	}
	snapPath := RealmSnapshotPath(RealmDir(root, realm))
	snap, _ := LoadAndVerifySnapshot(snapPath)
	snap.StrategySnapshot = nil
	snap.SnapshotWALSeq = 0
	_ = SaveSnapshotAtomic(snapPath, snap)
	if err := RunLiveSingleRealm(context.Background(), cfg); err != nil {
		t.Fatalf("restart with nil StrategySnapshot at seq 0: %v", err)
	}

	krxRealm := mustRealm(t, "paper/KRX/mscrash")
	krxID := mustInst(t, "KRX:equity:005930")
	krxExec := newMockExecPort(reg, []spec.InstrumentID{krxID}, map[spec.InstrumentID]spec.Board{krxID: spec.BoardKOSPI})
	krxExec.bal.Cash[spec.AssetKRW] = mustInt128(t, "500000")
	krxExec.bal.ProjectedTotal[spec.AssetKRW] = mustInt128(t, "500000")
	cfgPath := writeTestSleevesConfig(t, SleevesConfigDoc{
		SchemaVersion: 1, Realm: krxRealm,
		Sleeves: []SleeveConfigEntry{{
			SleeveID: "sA", StrategyID: "strict", Universe: []spec.InstrumentID{krxID},
			Boards: map[string]spec.Board{krxID.String(): spec.BoardKOSPI}, ReportingCurrency: spec.AssetKRW,
			BarInterval: "1d", AllocatedCapital: MoneyLimit{Asset: spec.AssetKRW, Amount: mustInt128(t, "500000")},
		}},
	})
	mCfg := MultiSleeveLiveConfig{
		Realm: krxRealm, RealmRoot: root, SpecDir: testSpecDir(t), SleevesConfigPath: cfgPath,
		BootstrapFromBroker: true, Once: true,
		StrategyMeta: map[string]StrategyRuntimeMeta{
			"strict": {Factory: func() runtime.Strategy { return &strictJSONStrategy{count: 2} }, AssetClass: spec.AssetClass("KRX_EQUITY")},
		},
		PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) { return VenuePorts{Exec: krxExec}, nil },
	}
	if err := RunLiveMultiSleeve(context.Background(), mCfg); err != nil {
		t.Fatalf("fresh RunLiveMultiSleeve: %v", err)
	}
	mCfg.BootstrapFromBroker = false
	if err := RunLiveMultiSleeve(context.Background(), mCfg); err != nil {
		t.Fatalf("restart RunLiveMultiSleeve: %v", err)
	}
}
