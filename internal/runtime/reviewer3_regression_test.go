package runtime

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestReviewer3RiskControlHaltTransitions(t *testing.T) {
	reg, interner := loadTestRegistry(t)
	btKRX := mustRealm("backtest/KRX/main")
	st, err := NewRuntimeState(RunConfig{
		Mode: RunModeForensicReplay, Registry: reg, Interner: interner, DefaultRealm: btKRX, DefaultSleeveID: "alpha",
	}, &scriptStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Step(st, timeline.NewControlFact(mustTs(100), timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ReasonCode: "halt_triggered", RealmKey: btKRX.String(),
	})); err != nil {
		t.Fatal(err)
	}
	if !st.IsHalted(btKRX) || st.HaltReasons(btKRX) != HaltManual {
		t.Fatalf("expected halt_triggered mask=0 -> HaltManual, got halted=%v mask=%d", st.IsHalted(btKRX), st.HaltReasons(btKRX))
	}
	if _, err := Step(st, timeline.NewControlFact(mustTs(101), timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ReasonCode: "halt_cleared", RealmKey: btKRX.String(), ControlSource: timeline.ControlSourceOperator,
	})); err != nil {
		t.Fatal(err)
	}
	if _, err := Step(st, timeline.NewControlFact(mustTs(102), timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ReasonCode: "venue_protocol_anomaly", RealmKey: btKRX.String(), HaltReasonMask: uint16(HaltDailyLoss),
	})); err != nil {
		t.Fatal(err)
	}
	if st.HaltReasons(btKRX) != HaltManual {
		t.Fatalf("expected venue_protocol_anomaly to force HaltManual, got %d", st.HaltReasons(btKRX))
	}
	_, _ = Step(st, timeline.NewControlFact(mustTs(103), timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ReasonCode: "daily_loss_breached", RealmKey: btKRX.String(),
	}))
	_, _ = Step(st, timeline.NewControlFact(mustTs(104), timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ReasonCode: "halt_triggered", RealmKey: btKRX.String(), HaltReasonMask: uint16(HaltReconcileUnknown | HaltLiquidation),
	}))
	_, _ = Step(st, timeline.NewControlFact(mustTs(105), timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ReasonCode: "halt_cleared", RealmKey: btKRX.String(), ControlSource: timeline.ControlSourceReconcile,
	}))
	if want := HaltManual | HaltDailyLoss | HaltLiquidation; st.HaltReasons(btKRX) != want {
		t.Fatalf("reconcile halt_cleared must clear only HaltReconcileUnknown; want=%d got=%d", want, st.HaltReasons(btKRX))
	}
	roll, _ := json.Marshal(DailyRolloverPayload{RolloverDate: "2026-07-02", RolloverTsUtcUs: 200, EquityRollover: mustI(1_000_000)})
	_, _ = Step(st, timeline.NewControlFact(mustTs(200), timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ReasonCode: "daily_rollover", RealmKey: btKRX.String(), RawJSON: roll,
	}))
	if st.HaltReasons(btKRX)&HaltDailyLoss != 0 || st.DailyPnLBaseline(btKRX).DailyLossBreached || !st.IsHalted(btKRX) {
		t.Fatalf("daily_rollover must clear HaltDailyLoss and keep HaltLiquidation, got mask=%d breached=%v halted=%v", st.HaltReasons(btKRX), st.DailyPnLBaseline(btKRX).DailyLossBreached, st.IsHalted(btKRX))
	}
	_, _ = Step(st, timeline.NewControlFact(mustTs(201), timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ReasonCode: "daily_loss_breached", RealmKey: btKRX.String(),
	}))
	_, _ = Step(st, timeline.NewControlFact(mustTs(202), timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ReasonCode: "halt_cleared", RealmKey: btKRX.String(), ControlSource: timeline.ControlSourceOperator,
	}))
	if st.IsHalted(btKRX) || st.HaltReasons(btKRX) != 0 || st.DailyPnLBaseline(btKRX).DailyLossBreached {
		t.Fatalf("operator halt_cleared must reset halts and DailyLossBreached, got halted=%v mask=%d breached=%v", st.IsHalted(btKRX), st.HaltReasons(btKRX), st.DailyPnLBaseline(btKRX).DailyLossBreached)
	}
}

func TestReviewer3IntentValidationTIFDuplicateAndBatchReserves(t *testing.T) {
	reg, interner := loadTestRegistry(t)
	krx1 := mustID("KRX:equity:005930")
	krx2 := mustID("KRX:equity:005931")
	k1 := interner.Intern(krx1, spec.BoardKOSPI)
	k2 := interner.Intern(krx2, spec.BoardKOSPI)
	btKRX := mustRealm("backtest/KRX/main")
	cal, _ := spec.CalendarByName("KRX")
	d1 := cal.SessionOpenMicros(timeline.MakeDate(2026, 7, 1))
	d2 := cal.SessionOpenMicros(timeline.MakeDate(2026, 7, 2))
	d3 := cal.SessionOpenMicros(timeline.MakeDate(2026, 7, 6))
	d4 := cal.SessionOpenMicros(timeline.MakeDate(2026, 7, 7))

	step := 0
	var firstCID string
	strat := &scriptStrategy{
		onDecision: func(_ int64, _ PortfolioView) ([]Intent, error) {
			step++
			switch step {
			case 1:
				firstCID = DeriveIntentClientOrderID(btKRX, "alpha", 1, 1)
				return []Intent{
					{IntentID: "bad-tif", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx1, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFGTC, Qty: mustI(1), LimitPrice: mustI(10000)},
					{IntentID: "ok-buy1", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx1, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFDay, Qty: mustI(6), LimitPrice: mustI(10000)},
					{IntentID: "dup-in-batch", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx1, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFDay, Qty: mustI(1), LimitPrice: mustI(10000)},
					{IntentID: "over-batch-cash", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx2, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFDay, Qty: mustI(6), LimitPrice: mustI(10000)},
				}, nil
			case 2:
				return []Intent{
					{IntentID: "dup-working", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx1, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFDay, Qty: mustI(1), LimitPrice: mustI(10000)},
				}, nil
			case 3:
				return []Intent{
					{IntentID: "cancel-old", Action: IntentCancel, TargetClientOrderID: firstCID, Realm: btKRX},
					{IntentID: "replace-same-side", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx1, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFDay, Qty: mustI(1), LimitPrice: mustI(10000)},
				}, nil
			}
			return nil, nil
		},
	}
	res, err := Run(context.Background(), RunConfig{
		Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btKRX, DefaultSleeveID: "alpha",
		InitialCapital: map[spec.Realm]map[spec.AssetID]fixed.Int128{btKRX: {spec.AssetKRW: mustI(100_000)}},
		FillDelayBars:  1,
	}, &sliceSource{facts: []timeline.Fact{
		barFact(d1, k1, 10000, 10100, 9900, 10000, 100, timeline.FactFlagBarVerifiedRaw),
		barFact(d1, k2, 10000, 10100, 9900, 10000, 100, timeline.FactFlagBarVerifiedRaw),
		barFact(d2, k1, 10500, 10600, 10400, 10500, 100, timeline.FactFlagBarVerifiedRaw),
		barFact(d3, k1, 10500, 10600, 10400, 10500, 100, timeline.FactFlagBarVerifiedRaw),
		barFact(d4, k1, 10000, 10100, 9900, 10000, 100, timeline.FactFlagBarVerifiedRaw),
	}}, strat)
	if err != nil {
		t.Fatal(err)
	}
	if res.RejectReasonCounts["unsupported_tif"] != 1 || res.RejectReasonCounts["duplicate_order_same_side"] != 2 || res.RejectReasonCounts["insufficient_cash"] != 1 {
		t.Fatalf("unexpected reject breakdown: %+v", res.RejectReasonCounts)
	}
	if res.FillCount != 1 || len(res.TerminalOpenPositions) != 1 || res.TerminalOpenPositions[0].Qty.Cmp(mustI(1)) != 0 {
		t.Fatalf("expected cancel+replace to execute 1 share cleanly, got fills=%d pos=%+v", res.FillCount, res.TerminalOpenPositions)
	}
}

func TestReviewer3BookMatcherQuantizeTakerMakerAndL2Skip(t *testing.T) {
	q := quantizeBookQty(mustI(15), mustI(10), false)
	if q.Cmp(mustI(10)) != 0 {
		t.Fatalf("expected LotStep floor 10 when !fractional, got %s", q)
	}
	bm := NewBookMatcher()
	bm.OnFact(timeline.NewBookL2SnapshotFact(mustTs(1), 7, 1, timeline.BookL2Payload{
		Asks: []timeline.BookLevel{
			{Price: mustI(100), Qty: mustI(5)},
			{Price: mustI(101), Qty: mustI(20)},
		},
	}))
	fills, reason := bm.Match(BookMatchReq{
		Key: 7, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFDay,
		RemQty: mustI(10), LimitPrice: mustI(105), LotStep: mustI(10), IsResting: false,
	})
	if reason != "" || len(fills) != 1 || fills[0].Qty.Cmp(mustI(10)) != 0 || fills[0].Price.Cmp(mustI(101)) != 0 || fills[0].IsMaker {
		t.Fatalf("expected 10 @ 101 taker fill skipping sub-lot level, got %+v reason=%q", fills, reason)
	}
	if len(bm.books[7].asks) != 2 || bm.books[7].asks[0].Qty.Cmp(mustI(5)) != 0 || bm.books[7].asks[1].Qty.Cmp(mustI(10)) != 0 {
		t.Fatalf("skipped sub-lot L2 level must stay intact while level 2 drains 20->10, got %+v", bm.books[7].asks)
	}

	reg, interner := loadTestRegistry(t)
	btc := mustID("BINANCE:spot:BTCUSDT")
	btcKey := interner.Intern(btc, spec.BoardSPOT)
	btBin := mustRealm("backtest/BINANCE/main")
	vm := NewVenueMechanics()
	st, err := NewRuntimeState(RunConfig{
		Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btBin, DefaultSleeveID: "alpha",
		InitialCapital: map[spec.Realm]map[spec.AssetID]fixed.Int128{btBin: {spec.AssetUSDT: mustI(100_000)}},
		FillDelayBars:  0,
	}, &scriptStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	t0 := timeline.MakeDate(2026, 5, 1).TimeUTC().UnixMicro()
	var outs []StepOutput
	biCross := BoundIntent{ClientOrderID: "cross-lim", Intent: Intent{
		Action: IntentSubmit, Realm: btBin, SleeveID: "alpha", InstrumentID: btc, Side: spec.SideBuy,
		OrderType: spec.OrderLimit, TIF: spec.TIFGTC, Qty: mustI(1), LimitPrice: mustI(105),
	}}
	biRest := BoundIntent{ClientOrderID: "rest-lim", Intent: Intent{
		Action: IntentSubmit, Realm: btBin, SleeveID: "alpha", InstrumentID: btc, Side: spec.SideBuy,
		OrderType: spec.OrderLimit, TIF: spec.TIFGTC, Qty: mustI(1), LimitPrice: mustI(95),
	}}
	if _, err := vm.AcceptIntents(st, t0, []BoundIntent{biCross, biRest}); err != nil {
		t.Fatal(err)
	}
	stepOuts, err := vm.Step2aMatch(st, t0+1, []timeline.Fact{
		timeline.NewQuoteL1Fact(mustTs(t0+1), btcKey, timeline.QuoteL1Payload{BidPrice: mustI(99), BidQty: mustI(5), AskPrice: mustI(100), AskQty: mustI(5)}),
	})
	if err != nil {
		t.Fatal(err)
	}
	outs = append(outs, stepOuts...)
	if len(outs) != 1 || len(outs[0].Journal) == 0 {
		t.Fatalf("expected immediate crossing limit fill on bar 11, got %+v", outs)
	}
	listing, _ := st.listingAt(btc, t0+1)
	takerFee, _ := mustI(100).FeeCeil(listing.TakerFeeBps)
	wantAfterTake := subAll(mustI(100_000), mustI(100), takerFee)
	if st.View().Cash(btBin, spec.AssetUSDT).Cmp(wantAfterTake) != 0 {
		t.Fatalf("crossing limit must execute at book ask 100 with TakerFeeBps (%s), cash=%s", takerFee, st.View().Cash(btBin, spec.AssetUSDT))
	}
	step2Outs, err := vm.Step2aMatch(st, t0+2, []timeline.Fact{
		timeline.NewQuoteL1Fact(mustTs(t0+2), btcKey, timeline.QuoteL1Payload{BidPrice: mustI(94), BidQty: mustI(5), AskPrice: mustI(94), AskQty: mustI(5)}),
	})
	if err != nil || len(step2Outs) == 0 {
		t.Fatalf("expected resting limit fill at 12, got err=%v outs=%+v", err, step2Outs)
	}
	makerFee, _ := mustI(95).FeeCeil(listing.MakerFeeBps)
	wantCash := subAll(mustI(100_000), mustI(100), takerFee, mustI(95), makerFee)
	if st.View().Cash(btBin, spec.AssetUSDT).Cmp(wantCash) != 0 {
		t.Fatalf("resting limit must execute at LimitPrice 95 with MakerFeeBps; want cash=%s got=%s", wantCash, st.View().Cash(btBin, spec.AssetUSDT))
	}
}

func subAll(base fixed.Int128, terms ...fixed.Int128) fixed.Int128 {
	out := base
	for _, x := range terms {
		out, _ = out.Sub(x)
	}
	return out
}

type caObserverStrategy struct {
	scriptStrategy
	onCA func(view PortfolioView)
}

func (s *caObserverStrategy) OnFact(ev timeline.Causal[timeline.Fact], view PortfolioView) error {
	if ev.Value().Kind == timeline.FactCorpAction && s.onCA != nil {
		s.onCA(view)
	}
	return s.scriptStrategy.OnFact(ev, view)
}

func TestReviewer3Step1CAOrderAndPreservedMarkTimestamp(t *testing.T) {
	reg, interner := loadTestRegistry(t)
	krx := mustID("KRX:equity:005930")
	child := mustID("KRX:equity:005931")
	kKey := interner.Intern(krx, spec.BoardKOSPI)
	interner.Intern(child, spec.BoardKOSPI)
	btKRX := mustRealm("backtest/KRX/main")
	cal, _ := spec.CalendarByName("KRX")
	d1 := cal.SessionOpenMicros(timeline.MakeDate(2026, 7, 1))
	d2 := cal.SessionOpenMicros(timeline.MakeDate(2026, 7, 2))
	d3 := cal.SessionOpenMicros(timeline.MakeDate(2026, 7, 3))

	var ordersAtCA, markTsAtCA int64
	step := 0
	strat := &caObserverStrategy{
		scriptStrategy: scriptStrategy{
			onDecision: func(_ int64, _ PortfolioView) ([]Intent, error) {
				step++
				if step == 1 {
					return []Intent{{IntentID: "rest", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFDay, Qty: mustI(1), LimitPrice: mustI(50000)}}, nil
				}
				return nil, nil
			},
		},
		onCA: func(view PortfolioView) {
			ordersAtCA = int64(len(view.WorkingOrders(btKRX, krx)))
			_, markTsAtCA, _ = view.MarkPrice(krx)
		},
	}
	res, err := Run(context.Background(), RunConfig{
		Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btKRX, DefaultSleeveID: "alpha",
		InitialCapital: map[spec.Realm]map[spec.AssetID]fixed.Int128{btKRX: {spec.AssetKRW: mustI(1_000_000)}},
		FillDelayBars:  0,
	}, &sliceSource{facts: []timeline.Fact{
		barFact(d1, kKey, 70000, 70000, 60000, 70000, 1000, timeline.FactFlagBarVerifiedRaw),
		timeline.NewCorpActionFact(mustTs(d2), kKey, timeline.CorpActionPayload{Kind: timeline.CorpActionSplit, Num: 2, Den: 1}),
		barFact(d3, kKey, 35000, 35000, 35000, 35000, 1000, timeline.FactFlagBarVerifiedRaw),
	}}, strat)
	if err != nil {
		t.Fatal(err)
	}
	if ordersAtCA != 0 || markTsAtCA != d1 || res.FillCount != 0 {
		t.Fatalf("expected HandleCorpActionLocksAndMarks before OnFact (orders=%d markTs=%d want=%d fills=%d)", ordersAtCA, markTsAtCA, d1, res.FillCount)
	}
	st, _ := NewRuntimeState(RunConfig{
		Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btKRX, DefaultSleeveID: "alpha",
	}, &scriptStrategy{})
	st.setMark(krx, kKey, MarkSnapshot{Price: mustI(10000), TsUtcUs: d1, BidPrice: mustI(9900), BidTsUtcUs: d1, HasBid: true})
	rescaleCAMarks(st, krx, timeline.CorpActionPayload{Kind: timeline.CorpActionSpinoff, Num: 1, Den: 5, EntitlementInstrumentID: child.String()})
	if got := st.lastMarks[child]; got.TsUtcUs != d1 || got.Price.Cmp(mustI(2000)) != 0 {
		t.Fatalf("spinoff child mark must inherit original TsUtcUs=%d and 2000 price, got %+v", d1, got)
	}
}

func TestReviewer3EpisodesRFInterestAndFXAttribution(t *testing.T) {
	reg, interner := loadTestRegistry(t)
	krx := mustID("KRX:equity:005930")
	kKey := interner.Intern(krx, spec.BoardKOSPI)
	btKRX := mustRealm("backtest/KRX/main")
	cal, _ := spec.CalendarByName("KRX")
	d1 := cal.SessionOpenMicros(timeline.MakeDate(2026, 7, 1))
	d2 := cal.SessionOpenMicros(timeline.MakeDate(2026, 7, 2))
	d3 := cal.SessionOpenMicros(timeline.MakeDate(2026, 7, 6))
	d4 := cal.SessionOpenMicros(timeline.MakeDate(2026, 7, 7))
	d5 := cal.SessionOpenMicros(timeline.MakeDate(2026, 7, 8))
	d6 := cal.SessionOpenMicros(timeline.MakeDate(2026, 7, 20))

	step := 0
	strat := &scriptStrategy{
		onDecision: func(_ int64, _ PortfolioView) ([]Intent, error) {
			step++
			switch step {
			case 1:
				return []Intent{{IntentID: "ep1-buy", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(10)}}, nil
			case 2:
				return []Intent{{IntentID: "ep1-sell", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx, Side: spec.SideSell, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(10)}}, nil
			case 3:
				return []Intent{{IntentID: "ep2-buy", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(10)}}, nil
			case 4:
				return []Intent{{IntentID: "ep2-sell", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx, Side: spec.SideSell, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(10)}}, nil
			}
			return nil, nil
		},
	}
	res, err := Run(context.Background(), RunConfig{
		Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btKRX, DefaultSleeveID: "alpha",
		InitialCapital: map[spec.Realm]map[spec.AssetID]fixed.Int128{btKRX: {spec.AssetKRW: mustI(2_000_000)}},
		FillDelayBars:  0,
	}, &sliceSource{facts: []timeline.Fact{
		barFact(d1, kKey, 10000, 10100, 9900, 10000, 1000, timeline.FactFlagBarVerifiedRaw),
		barFact(d2, kKey, 10000, 10100, 9900, 10000, 1000, timeline.FactFlagBarVerifiedRaw),
		barFact(d3, kKey, 15000, 15100, 14900, 15000, 1000, timeline.FactFlagBarVerifiedRaw),
		barFact(d4, kKey, 15000, 15100, 14900, 15000, 1000, timeline.FactFlagBarVerifiedRaw),
		barFact(d5, kKey, 13000, 13100, 12900, 13000, 1000, timeline.FactFlagBarVerifiedRaw),
		barFact(d6, kKey, 13000, 13100, 12900, 13000, 1000, timeline.FactFlagBarVerifiedRaw),
	}}, strat)
	if err != nil {
		t.Fatal(err)
	}
	up := res.UnderlyingPnL["005930"]
	if up.MaxEpisodePnL.Cmp(up.RealizedNetPnL) <= 0 || up.NetCashFlowRFInt.Sign() == 0 {
		t.Fatalf("expected Ep1 MaxEpisodePnL > net RealizedNetPnL and non-zero NetCashFlowRFInt, got fills=%d rejects=%v up=%+v all=%+v", res.FillCount, res.RejectReasonCounts, up, res.UnderlyingPnL)
	}

	st, _ := NewRuntimeState(RunConfig{
		Mode: RunModeForensicReplay, Registry: reg, Interner: interner, DefaultRealm: btKRX, DefaultSleeveID: "alpha",
		ReportingCurrency: spec.AssetKRW,
	}, &scriptStrategy{})
	st.lastFX["USD/KRW"] = FXSnapshot{Rate: mustI(1400), TsUtcUs: d5}
	je := ledger.JournalEntry{
		AvailUs: d1,
		Kind:    "fx",
		Lines: []ledger.PostingLine{
			{Key: ledger.CoAKey{Realm: btKRX, SleeveID: "alpha", AssetID: spec.AssetKRW, Bucket: ledger.BucketFXTranslation}, Debit: mustI(1300)},
			{Key: ledger.CoAKey{Realm: btKRX, SleeveID: "alpha", AssetID: spec.AssetKRW, Bucket: ledger.BucketSettledCash}, Credit: mustI(1300)},
			{Key: ledger.CoAKey{Realm: btKRX, SleeveID: "alpha", AssetID: spec.AssetUSD, Bucket: ledger.BucketSettledCash}, Debit: mustI(1)},
			{Key: ledger.CoAKey{Realm: btKRX, SleeveID: "alpha", AssetID: spec.AssetUSD, Bucket: ledger.BucketFXTranslation}, Credit: mustI(1)},
		},
	}
	ep := newEpisodeTracker(st)
	ep.recordJournal(je)
	acc := &runAcc{st: st, res: RunResult{UnderlyingPnL: make(map[string]UnderlyingPnL), RunEndAvailUs: d5}, ep: ep}
	ep.finalize(acc)
	fxU, ok := acc.res.UnderlyingPnL["FX:KRW/USD"]
	if !ok || fxU.RealizedNetPnL.Cmp(mustI(100)) != 0 || fxU.MaxEpisodePnL.Cmp(mustI(100)) != 0 {
		t.Fatalf("expected FX:KRW/USD RealizedNetPnL=+100 KRW, got ok=%v %+v", ok, fxU)
	}
}
