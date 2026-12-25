package runtime

import (
	"context"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestSimulatedKRXAndCorpActionAndBookMatcher(t *testing.T) {
	reg, interner := loadTestRegistry(t)
	krx := mustID("KRX:equity:005930")
	krxKey := interner.Intern(krx, spec.BoardKOSPI)
	spinoffChild := mustID("KRX:equity:005931")
	interner.Intern(spinoffChild, spec.BoardKOSPI)
	btKRX := mustRealm("backtest/KRX/main")
	cal, _ := spec.CalendarByName("KRX")
	d1 := timeline.MakeDate(2026, 3, 3)
	d2 := timeline.MakeDate(2026, 3, 4)
	d5 := timeline.MakeDate(2026, 3, 9)
	d6 := timeline.MakeDate(2026, 3, 10)
	t1Open := cal.SessionOpenMicros(d1)
	t1Close := cal.SessionCloseMicros(d1)
	t2Open := cal.SessionOpenMicros(d2)
	t5Close := cal.SessionCloseMicros(d5)
	t6Close := cal.SessionCloseMicros(d6)

	step := 0
	var placedID string
	strat := &scriptStrategy{
		onDecision: func(availUs int64, view PortfolioView) ([]Intent, error) {
			step++
			switch step {
			case 1:
				placedID = DeriveIntentClientOrderID(btKRX, "alpha", 1, 0)
				return []Intent{
					{IntentID: "buy-1", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFDay, Qty: mustI(10), LimitPrice: mustI(70000)},
					{IntentID: "too-big", Action: IntentSubmit, Realm: btKRX, InstrumentID: spinoffChild, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(500)},
					{IntentID: "bad-cancel", Action: IntentCancel, TargetClientOrderID: "missing", Realm: btKRX},
				}, nil
			case 2:
				return []Intent{
					{IntentID: "cancel-1", Action: IntentCancel, TargetClientOrderID: placedID, Realm: btKRX},
					{IntentID: "sell-unlocated", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx, Side: spec.SideSell, OrderType: spec.OrderMarket, TIF: spec.TIFMOC, Qty: mustI(20)},
				}, nil
			case 3:
				return []Intent{
					{IntentID: "sell-too-much", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx, Side: spec.SideSell, OrderType: spec.OrderMarket, TIF: spec.TIFMOC, Qty: mustI(50)},
				}, nil
			case 4:
				pos := view.Position(btKRX, krx)
				if pos.NetQty.Sign() > 0 {
					return []Intent{{IntentID: "sell-1", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx, Side: spec.SideSell, OrderType: spec.OrderMarket, TIF: spec.TIFMOC, Qty: mustI(4)}}, nil
				}
			}
			return nil, nil
		},
	}

	facts := []timeline.Fact{
		barFact(t1Open, krxKey, 70000, 71000, 69000, 70000, 100000, timeline.FactFlagBarVerifiedRaw),
		timeline.NewQuoteL1Fact(mustTs(t1Open), krxKey, timeline.QuoteL1Payload{BidPrice: mustI(69900), BidQty: mustI(10), AskPrice: mustI(70000), AskQty: mustI(20)}),
		timeline.NewBookL2SnapshotFact(mustTs(t1Close), krxKey, 1, timeline.BookL2Payload{
			Bids: []timeline.BookLevel{{Price: mustI(69900), Qty: mustI(10)}},
			Asks: []timeline.BookLevel{{Price: mustI(70000), Qty: mustI(10)}},
		}),
		barFact(t1Close, krxKey, 70000, 70500, 69500, 70200, 50000, timeline.FactFlagBarVerifiedRaw),
		timeline.NewCorpActionFact(mustTs(t2Open), krxKey, timeline.CorpActionPayload{Kind: timeline.CorpActionSplit, Num: 2, Den: 1}),
		barFact(t2Open, krxKey, 35000, 36000, 34900, 35500, 100000, timeline.FactFlagBarVerifiedRaw),
		timeline.NewCorpActionFact(mustTs(t5Close), krxKey, timeline.CorpActionPayload{Kind: timeline.CorpActionSpinoff, Num: 1, Den: 5, EntitlementInstrumentID: spinoffChild.String()}),
		barFact(t5Close, krxKey, 35500, 36000, 35000, 36000, 100000, timeline.FactFlagBarVerifiedRaw),
		barFact(t6Close, krxKey, 36000, 36500, 35500, 36200, 100000, timeline.FactFlagBarVerifiedRaw),
	}
	cfg := RunConfig{
		Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btKRX, DefaultSleeveID: "alpha",
		InitialCapital:       map[spec.Realm]map[spec.AssetID]fixed.Int128{btKRX: {spec.AssetKRW: mustI(10_000_000)}},
		FillDelayBars:        0,
		CostStressMultiplier: 1,
		LiquidityPolicy:      spec.LiquidityAuto,
		MaxParticipationBps:  fixed.MustBps(1000),
		AssetSpecProvider:    testAssetProvider{preRules: []spec.PreTradeRiskRule{maxQtyPreTradeRule{limit: mustI(100)}}, posRules: []spec.PositionRiskRule{maxPosRule{limit: mustI(200)}}},
		PrefixHashCutoffUs:   t2Open,
	}
	res, err := Run(context.Background(), cfg, &sliceSource{facts: facts}, strat)
	if err != nil {
		t.Fatalf("Run KRX: %v", err)
	}
	if !res.ConservationOK || res.FillCount == 0 || res.TradeCount == 0 || len(res.EquityCurve) < 2 || len(res.UnderlyingPnL) == 0 {
		t.Fatalf("unexpected KRX RunResult: %+v", res)
	}
	if res.RejectReasonCounts["pre_trade_risk_reject"] == 0 || res.RejectReasonCounts["unknown_cancel_target"] == 0 {
		t.Fatalf("expected reject counts, got %+v", res.RejectReasonCounts)
	}
	cfgCut := cfg
	cfgCut.StopAfterExtraTimestamps = 1
	resCut, err := Run(context.Background(), cfgCut, &sliceSource{facts: facts}, &scriptStrategy{onDecision: strat.onDecision})
	if err != nil {
		t.Fatalf("Run cutoff: %v", err)
	}
	_ = resCut.PrefixRollingHash

	bm := NewBookMatcher()
	bm.OnFact(timeline.NewBookL2SnapshotFact(mustTs(t1Open), krxKey, 1, timeline.BookL2Payload{
		Bids: []timeline.BookLevel{{Price: mustI(100), Qty: mustI(5)}},
		Asks: []timeline.BookLevel{{Price: mustI(101), Qty: mustI(2)}, {Price: mustI(102), Qty: mustI(5)}},
	}))
	bm.OnFact(timeline.NewBookL2DeltaFact(mustTs(t1Open+1), krxKey, 2, timeline.BookL2Payload{
		Asks: []timeline.BookLevel{{Price: mustI(102), Qty: mustI(0)}, {Price: mustI(103), Qty: mustI(4)}},
	}))
	if !bm.HasBook(krxKey) || !bm.HasQuote(krxKey) {
		t.Fatalf("expected HasBook+HasQuote")
	}
	if sl, reason := bm.Match(BookMatchReq{Key: krxKey, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFPostOnly, RemQty: mustI(1), LimitPrice: mustI(101)}); reason != CancelReasonPostOnlyCross || len(sl) != 0 {
		t.Fatalf("expected PostOnlyCross, got %v %v", sl, reason)
	}
	if _, reason := bm.Match(BookMatchReq{Key: krxKey, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFFOK, RemQty: mustI(10), LimitPrice: mustI(103)}); reason != CancelReasonExpired {
		t.Fatalf("expected FOK insufficient book cancel")
	}
	if sl, reason := bm.Match(BookMatchReq{Key: krxKey, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFIOC, RemQty: mustI(3)}); reason != "" || len(sl) != 2 {
		t.Fatalf("expected 2 L2 fill slices, got %v %v", sl, reason)
	}
}

func TestPerpLiquidationAndPositionTrimAndAllocs(t *testing.T) {
	reg, interner := loadTestRegistry(t)
	btcPerp := mustID("BINANCE:perp:BTCUSDT")
	perpKey := interner.Intern(btcPerp, spec.BoardPERP)
	btBin := mustRealm("backtest/BINANCE/main")
	t0 := timeline.MakeDate(2026, 5, 1).TimeUTC().UnixMicro()
	step := 0
	strat := &scriptStrategy{
		onDecision: func(_ int64, _ PortfolioView) ([]Intent, error) {
			step++
			if step == 1 {
				return []Intent{{
					IntentID: "long-perp", Action: IntentSubmit, Realm: btBin, InstrumentID: btcPerp,
					Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFGTC, Qty: mustI(2),
				}}, nil
			}
			return nil, nil
		},
	}
	facts := []timeline.Fact{
		timeline.NewMarkIndexFact(mustTs(t0), perpKey, timeline.MarkIndexPayload{Mark: mustI(50000), Index: mustI(50000)}),
		barFact(t0, perpKey, 50000, 50500, 49500, 50000, 1000, timeline.FactFlagBarVerifiedRaw),
		timeline.NewMarkIndexFact(mustTs(t0+3_600_000_000), perpKey, timeline.MarkIndexPayload{Mark: mustI(50000), Index: mustI(50000)}),
		barFact(t0+3_600_000_000, perpKey, 50000, 50100, 49900, 50000, 1000, timeline.FactFlagBarVerifiedRaw),
		timeline.NewMarkIndexFact(mustTs(t0+7_200_000_000), perpKey, timeline.MarkIndexPayload{Mark: mustI(20000), Index: mustI(20000)}),
		timeline.NewFundingRateFact(mustTs(t0+7_200_000_000), perpKey, fixed.Int128FromRaw(fixed.Scale/1000), fixed.Int128{}),
		barFact(t0+7_200_000_000, perpKey, 20000, 20100, 19900, 20000, 1000, timeline.FactFlagBarVerifiedRaw),
	}
	cfg := RunConfig{
		Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btBin, DefaultSleeveID: "alpha",
		BarInterval:        "1h",
		EvalReturnInterval: spec.ReturnInterval1H,
		InitialCapital:     map[spec.Realm]map[spec.AssetID]fixed.Int128{btBin: {spec.AssetUSDT: mustI(15_000)}},
		InstrumentRealms:   map[spec.InstrumentID]spec.Realm{btcPerp: btBin},
		AssetSpecProvider:  testAssetProvider{posRules: []spec.PositionRiskRule{maxPosRule{limit: mustI(3)}}},
	}
	res, err := Run(context.Background(), cfg, &sliceSource{facts: facts}, strat)
	if err != nil {
		t.Fatalf("Run perp liq: %v", err)
	}
	if res.LiquidationCount == 0 || !res.ConservationOK || len(res.BankruptRealms) == 0 {
		t.Fatalf("expected perp liquidation & bankruptcy clearance, got %+v", res)
	}
	stAlloc, err := NewRuntimeState(cfg, &scriptStrategy{})
	if err != nil {
		t.Fatalf("NewRuntimeState allocs: %v", err)
	}
	stAlloc.setMark(btcPerp, perpKey, MarkSnapshot{Price: mustI(50000), TsUtcUs: t0})
	allocs := testing.AllocsPerRun(100, func() {
		mq, ok := stAlloc.markLookup(btcPerp)
		if !ok || mq.Price.IsZero() {
			t.Fatal("missing mark")
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs/op on scalar markLookup, got %v", allocs)
	}
}

func TestFillDelayBarsPreservesTIFDayAndMOCUntilArrivalBar(t *testing.T) {
	reg, interner := loadTestRegistry(t)
	krx := mustID("KRX:equity:005930")
	krxKey := interner.Intern(krx, spec.BoardKOSPI)
	krx2 := mustID("KRX:equity:005931")
	krx2Key := interner.Intern(krx2, spec.BoardKOSPI)
	btKRX := mustRealm("backtest/KRX/main")
	cal, _ := spec.CalendarByName("KRX")
	d1 := cal.SessionCloseMicros(timeline.MakeDate(2026, 6, 1))
	d2 := cal.SessionCloseMicros(timeline.MakeDate(2026, 6, 2))
	d3 := cal.SessionCloseMicros(timeline.MakeDate(2026, 6, 3))

	step := 0
	strat := &scriptStrategy{
		onDecision: func(_ int64, _ PortfolioView) ([]Intent, error) {
			step++
			if step == 1 {
				return []Intent{
					{IntentID: "day-delay", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFDay, Qty: mustI(2), LimitPrice: mustI(70000)},
					{IntentID: "moc-delay", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx2, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFMOC, Qty: mustI(3)},
				}, nil
			}
			return nil, nil
		},
	}
	facts := []timeline.Fact{
		barFact(d1, krxKey, 70000, 70500, 69500, 70000, 100000, timeline.FactFlagBarVerifiedRaw),
		barFact(d1, krx2Key, 70000, 70500, 69500, 70000, 100000, timeline.FactFlagBarVerifiedRaw),
		barFact(d2, krxKey, 70000, 70500, 69500, 70000, 100000, timeline.FactFlagBarVerifiedRaw),
		barFact(d2, krx2Key, 70000, 70500, 69500, 70000, 100000, timeline.FactFlagBarVerifiedRaw),
		barFact(d3, krxKey, 69500, 70500, 69000, 69800, 100000, timeline.FactFlagBarVerifiedRaw),
		barFact(d3, krx2Key, 69500, 70500, 69000, 69800, 100000, timeline.FactFlagBarVerifiedRaw),
	}
	cfg := RunConfig{
		Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btKRX, DefaultSleeveID: "alpha",
		InitialCapital: map[spec.Realm]map[spec.AssetID]fixed.Int128{btKRX: {spec.AssetKRW: mustI(5_000_000)}},
		FillDelayBars:  2,
	}
	res, err := Run(context.Background(), cfg, &sliceSource{facts: facts}, strat)
	if err != nil {
		t.Fatalf("Run FillDelayBars=2: %v", err)
	}
	if res.FillCount != 2 || res.FirstFillUs != d3 || !res.AllFillsVerifiedRaw || len(res.TerminalOpenPositions) != 2 {
		t.Fatalf("expected both TIFDay and TIFMOC to fill on d3 (%d), got %+v", d3, res)
	}
}

func TestVerifiedBarTransitionsBookAndEntitlement(t *testing.T) {
	reg, interner := loadTestRegistry(t)
	krx := mustID("KRX:equity:005930")
	krxKey := interner.Intern(krx, spec.BoardKOSPI)
	rtID := mustID("KRX:equity:005930.RT")
	interner.Intern(rtID, spec.BoardKOSPI)
	btKRX := mustRealm("backtest/KRX/main")
	cal, _ := spec.CalendarByName("KRX")
	d1 := cal.SessionCloseMicros(timeline.MakeDate(2026, 6, 8))
	d2 := cal.SessionCloseMicros(timeline.MakeDate(2026, 6, 9))
	d3 := cal.SessionCloseMicros(timeline.MakeDate(2026, 6, 10))

	step := 0
	strat := &scriptStrategy{
		onDecision: func(_ int64, _ PortfolioView) ([]Intent, error) {
			step++
			if step == 1 {
				return []Intent{{IntentID: "b1", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFMOC, Qty: mustI(10)}}, nil
			}
			return nil, nil
		},
	}
	resUnver, err := Run(context.Background(), RunConfig{
		Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btKRX, DefaultSleeveID: "alpha",
		InitialCapital: map[spec.Realm]map[spec.AssetID]fixed.Int128{btKRX: {spec.AssetKRW: mustI(2_000_000)}},
		FillDelayBars:  1,
	}, &sliceSource{facts: []timeline.Fact{
		barFact(d1, krxKey, 70000, 70500, 69500, 70000, 100000, timeline.FactFlagBarVerifiedRaw),
		barFact(d2, krxKey, 70000, 70500, 69500, 70000, 100000, timeline.FactFlagBarVerifiedRaw),
		barFact(d3, krxKey, 70000, 70500, 69500, 70000, 100000, 0),
	}}, strat)
	if err != nil {
		t.Fatalf("Run unverified flip: %v", err)
	}
	if resUnver.FillCount != 1 || !resUnver.AllFillsVerifiedRaw || len(resUnver.TerminalOpenPositions) != 1 || resUnver.TerminalOpenPositions[0].VerifiedRaw {
		t.Fatalf("expected unverified bar to flip TerminalOpenPositions.VerifiedRaw=false, got %+v", resUnver)
	}

	stepBook := 0
	resBook, err := Run(context.Background(), RunConfig{
		Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btKRX, DefaultSleeveID: "alpha",
		InitialCapital: map[spec.Realm]map[spec.AssetID]fixed.Int128{btKRX: {spec.AssetKRW: mustI(2_000_000)}},
		FillDelayBars:  1,
	}, &sliceSource{facts: []timeline.Fact{
		timeline.NewQuoteL1Fact(mustTs(d1), krxKey, timeline.QuoteL1Payload{BidPrice: mustI(69900), BidQty: mustI(10), AskPrice: mustI(70000), AskQty: mustI(10)}),
		timeline.NewBookL2SnapshotFact(mustTs(d2), krxKey, 1, timeline.BookL2Payload{
			Bids: []timeline.BookLevel{{Price: mustI(69900), Qty: mustI(10)}},
			Asks: []timeline.BookLevel{{Price: mustI(70000), Qty: mustI(10)}},
		}),
		timeline.NewCorpActionFact(mustTs(d3), krxKey, timeline.CorpActionPayload{
			Kind: timeline.CorpActionRightsEntitlement, EntitlementInstrumentID: rtID.String(), Num: 1, Den: 2, CashPerShare: mustI(50000),
		}),
		barFact(d3, krxKey, 70000, 70500, 69500, 70000, 100000, timeline.FactFlagBarVerifiedRaw),
	}}, &scriptStrategy{
		onDecision: func(_ int64, _ PortfolioView) ([]Intent, error) {
			stepBook++
			if stepBook == 1 {
				return []Intent{{IntentID: "b-book", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(4)}}, nil
			}
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("Run book+rights: %v", err)
	}
	if !resBook.AllFillsVerifiedRaw || resBook.FillCount != 1 {
		t.Fatalf("expected raw book fill AllFillsVerifiedRaw=true, got %+v", resBook)
	}
	foundRT := false
	for _, tp := range resBook.TerminalOpenPositions {
		if tp.InstrumentID == rtID {
			foundRT = true
			if !tp.VerifiedRaw || tp.UnderlyingInstrumentID != krx {
				t.Fatalf("expected .RT VerifiedRaw=true via underlying %v, got %+v", krx, tp)
			}
		}
	}
	if !foundRT {
		t.Fatalf("expected .RT terminal position, got %+v", resBook.TerminalOpenPositions)
	}
}

func TestLiquidityETFLPStillCapsNonETFAndCashBuyIgnoresSpotEquity(t *testing.T) {
	reg, interner := loadTestRegistry(t)
	kospi := mustID("KRX:equity:005930")
	kospiKey := interner.Intern(kospi, spec.BoardKOSPI)
	etf := mustID("KRX:etf:069500")
	etfKey := interner.Intern(etf, spec.BoardETF)
	btKRX := mustRealm("backtest/KRX/main")
	cal, _ := spec.CalendarByName("KRX")
	d1 := cal.SessionCloseMicros(timeline.MakeDate(2026, 7, 1))
	d2 := cal.SessionCloseMicros(timeline.MakeDate(2026, 7, 2))
	d3 := cal.SessionCloseMicros(timeline.MakeDate(2026, 7, 3))

	step := 0
	resCap, err := Run(context.Background(), RunConfig{
		Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btKRX, DefaultSleeveID: "alpha",
		InitialCapital:      map[spec.Realm]map[spec.AssetID]fixed.Int128{btKRX: {spec.AssetKRW: mustI(5_000_000)}},
		FillDelayBars:       1,
		LiquidityPolicy:     spec.LiquidityETFLP,
		MaxParticipationBps: fixed.MustBps(1000),
	}, &sliceSource{facts: []timeline.Fact{
		barFact(d1, kospiKey, 1000, 1050, 950, 1000, 100, timeline.FactFlagBarVerifiedRaw),
		barFact(d1, etfKey, 1000, 1050, 950, 1000, 100, timeline.FactFlagBarVerifiedRaw),
		barFact(d2, kospiKey, 1000, 1050, 950, 1000, 100, timeline.FactFlagBarVerifiedRaw),
		barFact(d2, etfKey, 1000, 1050, 950, 1000, 100, timeline.FactFlagBarVerifiedRaw),
	}}, &scriptStrategy{
		onDecision: func(_ int64, _ PortfolioView) ([]Intent, error) {
			step++
			if step == 1 {
				return []Intent{
					{IntentID: "k", Action: IntentSubmit, Realm: btKRX, InstrumentID: kospi, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(25)},
					{IntentID: "e", Action: IntentSubmit, Realm: btKRX, InstrumentID: etf, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(25)},
				}, nil
			}
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("Run LiquidityETFLP: %v", err)
	}
	var gotK, gotE fixed.Int128
	for _, tp := range resCap.TerminalOpenPositions {
		switch tp.InstrumentID {
		case kospi:
			gotK = tp.Qty
		case etf:
			gotE = tp.Qty
		}
	}
	if gotK.Cmp(mustI(10)) != 0 || gotE.Cmp(mustI(25)) != 0 {
		t.Fatalf("expected KOSPI capped to 10 (10%% of 100) and ETF uncapped 25 under LiquidityETFLP, got K=%v E=%v", gotK, gotE)
	}

	stepCash := 0
	resCash, err := Run(context.Background(), RunConfig{
		Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btKRX, DefaultSleeveID: "alpha",
		InitialCapital: map[spec.Realm]map[spec.AssetID]fixed.Int128{btKRX: {spec.AssetKRW: mustI(1_000_000)}},
		FillDelayBars:  1,
	}, &sliceSource{facts: []timeline.Fact{
		barFact(d1, kospiKey, 10000, 10100, 9900, 10000, 10000, timeline.FactFlagBarVerifiedRaw),
		barFact(d2, kospiKey, 10000, 10100, 9900, 10000, 10000, timeline.FactFlagBarVerifiedRaw),
		barFact(d3, kospiKey, 10000, 10100, 9900, 10000, 10000, timeline.FactFlagBarVerifiedRaw),
	}}, &scriptStrategy{
		onDecision: func(_ int64, _ PortfolioView) ([]Intent, error) {
			stepCash++
			switch stepCash {
			case 1:
				return []Intent{{IntentID: "buy1", Action: IntentSubmit, Realm: btKRX, InstrumentID: kospi, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(90)}}, nil
			case 3:
				return []Intent{{IntentID: "buy2", Action: IntentSubmit, Realm: btKRX, InstrumentID: kospi, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(50)}}, nil
			}
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("Run cash affordability: %v", err)
	}
	if resCash.RejectReasonCounts["insufficient_cash"] != 1 {
		t.Fatalf("expected 1 insufficient_cash reject despite 900k held stock equity, got %+v", resCash.RejectReasonCounts)
	}
}
