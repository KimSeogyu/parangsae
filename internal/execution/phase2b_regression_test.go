package execution

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestPhase2bRegressionCrossRealmStep2AndFlattenIsolation(t *testing.T) {
	reg := loadTestRegistry(t)
	root := t.TempDir()
	spotRealm := mustRealm(t, "paper/BINANCE/spot_iso")
	perpRealm := mustRealm(t, "paper/BINANCE/perp_iso")
	btcSpot := mustInst(t, "BINANCE:spot:BTCUSDT")
	btcPerp := mustInst(t, "BINANCE:perp:BTCUSDT")
	doc := testCarryGroupDoc(spotRealm, perpRealm)
	doc.HedgeGroupID = "iso-reg-01"
	groupDir := HedgeGroupDir(root, spec.EnvPaper, doc.HedgeGroupID)
	_ = EnsureRealmDirs(groupDir)

	interner := spec.NewMutableInternerFrom(nil)
	sKey := interner.Intern(btcSpot, "")
	pKey := interner.Intern(btcPerp, "")
	st, err := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: spotRealm, DefaultSleeveID: "carry",
		InstrumentRealms:  groupInstrumentRealms(doc),
		ReportingCurrency: spec.AssetUSDT, BarInterval: "1h",
		MarginRules: map[spec.VenueID]spec.MarginRule{spec.VenueIDBinance: nil},
	}, &strictJSONStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	wal, _ := CreateFramedLog(HedgeGroupWALPath(groupDir), WALHeader{Magic: walMagicGroup, Env: spec.EnvPaper, HedgeGroupID: doc.HedgeGroupID, StrategyID: "s1"})
	wal.SetDefaultCorrelationRealm(spotRealm)
	defer func() { _ = wal.Close() }()

	t0 := int64(1_770_000_000_000_000)
	stepBoot := func(r spec.Realm) {
		f, _ := buildBootstrapLedgerFact(ledger.BootstrapRequest{
			AvailUs: t0, DefaultSleeveID: "carry",
			SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetUSDT: mustInt128(t, "20000")},
			Correlation:     spec.CorrelationEnvelope{Realm: r, SleeveID: "carry"},
		}, t0, "boot:"+r.String())
		rec, _ := EncodeFactWALRecord(f, WALTransition{Kind: WALKindLedgerEvent}, interner)
		_, _ = wal.AppendAndSync(rec)
		_, _ = runtime.Step(st, f)
	}
	stepBoot(spotRealm)
	stepBoot(perpRealm)

	stepCtrl := func(f timeline.Fact, kind string, after spec.OrderState) {
		rec, _ := EncodeFactWALRecord(f, WALTransition{Kind: kind, After: after}, interner)
		_, _ = wal.AppendAndSync(rec)
		if _, err := runtime.Step(st, f); err != nil {
			t.Fatalf("Step(%v): %v", f.Kind, err)
		}
	}
	ts := timeline.Timestamps{SourceEvent: t0 + 1, SourceAvailable: t0 + 1, LocalReceived: t0 + 1}
	stepCtrl(timeline.NewControlFact(ts, timeline.FactOrderDispatched, sKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: spotRealm.String(), SleeveID: "carry", ClientOrderID: "spot-unk",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "50000"), SubmittedAtUs: t0 + 1,
	}), WALKindPreSubmit, spec.StateDispatching)
	stepCtrl(timeline.NewControlFact(ts, timeline.FactOrderUnknown, sKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, OrderAction: timeline.OrderActionSubmit,
		RealmKey: spotRealm.String(), SleeveID: "carry", ClientOrderID: "spot-unk",
	}), WALKindEvent, spec.StateUnknownSubmit)
	stepCtrl(timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, ReasonCode: "halt_triggered",
		HaltReasonMask: uint16(runtime.HaltReconcileUnknown), RealmKey: spotRealm.String(),
	}), WALKindHalt, spec.StateNone)

	stepCtrl(timeline.NewControlFact(ts, timeline.FactOrderDispatched, pKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: perpRealm.String(), SleeveID: "carry", ClientOrderID: "perp-ack",
		Side: encodeSideUint8(spec.SideSell), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "50000"), SubmittedAtUs: t0 + 1,
	}), WALKindPreSubmit, spec.StateDispatching)
	stepCtrl(timeline.NewControlFact(ts, timeline.FactOrderAck, pKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: perpRealm.String(), SleeveID: "carry",
		ClientOrderID: "perp-ack", VenueOrderID: "V-PERP-1",
	}), WALKindEvent, spec.StateAcked)

	perpExec := newMockExecPort(reg, []spec.InstrumentID{btcPerp}, nil)
	perpExec.bal.Cash[spec.AssetUSDT] = mustInt128(t, "20000")
	perpExec.bal.Marks[btcPerp] = MarkReport{Price: mustInt128(t, "50000"), TsUtcUs: t0 + 2}
	perpExec.orderByCID["perp-ack"] = OrderStatusReport{
		ClientOrderID: "perp-ack", VenueOrderID: "V-PERP-1", InstrumentID: btcPerp,
		Side: spec.SideSell, Qty: mustInt128(t, "0.1"), State: spec.StateAcked,
	}

	s2Perp := &Step2Context{
		Realm: perpRealm, State: st, WAL: wal, Interner: interner, Registry: reg,
		Exec: perpExec, Universe: []spec.InstrumentID{btcPerp},
		LastReconciledLedgerUs: make(map[spec.Realm]int64), NowFn: func() int64 { return t0 + 2 },
	}
	if err := RunStep2Reconcile(context.Background(), s2Perp); err != nil {
		t.Fatalf("RunStep2Reconcile(perpRealm): %v", err)
	}
	if len(perpExec.canceled) > 0 {
		t.Fatalf("unexpected perp cancel during Step2: %+v", perpExec.canceled)
	}
	if wo, ok := st.OrderIncludingTerminal("spot-unk"); !ok || wo.State != spec.StateUnknownSubmit {
		t.Fatalf("perp Step2 touched spot-unk order: ok=%v wo=%+v", ok, wo)
	}
	perpExec.orderByCID["perp-ack"] = OrderStatusReport{
		ClientOrderID: "perp-ack", VenueOrderID: "V-PERP-1", InstrumentID: btcPerp,
		Side: spec.SideSell, Qty: mustInt128(t, "0.1"), State: spec.StateCanceled,
	}
	if _, err := executeStateFlatten(context.Background(), flattenCtx{
		realm: perpRealm, state: st, wal: wal, interner: interner, reg: reg,
		exec: perpExec, slip: fixed.MustBps(50), nowUs: t0 + 3, sleeveID: "carry",
	}); err != nil {
		t.Fatalf("executeStateFlatten(perpRealm) failed due to spotRealm order: %v", err)
	}
	if len(perpExec.canceled) != 1 || perpExec.canceled[0].ClientOrderID != "perp-ack" {
		t.Fatalf("expected only perp-ack canceled by perp flatten, got %+v", perpExec.canceled)
	}
}

func TestPhase2bRegressionPerLegMaxDailyLossRolloverAndExternalCashflowCap(t *testing.T) {
	reg := loadTestRegistry(t)
	root := t.TempDir()
	spotRealm := mustRealm(t, "paper/BINANCE/spot_mdl")
	perpRealm := mustRealm(t, "paper/BINANCE/perp_mdl")
	btcSpot := mustInst(t, "BINANCE:spot:BTCUSDT")
	ethSpot := mustInst(t, "BINANCE:spot:ETHUSDT")
	btcPerp := mustInst(t, "BINANCE:perp:BTCUSDT")
	doc := testCarryGroupDoc(spotRealm, perpRealm)
	doc.HedgeGroupID = "mdl-reg-01"
	doc.MaxGroupDailyLoss = MoneyLimit{Asset: spec.AssetUSDT, Amount: mustInt128(t, "500000")}
	doc.Legs[0].MaxDailyLoss = MoneyLimit{Asset: spec.AssetUSDT, Amount: mustInt128(t, "500")}
	doc.Legs = append(doc.Legs, HedgeGroupLegConfig{
		Realm: spotRealm, SleeveID: "carry", InstrumentID: ethSpot, HedgeRatio: mustInt128(t, "1"),
		MaxOrderNotional: MoneyLimit{Asset: spec.AssetUSDT, Amount: mustInt128(t, "20000")},
		MaxDailyLoss:     MoneyLimit{Asset: spec.AssetUSDT, Amount: mustInt128(t, "2000")},
	})
	groupDir := HedgeGroupDir(root, spec.EnvPaper, doc.HedgeGroupID)
	_ = EnsureRealmDirs(groupDir)

	interner := spec.NewMutableInternerFrom(nil)
	interner.Intern(btcSpot, "")
	interner.Intern(ethSpot, "")
	interner.Intern(btcPerp, "")
	st, err := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: spotRealm, DefaultSleeveID: "carry", InstrumentRealms: groupInstrumentRealms(doc),
		ReportingCurrency: spec.AssetUSDT, BarInterval: "1h",
		MarginRules: map[spec.VenueID]spec.MarginRule{spec.VenueIDBinance: nil},
	}, &strictJSONStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	wal, _ := CreateFramedLog(HedgeGroupWALPath(groupDir), WALHeader{Magic: walMagicGroup, Env: spec.EnvPaper, HedgeGroupID: doc.HedgeGroupID, StrategyID: "s1"})
	wal.SetDefaultCorrelationRealm(spotRealm)
	defer func() { _ = wal.Close() }()

	t0 := int64(1_770_000_000_000_000)
	alerts := &mockAlertSink{}
	spotExec := newMockExecPort(reg, []spec.InstrumentID{btcSpot, ethSpot}, nil)
	perpExec := newMockExecPort(reg, []spec.InstrumentID{btcPerp}, nil)
	h := &groupHost{
		cfg:      HedgeGroupLiveConfig{Env: spec.EnvPaper, RealmRoot: root, Registry: reg, StrategyID: "s1", AlertSink: alerts},
		doc:      doc,
		groupDir: groupDir, primary: spotRealm, realms: []spec.Realm{perpRealm, spotRealm},
		reg: reg, interner: interner, state: st, wal: wal,
		ports:     map[spec.Realm]VenuePorts{spotRealm: {Exec: spotExec}, perpRealm: {Exec: perpExec}},
		watchdogs: make(map[spec.Realm]*Watchdog), metaCaches: make(map[spec.Realm]*SessionMetaCache),
		lastReconcile: make(map[spec.Realm]int64), nonces: make(map[spec.VenueID]uint64),
		prevSpotQty: make(map[string]fixed.Int128), pendingLiqU: make(map[string]string),
		coord: CoordinatorSnapshot{HedgeGroupID: doc.HedgeGroupID, State: CoordIdle},
		nowFn: func() int64 { return t0 },
		receipt: &forward.VerifiedReceiptV2{Payload: forward.ReceiptPayloadV2{
			ReportingCurrency: spec.AssetUSDT, InitialCapitalReporting: "10000",
			InitialCapital:   map[spec.Realm]map[spec.AssetID]string{spotRealm: {spec.AssetUSDT: "5000"}, perpRealm: {spec.AssetUSDT: "5000"}},
			InstrumentRealms: map[spec.InstrumentID]spec.Realm{btcSpot: spotRealm, ethSpot: spotRealm, btcPerp: perpRealm},
		}},
	}
	ensureCoordinatorMaps(&h.coord)
	for _, r := range h.realms {
		if err := h.initOneMemberWatchdog(r, nil); err != nil {
			t.Fatal(err)
		}
		h.watchdogs[r].Enable(t0)
	}
	if h.watchdogs[spotRealm].maxLoss == nil || h.watchdogs[spotRealm].maxLoss.Amount.Cmp(mustInt128(t, "500")) != 0 {
		t.Fatalf("expected strictest spotRealm maxLoss=500, got %+v", h.watchdogs[spotRealm].maxLoss)
	}

	seedBoot := func(r spec.Realm, amt string) {
		f, _ := buildBootstrapLedgerFact(ledger.BootstrapRequest{
			AvailUs: t0, DefaultSleeveID: "carry",
			SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetUSDT: mustInt128(t, amt)},
			Correlation:     spec.CorrelationEnvelope{Realm: r, SleeveID: "carry"},
		}, t0, "boot:"+r.String())
		_ = h.commitAndStepControlFact(f, WALKindLedgerEvent, spec.StateNone)
	}
	seedBoot(spotRealm, "5000")
	seedBoot(perpRealm, "5000")

	spotExec.ledgerEvents = []DowntimeLedgerEvent{{
		VenueEventID: "cf-breach-1", EventKind: "external_cashflow", Asset: spec.AssetUSDT, Amount: mustInt128(t, "1000"), AvailUs: t0 + 10,
		PayloadJSON: []byte(`{"asset":"USDT","delta":"1000","sleeve_id":"carry"}`),
	}}
	if err := h.maintainMemberRealm(context.Background(), spotRealm, t0+10); err != nil {
		t.Fatal(err)
	}
	if st.DailyPnLBaseline(spotRealm).RolloverDate == "" {
		t.Fatalf("expected RolloverDate populated on spotRealm by maintainMemberRealm")
	}
	h.checkGroupCapitalCapOnDeposit(context.Background(), t0+10)
	if st.HaltReasons(spotRealm)&runtime.HaltCapitalCap == 0 || !h.coord.EntryHalted {
		t.Fatalf("expected HaltCapitalCap and EntryHalted after deposit cap breach")
	}

	h.coord.EntryHalted = false
	h.coord.EntryHaltReason = ""
	ts := timeline.Timestamps{SourceEvent: t0 + 20, SourceAvailable: t0 + 20, LocalReceived: t0 + 20}
	mf := timeline.NewMarkIndexFact(ts, interner.Intern(btcSpot, ""), timeline.MarkIndexPayload{Mark: mustInt128(t, "50000"), Index: mustInt128(t, "50000")})
	recM, _ := EncodeFactWALRecord(mf, WALTransition{Kind: WALKindFACT}, interner)
	_, _ = wal.AppendAndSync(recM)
	_, _ = runtime.Step(st, mf)

	withdrawPayload, _ := json.Marshal(runtime.CashFlowEventPayload{SleeveID: "carry", Asset: spec.AssetUSDT, Delta: mustInt128(t, "-1000")})
	if err := h.commitAndStepControlFact(timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, ReasonCode: "external_cashflow",
		RealmKey: spotRealm.String(), SleeveID: "carry", VenueEventID: "loss-sim", RawJSON: withdrawPayload,
	}), WALKindLedgerEvent, spec.StateNone); err != nil {
		t.Fatal(err)
	}
	lossKey := interner.Intern(btcSpot, "")
	if err := h.commitAndStepControlFact(timeline.NewControlFact(ts, timeline.FactOrderDispatched, lossKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: spotRealm.String(), SleeveID: "carry", ClientOrderID: "loss-ord",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.05"), LimitPrice: mustInt128(t, "50000"), SubmittedAtUs: t0 + 20,
	}), WALKindPreSubmit, spec.StateDispatching); err != nil {
		t.Fatal(err)
	}
	if err := h.commitAndStepControlFact(timeline.NewControlFact(ts, timeline.FactOrderAck, lossKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: spotRealm.String(), SleeveID: "carry",
		ClientOrderID: "loss-ord", VenueOrderID: "V-LOSS",
	}), WALKindEvent, spec.StateAcked); err != nil {
		t.Fatal(err)
	}
	if err := h.commitAndStepControlFact(timeline.NewControlFact(ts, timeline.FactOrderFill, lossKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: spotRealm.String(), SleeveID: "carry",
		ClientOrderID: "loss-ord", VenueOrderID: "V-LOSS", VenueFillID: "F-LOSS",
		Qty: mustInt128(t, "0.05"), Price: mustInt128(t, "50000"), FeeAsset: "USDT", Fee: mustInt128(t, "700"),
	}), WALKindFill, spec.StateFilled); err != nil {
		t.Fatal(err)
	}

	if err := h.maintainMemberRealm(context.Background(), spotRealm, t0+30); err != nil {
		t.Fatal(err)
	}
	if st.HaltReasons(spotRealm)&runtime.HaltDailyLoss == 0 || !h.coord.EntryHalted {
		t.Fatalf("expected HaltDailyLoss and EntryHalted on leg daily loss breach")
	}
}

func TestPhase2bRegressionStepGroupPreSubmitsExemptsReduceOnly(t *testing.T) {
	reg := loadTestRegistry(t)
	spotRealm := mustRealm(t, "paper/BINANCE/spot_ps")
	perpRealm := mustRealm(t, "paper/BINANCE/perp_ps")
	btcSpot := mustInst(t, "BINANCE:spot:BTCUSDT")
	doc := testCarryGroupDoc(spotRealm, perpRealm)
	doc.HedgeGroupID = "ps-reg-01"
	groupDir := filepath.Join(t.TempDir(), "g")
	_ = EnsureRealmDirs(groupDir)
	interner := spec.NewMutableInternerFrom(nil)
	sKey := interner.Intern(btcSpot, "")
	st, _ := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: spotRealm, DefaultSleeveID: "carry", InstrumentRealms: groupInstrumentRealms(doc),
		ReportingCurrency: spec.AssetUSDT, BarInterval: "1h",
		MarginRules: map[spec.VenueID]spec.MarginRule{spec.VenueIDBinance: nil},
	}, &strictJSONStrategy{})
	wal, _ := CreateFramedLog(HedgeGroupWALPath(groupDir), WALHeader{Magic: walMagicGroup, Env: spec.EnvPaper, HedgeGroupID: doc.HedgeGroupID, StrategyID: "s1"})
	wal.SetDefaultCorrelationRealm(spotRealm)
	defer func() { _ = wal.Close() }()

	h := &groupHost{doc: doc, groupDir: groupDir, primary: spotRealm, realms: []spec.Realm{spotRealm, perpRealm}, reg: reg, interner: interner, state: st, wal: wal, nowFn: func() int64 { return 1_770_000_000_000_000 }}
	_ = h.latchRealmHalt(spotRealm, runtime.HaltManual, "test_halt", 1_770_000_000_000_000)

	t1 := int64(1_770_000_000_000_001)
	entryBI := runtime.BoundIntent{
		ClientOrderID: "cid-entry",
		Intent:        runtime.Intent{Realm: spotRealm, SleeveID: "carry", InstrumentID: btcSpot, Action: runtime.IntentSubmit, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFGTC, Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "50000"), ReduceOnly: false},
	}
	exitBI := runtime.BoundIntent{
		ClientOrderID: "cid-exit",
		Intent:        runtime.Intent{Realm: spotRealm, SleeveID: "carry", InstrumentID: btcSpot, Action: runtime.IntentSubmit, Side: spec.SideSell, OrderType: spec.OrderLimit, TIF: spec.TIFIOC, Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "49000"), ReduceOnly: true},
	}
	ts := timeline.Timestamps{SourceEvent: t1, SourceAvailable: t1, LocalReceived: t1}
	makePre := func(bi runtime.BoundIntent) timeline.Fact {
		return timeline.NewControlFact(ts, timeline.FactOrderDispatched, sKey, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
			RealmKey: bi.Intent.Realm.String(), SleeveID: bi.Intent.SleeveID, ClientOrderID: bi.ClientOrderID,
			Side: encodeSideUint8(bi.Intent.Side), OrderType: encodeOrderTypeUint8(bi.Intent.OrderType), TIF: encodeTIFUint8(bi.Intent.TIF),
			ReduceOnly: bi.Intent.ReduceOnly, Qty: bi.Intent.Qty, LimitPrice: bi.Intent.LimitPrice, SubmittedAtUs: t1,
		})
	}
	active, err := h.stepGroupPreSubmits([]groupBatchSubmit{
		{bi: entryBI, key: sKey, pre: makePre(entryBI), epoch: st.HaltEpoch()},
		{bi: exitBI, key: sKey, pre: makePre(exitBI), epoch: st.HaltEpoch()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != 1 || active[0].bi.ClientOrderID != "cid-exit" {
		t.Fatalf("expected only ReduceOnly exit preserved across halt, got %+v", active)
	}
}

func TestPhase2bRegressionSpotLeverageCapAndBootstrapFX(t *testing.T) {
	reg := loadTestRegistry(t)
	spotRealm := mustRealm(t, "paper/BINANCE/spot_lev")
	perpRealm := mustRealm(t, "paper/BINANCE/perp_lev")
	btcSpot := mustInst(t, "BINANCE:spot:BTCUSDT")
	btcPerp := mustInst(t, "BINANCE:perp:BTCUSDT")
	doc := testCarryGroupDoc(spotRealm, perpRealm)
	doc.Legs[0].MaxOrderNotional = MoneyLimit{Asset: spec.AssetUSDT, Amount: mustInt128(t, "25000")}
	nowUs := int64(1_770_000_000_000_000)

	makeFloor := func(id spec.InstrumentID) forward.JudgedCostFloors {
		l, _ := reg.ListingAt(id, "", nowUs)
		var tierSnaps [][]spec.MarginTier
		if len(l.MarginTiers) > 0 {
			tierSnaps = [][]spec.MarginTier{l.MarginTiers}
		}
		return forward.JudgedCostFloors{
			QuoteAsset: l.QuoteAsset, MarginAsset: l.MarginAsset, MarginMode: l.MarginMode,
			SettlementCycle: spec.SettlementT0, ExecutionCalendar: "24x7",
			UnderlyingReferenceCalendar: l.UnderlyingReferenceCalendar, AllowShort: l.AllowShort,
			MakerFeeBps: l.MakerFeeBps, TakerFeeBps: l.TakerFeeBps, SlippageBps: l.SlippageBps,
			MarginTierSnapshots: tierSnaps,
		}
	}
	payload := forward.ReceiptPayloadV2{
		StrategyID: "carry_s1", CanonicalSpecSHA256: forward.SHA256Bytes([]byte("{}")),
		AssetClass: spec.AssetClass("CRYPTO_PERP"), ReportingCurrency: spec.AssetUSDT, BarInterval: "1h",
		Universe: []spec.InstrumentID{btcPerp, btcSpot}, InitialCapitalReporting: "20000",
		InitialCapital: map[spec.Realm]map[spec.AssetID]string{
			spotRealm: {spec.AssetUSDT: "10000"},
			perpRealm: {spec.AssetUSDT: "10000"},
		},
		InstrumentRealms: map[spec.InstrumentID]spec.Realm{btcSpot: spotRealm, btcPerp: perpRealm},
		CostModel: forward.ReceiptCostModel{JudgedCostFloors: map[spec.InstrumentID]forward.JudgedCostFloors{
			btcSpot: makeFloor(btcSpot), btcPerp: makeFloor(btcPerp),
		}},
	}
	req := HedgeGroupReceiptReq{
		Doc: doc, StrategyID: "carry_s1", CanonicalSpec: "{}", AssetClass: spec.AssetClass("CRYPTO_PERP"),
		Registry: reg, FX: NewFXLookup(nil, nowUs), IsFreshRealm: true, NowUs: nowUs,
		MemberInitialCapitals: map[spec.Realm]map[spec.AssetID]fixed.Int128{
			spotRealm: {spec.AssetUSDT: mustInt128(t, "10000")},
			perpRealm: {spec.AssetUSDT: mustInt128(t, "10000")},
		},
	}
	if err := verifyHedgeGroupPayload(req, payload); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected Spot leg 25000 max_order_notional rejected at 1x cap (20000), got %v", err)
	}
	merged := mergeFXSnapshots(nil, map[string]FXReport{"USD/USDT": {Rate: mustInt128(t, "1")}}, nowUs)
	if merged["USD/USDT"].Rate.Cmp(mustInt128(t, "1")) != 0 || merged["USD/USDT"].TsUtcUs != nowUs {
		t.Fatalf("expected bootstrap FX propagated cleanly, got %+v", merged)
	}
}

func TestPhase2bRegressionCoordFSMReconcileAndDissolveUncompactedWAL(t *testing.T) {
	reg := loadTestRegistry(t)
	root := t.TempDir()
	spotRealm := mustRealm(t, "paper/BINANCE/spot_fsm")
	perpRealm := mustRealm(t, "paper/BINANCE/perp_fsm")
	btcSpot := mustInst(t, "BINANCE:spot:BTCUSDT")
	btcPerp := mustInst(t, "BINANCE:perp:BTCUSDT")
	doc := testCarryGroupDoc(spotRealm, perpRealm)
	doc.HedgeGroupID = "fsm-reg-01"
	groupCfgPath := writeHedgeGroupJSON(t, doc)
	groupDir := HedgeGroupDir(root, spec.EnvPaper, doc.HedgeGroupID)
	_ = EnsureRealmDirs(groupDir)

	interner := spec.NewMutableInternerFrom(nil)
	sKey := interner.Intern(btcSpot, "")
	interner.Intern(btcPerp, "")
	spotExec := newMockExecPort(reg, []spec.InstrumentID{btcSpot}, nil)
	perpExec := newMockExecPort(reg, []spec.InstrumentID{btcPerp}, nil)
	st, _ := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: spotRealm, DefaultSleeveID: "carry", InstrumentRealms: groupInstrumentRealms(doc),
		ReportingCurrency: spec.AssetUSDT, BarInterval: "1h",
		MarginRules: map[spec.VenueID]spec.MarginRule{spec.VenueIDBinance: nil},
	}, &strictJSONStrategy{})
	hdr := WALHeader{Magic: walMagicGroup, Env: spec.EnvPaper, HedgeGroupID: doc.HedgeGroupID, StrategyID: "s1"}
	wal, _ := CreateFramedLog(HedgeGroupWALPath(groupDir), hdr)
	wal.SetDefaultCorrelationRealm(spotRealm)
	t0 := int64(1_770_000_000_000_000)

	h := &groupHost{
		cfg: HedgeGroupLiveConfig{Env: spec.EnvPaper, RealmRoot: root, Registry: reg, StrategyID: "s1", StrategyFactory: func() runtime.Strategy { return &strictJSONStrategy{} }},
		doc: doc, groupDir: groupDir, primary: spotRealm, realms: []spec.Realm{perpRealm, spotRealm},
		reg: reg, interner: interner, state: st, wal: wal, header: hdr,
		ports:         map[spec.Realm]VenuePorts{spotRealm: {Exec: spotExec}, perpRealm: {Exec: perpExec}},
		lastReconcile: make(map[spec.Realm]int64), nonces: make(map[spec.VenueID]uint64),
		prevSpotQty: make(map[string]fixed.Int128), pendingLiqU: make(map[string]string),
		coord: CoordinatorSnapshot{HedgeGroupID: doc.HedgeGroupID, State: CoordIdle},
		nowFn: func() int64 { return t0 },
	}
	ensureCoordinatorMaps(&h.coord)
	for _, r := range h.realms {
		f, _ := buildBootstrapLedgerFact(ledger.BootstrapRequest{
			AvailUs: t0, DefaultSleeveID: "carry",
			SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetUSDT: mustInt128(t, "50000")},
			Correlation:     spec.CorrelationEnvelope{Realm: r, SleeveID: "carry"},
		}, t0, "boot:"+r.String())
		_ = h.commitAndStepControlFact(f, WALKindLedgerEvent, spec.StateNone)
	}
	ts := timeline.Timestamps{SourceEvent: t0 + 1, SourceAvailable: t0 + 1, LocalReceived: t0 + 1}
	for _, id := range []spec.InstrumentID{btcSpot, btcPerp} {
		mf := timeline.NewMarkIndexFact(ts, interner.Intern(id, ""), timeline.MarkIndexPayload{Mark: mustInt128(t, "50000"), Index: mustInt128(t, "50000")})
		rec, _ := EncodeFactWALRecord(mf, WALTransition{Kind: WALKindFACT}, interner)
		_, _ = wal.AppendAndSync(rec)
		_, _ = runtime.Step(st, mf)
	}

	_ = h.commitAndStepControlFact(timeline.NewControlFact(ts, timeline.FactOrderDispatched, sKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: spotRealm.String(), SleeveID: "carry", ClientOrderID: "rest-fill-buy",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "1"), LimitPrice: mustInt128(t, "50000"), SubmittedAtUs: t0 + 1,
	}), WALKindPreSubmit, spec.StateDispatching)
	_ = h.commitAndStepControlFact(timeline.NewControlFact(ts, timeline.FactOrderUnknown, sKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, OrderAction: timeline.OrderActionSubmit,
		RealmKey: spotRealm.String(), SleeveID: "carry", ClientOrderID: "rest-fill-buy",
	}), WALKindEvent, spec.StateUnknownSubmit)
	spotExec.orderByCID["rest-fill-buy"] = OrderStatusReport{
		ClientOrderID: "rest-fill-buy", VenueOrderID: "V-RFB", InstrumentID: btcSpot, Side: spec.SideBuy,
		Qty: mustInt128(t, "1"), FilledQty: mustInt128(t, "1"), AvgFillPrice: mustInt128(t, "50000"), State: spec.StateFilled,
		Fills: []FillReport{{VenueFillID: "F-RFB", Qty: mustInt128(t, "1"), Price: mustInt128(t, "50000"), Fee: mustInt128(t, "0.001"), FeeAsset: "BTC", ExecutedAtUs: t0 + 2}},
	}
	if err := h.newStep2CtxForRealm(spotRealm).reconcileUnknownOrders(context.Background()); err != nil {
		t.Fatalf("REST unknown reconcile fill: %v", err)
	}
	if h.coord.KnownBaseFeeDust["BTC"].Cmp(mustInt128(t, "0.001")) != 0 {
		t.Fatalf("expected REST-reconciled fill to record KnownBaseFeeDust=0.001, got %s", h.coord.KnownBaseFeeDust["BTC"])
	}

	h.coord.ImbalancesByUnderlying["ETH"] = UnderlyingImbalanceState{State: CoordGuardedWait, Reason: "temp"}
	h.coord.ConfirmedDeltaByUnderlying["ETH"] = mustInt128(t, "1")
	_ = h.persistCoordIfChanged(t0 + 3)
	delete(h.coord.ImbalancesByUnderlying, "ETH")
	delete(h.coord.ConfirmedDeltaByUnderlying, "ETH")
	_ = h.persistCoordIfChanged(t0 + 4)

	baseSnap, _ := st.Snapshot()
	coordRaw, _ := marshalCoordinatorRaw(h.coord)
	snap := RealmSnapshot{SchemaVersion: snapshotSchemaVersion, StrategyID: "s1", SnapshotWALSeq: wal.LastSeq(), SavedAtUtcUs: t0 + 4, Coordinator: coordRaw}
	applyRuntimeSnapshotToRealm(&snap, baseSnap)
	_ = SaveSnapshotAtomic(RealmSnapshotPath(groupDir), snap)

	unk, err := h.reconcileReduceOnlyResp(context.Background(), roRespArgs{leg: doc.Legs[0], key: sKey, cid: "qerr-unk", nowUs: t0 + 5})
	if !unk || err == nil {
		t.Fatalf("expected unknown+error from reconcileReduceOnlyResp on QueryOrder failure, got unk=%v err=%v", unk, err)
	}
	pKey := interner.Intern(btcPerp, "")
	_ = h.commitAndStepControlFact(timeline.NewControlFact(ts, timeline.FactOrderDispatched, pKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: perpRealm.String(), SleeveID: "carry", ClientOrderID: "p-seed",
		Side: encodeSideUint8(spec.SideSell), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "1"), LimitPrice: mustInt128(t, "50000"), SubmittedAtUs: t0 + 5,
	}), WALKindPreSubmit, spec.StateDispatching)
	_ = h.commitAndStepControlFact(timeline.NewControlFact(ts, timeline.FactOrderAck, pKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: perpRealm.String(), SleeveID: "carry", ClientOrderID: "p-seed", VenueOrderID: "V-PS",
	}), WALKindEvent, spec.StateAcked)
	_ = h.commitAndStepControlFact(timeline.NewControlFact(ts, timeline.FactOrderFill, pKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: perpRealm.String(), SleeveID: "carry", ClientOrderID: "p-seed", VenueOrderID: "V-PS", VenueFillID: "F-PS",
		Qty: mustInt128(t, "1"), Price: mustInt128(t, "50000"), FeeAsset: "USDT", Fee: mustInt128(t, "0"),
	}), WALKindFill, spec.StateFilled)
	spotPartialExec := &partialFillExec{mockExecPort: spotExec, fillQty: mustInt128(t, "0.02")}
	perpPartialExec := &partialFillExec{mockExecPort: perpExec, fillQty: mustInt128(t, "0.05")}
	h.ports[spotRealm] = VenuePorts{Exec: spotPartialExec}
	h.ports[perpRealm] = VenuePorts{Exec: perpPartialExec}
	asym, unkPair, errPair := h.dispatchDeleveragePair(context.Background(), []deleverageLegOrder{
		{leg: doc.Legs[0], side: spec.SideSell, qty: mustInt128(t, "0.1")},
		{leg: doc.Legs[1], side: spec.SideBuy, qty: mustInt128(t, "0.1")},
	}, fixed.MustBps(25), t0+5)
	if errPair != nil || unkPair || !asym {
		t.Fatalf("expected unequal partial fills (0.05 vs 0.02) to flag asym=true: asym=%v unk=%v err=%v", asym, unkPair, errPair)
	}
	h.ports[spotRealm] = VenuePorts{Exec: spotExec}
	h.ports[perpRealm] = VenuePorts{Exec: perpExec}
	if err := h.commitAndStepControlFact(timeline.NewControlFact(ts, timeline.FactOrderDispatched, sKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: spotRealm.String(), SleeveID: "carry", ClientOrderID: "same-side-sell",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "50000"), SubmittedAtUs: t0 + 6,
	}), WALKindPreSubmit, spec.StateDispatching); err != nil {
		t.Fatal(err)
	}
	mBTC := h.computeUnderlyingMetrics("BTC", doc.Legs, t0+6)
	if h.hasActiveCompensatingOrder(mBTC) {
		t.Fatalf("buy order when NetDelta>0 must NOT be treated as compensating")
	}
	if ok, err := h.preCancelBarrier(context.Background(), doc.Legs, t0+7); err != nil || ok || h.coord.State != CoordEscalated {
		t.Fatalf("expected preCancelBarrier on StateDispatching to escalate cleanly without poisoning WAL: ok=%v state=%s err=%v", ok, h.coord.State, err)
	}

	_ = wal.Close()
	rep, err := ReplayMultiRealmForensic(groupDir, MultiRealmReplayConfig{Registry: reg, HedgeGroupPath: groupCfgPath, StrategyFactory: func() runtime.Strategy { return &strictJSONStrategy{} }})
	if err != nil {
		t.Fatalf("ReplayMultiRealmForensic: %v", err)
	}
	if _, has := rep.CoordinatorState.ImbalancesByUnderlying["ETH"]; has {
		t.Fatalf("stale ImbalancesByUnderlying ETH survived WALKindCoord unmarshal")
	}
	if _, has := rep.CoordinatorState.ConfirmedDeltaByUnderlying["ETH"]; has {
		t.Fatalf("stale ConfirmedDeltaByUnderlying ETH survived WALKindCoord unmarshal")
	}

	wal2, recs2, err := loadOrInitGroupWAL(groupDir, spotRealm, snap, hdr)
	if err != nil {
		t.Fatal(err)
	}
	h2 := &groupHost{
		cfg:           HedgeGroupLiveConfig{StrategyFactory: func() runtime.Strategy { return &strictJSONStrategy{} }},
		doc:           doc,
		groupDir:      groupDir,
		primary:       spotRealm,
		realms:        []spec.Realm{perpRealm, spotRealm},
		reg:           reg,
		interner:      interner,
		wal:           wal2,
		header:        hdr,
		ports:         map[spec.Realm]VenuePorts{spotRealm: {Exec: spotExec}, perpRealm: {Exec: perpExec}},
		watchdogs:     make(map[spec.Realm]*Watchdog),
		metaCaches:    make(map[spec.Realm]*SessionMetaCache),
		lastReconcile: make(map[spec.Realm]int64),
		nonces:        make(map[spec.VenueID]uint64),
		prevSpotQty:   make(map[string]fixed.Int128),
		pendingLiqU:   make(map[string]string),
		nowFn:         func() int64 { return t0 + 10 },
	}
	if err := h2.buildGroupRuntimeAndWatchdogs(groupStep1Args{snap: snap, recs: recs2, nowUs: t0 + 10}); err != nil {
		t.Fatal(err)
	}
	if h2.prevSpotQty["BTC"].Cmp(mustInt128(t, "0.979")) != 0 {
		t.Fatalf("expected restored prevSpotQty[BTC]=0.979, got %s", h2.prevSpotQty["BTC"])
	}
	preRestartDust := h2.coord.KnownBaseFeeDust["BTC"]
	_ = h2.commitAndStepControlFact(timeline.NewControlFact(ts, timeline.FactOrderDispatched, sKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: spotRealm.String(), SleeveID: "carry", ClientOrderID: "post-restart-sell",
		Side: encodeSideUint8(spec.SideSell), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.6"), LimitPrice: mustInt128(t, "50000"), SubmittedAtUs: t0 + 11,
	}), WALKindPreSubmit, spec.StateDispatching)
	_ = h2.commitAndStepControlFact(timeline.NewControlFact(ts, timeline.FactOrderFill, sKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: spotRealm.String(), SleeveID: "carry",
		ClientOrderID: "post-restart-sell", VenueOrderID: "V-PRS", VenueFillID: "F-PRS",
		Qty: mustInt128(t, "0.6"), Price: mustInt128(t, "50000"), FeeAsset: "USDT", Fee: mustInt128(t, "0"),
	}), WALKindFill, spec.StateFilled)
	wantScaledDust, _ := preRestartDust.MulDivFloor(mustInt128(t, "0.379"), mustInt128(t, "0.979"))
	if h2.coord.KnownBaseFeeDust["BTC"].Cmp(wantScaledDust) != 0 || wantScaledDust.Sign() <= 0 {
		t.Fatalf("expected post-restart proportional dust %s, got %s", wantScaledDust, h2.coord.KnownBaseFeeDust["BTC"])
	}
	_ = wal2.Close()

	dissDir := HedgeGroupDir(root, spec.EnvPaper, "diss-wal-01")
	_ = EnsureRealmDirs(dissDir)
	dissDoc := testCarryGroupDoc(spotRealm, perpRealm)
	dissDoc.HedgeGroupID = "diss-wal-01"
	dissCfg := writeHedgeGroupJSON(t, dissDoc)
	_ = SaveSnapshotAtomic(RealmSnapshotPath(dissDir), RealmSnapshot{SchemaVersion: snapshotSchemaVersion, StrategyID: "s1", SavedAtUtcUs: t0})
	dissHdr := WALHeader{Magic: walMagicGroup, Env: spec.EnvPaper, HedgeGroupID: dissDoc.HedgeGroupID, StrategyID: "s1"}
	dWAL, _ := CreateFramedLog(HedgeGroupWALPath(dissDir), dissHdr)
	dWAL.SetDefaultCorrelationRealm(spotRealm)
	bf, _ := buildBootstrapLedgerFact(ledger.BootstrapRequest{
		AvailUs: t0, DefaultSleeveID: "carry",
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetUSDT: mustInt128(t, "10000")},
		Correlation:     spec.CorrelationEnvelope{Realm: spotRealm, SleeveID: "carry"},
	}, t0, "boot:diss")
	bRec, _ := EncodeFactWALRecord(bf, WALTransition{Kind: WALKindLedgerEvent}, interner)
	_, _ = dWAL.AppendAndSync(bRec)
	uPre := timeline.NewControlFact(ts, timeline.FactOrderDispatched, sKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: spotRealm.String(), SleeveID: "carry", ClientOrderID: "diss-unk",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "50000"), SubmittedAtUs: t0 + 12,
	})
	uRec1, _ := EncodeFactWALRecord(uPre, WALTransition{Kind: WALKindPreSubmit, After: spec.StateDispatching}, interner)
	_, _ = dWAL.AppendAndSync(uRec1)
	uUnk := timeline.NewControlFact(ts, timeline.FactOrderUnknown, sKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, OrderAction: timeline.OrderActionSubmit,
		RealmKey: spotRealm.String(), SleeveID: "carry", ClientOrderID: "diss-unk",
	})
	uRec2, _ := EncodeFactWALRecord(uUnk, WALTransition{Kind: WALKindEvent, After: spec.StateUnknownSubmit}, interner)
	_, _ = dWAL.AppendAndSync(uRec2)
	_ = dWAL.Close()
	_ = bindMemberRefsForGroup(memberBindArgs{realmRoot: root, groupDir: dissDir, groupID: dissDoc.HedgeGroupID, realms: []spec.Realm{perpRealm, spotRealm}, nowUs: t0 + 12})
	spotExec.positions = nil
	perpExec.positions = nil
	if err := DissolveHedgeGroup(context.Background(), DissolveConfig{
		Env: spec.EnvPaper, RealmRoot: root, Registry: reg, HedgeGroupPath: dissCfg,
		PortFactory: func(r spec.Realm, mt spec.MarketType) (VenuePorts, error) {
			if r == spotRealm {
				return VenuePorts{Exec: spotExec}, nil
			}
			return VenuePorts{Exec: perpExec}, nil
		},
	}); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected DissolveHedgeGroup to reject uncompacted WAL working order, got %v", err)
	}
}

type partialFillExec struct {
	*mockExecPort
	fillQty fixed.Int128
}

func (p *partialFillExec) SubmitOrder(ctx context.Context, req SubmitOrderReq) (SubmitOrderResp, error) {
	resp, err := p.mockExecPort.SubmitOrder(ctx, req)
	if err != nil {
		return resp, err
	}
	p.mu.Lock()
	p.orderByCID[req.ClientOrderID] = OrderStatusReport{
		ClientOrderID: req.ClientOrderID, VenueOrderID: resp.VenueOrderID, InstrumentID: req.InstrumentID,
		Side: req.Side, Qty: req.Qty, FilledQty: p.fillQty, AvgFillPrice: req.MarkPrice, State: spec.StateCanceled,
		Fills: []FillReport{{VenueFillID: "PF-" + req.ClientOrderID, Qty: p.fillQty, Price: req.MarkPrice, FeeAsset: "USDT", ExecutedAtUs: 1_770_000_000_000_005}},
	}
	p.mu.Unlock()
	return resp, nil
}
