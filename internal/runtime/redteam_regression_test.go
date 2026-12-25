package runtime

import (
	"context"
	"sync"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type stepDropPosRule struct {
	dropAfterUs int64
	high, low   fixed.Int128
}

func (r stepDropPosRule) MaxPositionAbsQty(ctx spec.PositionRiskContext) (*fixed.Int128, error) {
	v := r.high
	if ctx.AvailUs >= r.dropAfterUs {
		v = r.low
	}
	return &v, nil
}

func TestRegressionKRXShortDefaultMaintenanceMarginNotDoubleCounted(t *testing.T) {
	reg, interner := loadTestRegistry(t)
	id := mustID("KRX:equity:005930")
	k := interner.Intern(id, spec.BoardKOSPI)
	btKRX := mustRealm("backtest/KRX/main")
	cal, _ := spec.CalendarByName("KRX")
	d1 := cal.SessionCloseMicros(timeline.MakeDate(2026, 7, 1))
	d2 := cal.SessionCloseMicros(timeline.MakeDate(2026, 7, 2))
	d3 := cal.SessionCloseMicros(timeline.MakeDate(2026, 7, 3))

	step := 0
	strat := &scriptStrategy{
		onDecision: func(_ int64, _ PortfolioView) ([]Intent, error) {
			step++
			if step == 1 {
				return []Intent{{
					IntentID: "short-1", Action: IntentSubmit, Realm: btKRX, InstrumentID: id,
					Side: spec.SideSell, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(100), LocateID: "loc-1",
				}}, nil
			}
			return nil, nil
		},
	}
	facts := []timeline.Fact{
		barFact(d1, k, 100000, 101000, 99000, 100000, 100000, timeline.FactFlagBarVerifiedRaw),
		barFact(d2, k, 100000, 101000, 99000, 100000, 100000, timeline.FactFlagBarVerifiedRaw),
		barFact(d3, k, 100000, 101000, 99000, 100000, 100000, timeline.FactFlagBarVerifiedRaw),
	}
	res, err := Run(context.Background(), RunConfig{
		Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btKRX, DefaultSleeveID: "alpha",
		InitialCapital: map[spec.Realm]map[spec.AssetID]fixed.Int128{btKRX: {spec.AssetKRW: mustI(10_000_000)}},
		FillDelayBars:  1,
	}, &sliceSource{facts: facts}, strat)
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.LiquidationCount != 0 {
		t.Fatalf("spurious liquidation of well-margined KRX short: LiquidationCount=%d", res.LiquidationCount)
	}
}

func TestRegressionConcurrentDeterministicRollingHashPositionTrimOrder(t *testing.T) {
	reg, interner := loadTestRegistry(t)
	idA := mustID("KRX:equity:005930")
	idB := mustID("KRX:equity:000660")
	idC := mustID("KRX:equity:035420")
	idD := mustID("KRX:equity:005380")
	kA := interner.Intern(idA, spec.BoardKOSPI)
	kB := interner.Intern(idB, spec.BoardKOSPI)
	kC := interner.Intern(idC, spec.BoardKOSPI)
	kD := interner.Intern(idD, spec.BoardKOSPI)
	btKRX := mustRealm("backtest/KRX/main")
	cal, _ := spec.CalendarByName("KRX")
	d1 := cal.SessionCloseMicros(timeline.MakeDate(2026, 7, 1))
	d2 := cal.SessionCloseMicros(timeline.MakeDate(2026, 7, 2))
	d3 := cal.SessionCloseMicros(timeline.MakeDate(2026, 7, 3))
	d4 := cal.SessionCloseMicros(timeline.MakeDate(2026, 7, 6))

	runOnce := func() Hash32 {
		step := 0
		strat := &scriptStrategy{
			onDecision: func(_ int64, _ PortfolioView) ([]Intent, error) {
				step++
				if step == 1 {
					return []Intent{
						{IntentID: "buy-a", Action: IntentSubmit, Realm: btKRX, InstrumentID: idA, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(10)},
						{IntentID: "buy-b", Action: IntentSubmit, Realm: btKRX, InstrumentID: idB, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(10)},
						{IntentID: "buy-c", Action: IntentSubmit, Realm: btKRX, InstrumentID: idC, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(10)},
						{IntentID: "buy-d", Action: IntentSubmit, Realm: btKRX, InstrumentID: idD, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(10)},
					}, nil
				}
				return nil, nil
			},
		}
		facts := []timeline.Fact{
			barFact(d1, kA, 1000, 1050, 950, 1000, 10000, timeline.FactFlagBarVerifiedRaw),
			barFact(d1, kB, 1000, 1050, 950, 1000, 10000, timeline.FactFlagBarVerifiedRaw),
			barFact(d1, kC, 1000, 1050, 950, 1000, 10000, timeline.FactFlagBarVerifiedRaw),
			barFact(d1, kD, 1000, 1050, 950, 1000, 10000, timeline.FactFlagBarVerifiedRaw),
			barFact(d2, kA, 1000, 1050, 950, 1000, 10000, timeline.FactFlagBarVerifiedRaw),
			barFact(d2, kB, 1000, 1050, 950, 1000, 10000, timeline.FactFlagBarVerifiedRaw),
			barFact(d2, kC, 1000, 1050, 950, 1000, 10000, timeline.FactFlagBarVerifiedRaw),
			barFact(d2, kD, 1000, 1050, 950, 1000, 10000, timeline.FactFlagBarVerifiedRaw),
			barFact(d3, kA, 1000, 1050, 950, 1000, 10000, timeline.FactFlagBarVerifiedRaw),
			barFact(d3, kB, 1000, 1050, 950, 1000, 10000, timeline.FactFlagBarVerifiedRaw),
			barFact(d3, kC, 1000, 1050, 950, 1000, 10000, timeline.FactFlagBarVerifiedRaw),
			barFact(d3, kD, 1000, 1050, 950, 1000, 10000, timeline.FactFlagBarVerifiedRaw),
			barFact(d4, kA, 1000, 1050, 950, 1000, 10000, timeline.FactFlagBarVerifiedRaw),
			barFact(d4, kB, 1000, 1050, 950, 1000, 10000, timeline.FactFlagBarVerifiedRaw),
			barFact(d4, kC, 1000, 1050, 950, 1000, 10000, timeline.FactFlagBarVerifiedRaw),
			barFact(d4, kD, 1000, 1050, 950, 1000, 10000, timeline.FactFlagBarVerifiedRaw),
		}
		cfg := RunConfig{
			Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btKRX, DefaultSleeveID: "alpha",
			InitialCapital:    map[spec.Realm]map[spec.AssetID]fixed.Int128{btKRX: {spec.AssetKRW: mustI(1_000_000)}},
			FillDelayBars:     1,
			AssetSpecProvider: testAssetProvider{posRules: []spec.PositionRiskRule{stepDropPosRule{dropAfterUs: d3, high: mustI(20), low: mustI(5)}}},
		}
		res, err := Run(context.Background(), cfg, &sliceSource{facts: facts}, strat)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		return res.RollingHash
	}

	first := runOnce()
	const workers = 20
	hashes := make([]Hash32, workers)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			hashes[idx] = runOnce()
		}(w)
	}
	wg.Wait()
	for i, h := range hashes {
		if h != first {
			t.Fatalf("non-deterministic RollingHash across concurrent replays: worker %d got %s, want %s", i, h, first)
		}
	}
}

func TestRegressionDeterministicBorrowFeeAccrualOrder(t *testing.T) {
	reg, interner := loadTestRegistry(t)
	idA := mustID("KRX:equity:005930")
	idB := mustID("KRX:equity:000660")
	idLong := mustID("KRX:equity:035420")
	kA := interner.Intern(idA, spec.BoardKOSPI)
	kB := interner.Intern(idB, spec.BoardKOSPI)
	kLong := interner.Intern(idLong, spec.BoardKOSPI)
	btKRX := mustRealm("backtest/KRX/main")
	cal, _ := spec.CalendarByName("KRX")
	d0 := cal.SessionCloseMicros(timeline.MakeDate(2026, 6, 30))
	d1 := cal.SessionCloseMicros(timeline.MakeDate(2026, 7, 1))
	d2 := cal.SessionCloseMicros(timeline.MakeDate(2026, 7, 2))
	d3 := cal.SessionCloseMicros(timeline.MakeDate(2026, 7, 3))

	runOnce := func() (fixed.Int128, fixed.Int128) {
		step := 0
		strat := &scriptStrategy{
			onDecision: func(_ int64, _ PortfolioView) ([]Intent, error) {
				step++
				switch step {
				case 1:
					return []Intent{
						{IntentID: "buy-long", Action: IntentSubmit, Realm: btKRX, InstrumentID: idLong, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(300)},
					}, nil
				case 2:
					return []Intent{
						{IntentID: "sell-long", Action: IntentSubmit, Realm: btKRX, InstrumentID: idLong, Side: spec.SideSell, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(300)},
						{IntentID: "short-a", Action: IntentSubmit, Realm: btKRX, InstrumentID: idA, Side: spec.SideSell, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(100), LocateID: "loc-a"},
						{IntentID: "short-b", Action: IntentSubmit, Realm: btKRX, InstrumentID: idB, Side: spec.SideSell, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(100), LocateID: "loc-b"},
					}, nil
				}
				return nil, nil
			},
		}
		facts := []timeline.Fact{
			barFact(d0, kLong, 100000, 101000, 99000, 100000, 100000, timeline.FactFlagBarVerifiedRaw),
			barFact(d0, kA, 100000, 101000, 99000, 100000, 100000, timeline.FactFlagBarVerifiedRaw),
			barFact(d0, kB, 100000, 101000, 99000, 100000, 100000, timeline.FactFlagBarVerifiedRaw),
			barFact(d1, kLong, 100000, 101000, 99000, 100000, 100000, timeline.FactFlagBarVerifiedRaw),
			barFact(d1, kA, 100000, 101000, 99000, 100000, 100000, timeline.FactFlagBarVerifiedRaw),
			barFact(d1, kB, 100000, 101000, 99000, 100000, 100000, timeline.FactFlagBarVerifiedRaw),
			barFact(d2, kLong, 100000, 101000, 99000, 100000, 100000, timeline.FactFlagBarVerifiedRaw),
			barFact(d2, kA, 100000, 101000, 99000, 100000, 100000, timeline.FactFlagBarVerifiedRaw),
			barFact(d2, kB, 100000, 101000, 99000, 100000, 100000, timeline.FactFlagBarVerifiedRaw),
			barFact(d3, kLong, 100000, 101000, 99000, 100000, 100000, timeline.FactFlagBarVerifiedRaw),
			barFact(d3, kA, 100000, 101000, 99000, 100000, 100000, timeline.FactFlagBarVerifiedRaw),
			barFact(d3, kB, 100000, 101000, 99000, 100000, 100000, timeline.FactFlagBarVerifiedRaw),
		}
		cfg := RunConfig{
			Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btKRX, DefaultSleeveID: "alpha",
			InitialCapital: map[spec.Realm]map[spec.AssetID]fixed.Int128{btKRX: {spec.AssetKRW: mustI(30_034_000)}},
			FillDelayBars:  1,
		}
		st, err := NewRuntimeState(cfg, strat)
		if err != nil {
			t.Fatal(err)
		}
		acc := newRunAcc(st)
		if err := acc.runSimulated(context.Background(), &sliceSource{facts: facts}); err != nil {
			t.Fatal(err)
		}
		gl, _ := st.Account(btKRX)
		bpA := gl.Balance(ledger.CoAKey{Realm: btKRX, SleeveID: "alpha", AssetID: spec.AssetKRW, InstrumentID: idA, Bucket: ledger.BucketBorrowPayable})
		bpB := gl.Balance(ledger.CoAKey{Realm: btKRX, SleeveID: "alpha", AssetID: spec.AssetKRW, InstrumentID: idB, Bucket: ledger.BucketBorrowPayable})
		return bpA, bpB
	}
	a0, b0 := runOnce()
	for i := range 30 {
		ai, bi := runOnce()
		if ai.Cmp(a0) != 0 || bi.Cmp(b0) != 0 {
			t.Fatalf("borrow accrual non-determinism on run %d: (%s,%s) vs (%s,%s)", i, ai, bi, a0, b0)
		}
	}
}

func TestRegressionL2BookDrainNotResurrectedInStep2b(t *testing.T) {
	reg, interner := loadTestRegistry(t)
	krx := mustID("KRX:equity:005930")
	krxKey := interner.Intern(krx, spec.BoardKOSPI)
	btKRX := mustRealm("backtest/KRX/main")
	cal, _ := spec.CalendarByName("KRX")
	d1 := cal.SessionOpenMicros(timeline.MakeDate(2026, 7, 1))
	d2 := cal.SessionOpenMicros(timeline.MakeDate(2026, 7, 2))
	d3 := cal.SessionOpenMicros(timeline.MakeDate(2026, 7, 3))

	step := 0
	strat := &scriptStrategy{
		onDecision: func(_ int64, _ PortfolioView) ([]Intent, error) {
			step++
			if step == 1 {
				return []Intent{{IntentID: "b1", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFDay, Qty: mustI(5), LimitPrice: mustI(70000)}}, nil
			}
			if step == 2 {
				return []Intent{{IntentID: "b2", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFDay, Qty: mustI(5), LimitPrice: mustI(70000)}}, nil
			}
			return nil, nil
		},
	}
	facts := []timeline.Fact{
		barFact(d1, krxKey, 70000, 70000, 70000, 70000, 1000, timeline.FactFlagBarVerifiedRaw),
		timeline.NewBookL2SnapshotFact(mustTs(d2), krxKey, 1, timeline.BookL2Payload{
			Bids: []timeline.BookLevel{{Price: mustI(69900), Qty: mustI(10)}},
			Asks: []timeline.BookLevel{{Price: mustI(70000), Qty: mustI(5)}},
		}),
		timeline.NewQuoteL1Fact(mustTs(d3), krxKey, timeline.QuoteL1Payload{
			BidPrice: mustI(69900), BidQty: mustI(10), AskPrice: mustI(70100), AskQty: mustI(10),
		}),
	}
	res, err := Run(context.Background(), RunConfig{
		Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btKRX, DefaultSleeveID: "alpha",
		InitialCapital: map[spec.Realm]map[spec.AssetID]fixed.Int128{btKRX: {spec.AssetKRW: mustI(2_000_000)}},
		FillDelayBars:  1,
	}, &sliceSource{facts: facts}, strat)
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.FillCount != 1 || res.TerminalOpenPositions[0].Qty.Cmp(mustI(5)) != 0 {
		t.Fatalf("expected 1 fill for 5 shares (drained L2 ask resurrected in step2b), got FillCount=%d positions=%+v", res.FillCount, res.TerminalOpenPositions)
	}
}

func TestRegressionMarginCashOnlyUnsettledAndBookAffordability(t *testing.T) {
	reg, interner := loadTestRegistry(t)
	krx := mustID("KRX:equity:005930")
	krxKey := interner.Intern(krx, spec.BoardKOSPI)
	btKRX := mustRealm("backtest/KRX/main")
	cal, _ := spec.CalendarByName("KRX")
	d1 := cal.SessionCloseMicros(timeline.MakeDate(2026, 7, 1))
	d2 := cal.SessionCloseMicros(timeline.MakeDate(2026, 7, 2))
	d3 := cal.SessionCloseMicros(timeline.MakeDate(2026, 7, 3))
	d4 := cal.SessionCloseMicros(timeline.MakeDate(2026, 7, 6))

	step := 0
	strat := &scriptStrategy{
		onDecision: func(_ int64, _ PortfolioView) ([]Intent, error) {
			step++
			switch step {
			case 1:
				return []Intent{{IntentID: "buy-all", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(10)}}, nil
			case 2:
				return []Intent{{IntentID: "sell-all", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx, Side: spec.SideSell, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(10)}}, nil
			case 3:
				return []Intent{{IntentID: "rebuy-unsettled", Action: IntentSubmit, Realm: btKRX, InstrumentID: krx, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustI(5)}}, nil
			}
			return nil, nil
		},
	}
	facts := []timeline.Fact{
		timeline.NewQuoteL1Fact(mustTs(d1), krxKey, timeline.QuoteL1Payload{BidPrice: mustI(10000), BidQty: mustI(100), AskPrice: mustI(10000), AskQty: mustI(100)}),
		timeline.NewQuoteL1Fact(mustTs(d2), krxKey, timeline.QuoteL1Payload{BidPrice: mustI(10000), BidQty: mustI(100), AskPrice: mustI(10000), AskQty: mustI(100)}),
		timeline.NewQuoteL1Fact(mustTs(d3), krxKey, timeline.QuoteL1Payload{BidPrice: mustI(10000), BidQty: mustI(100), AskPrice: mustI(10000), AskQty: mustI(100)}),
		timeline.NewQuoteL1Fact(mustTs(d4), krxKey, timeline.QuoteL1Payload{BidPrice: mustI(10000), BidQty: mustI(100), AskPrice: mustI(10000), AskQty: mustI(100)}),
	}
	res, err := Run(context.Background(), RunConfig{
		Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btKRX, DefaultSleeveID: "alpha",
		InitialCapital: map[spec.Realm]map[spec.AssetID]fixed.Int128{btKRX: {spec.AssetKRW: mustI(105_000)}},
		FillDelayBars:  1,
	}, &sliceSource{facts: facts}, strat)
	if err != nil {
		t.Fatalf("Run crashed with MarginCashOnly + UnsettledCash + QuoteL1: %v", err)
	}
	if res.RejectReasonCounts["insufficient_cash"] != 1 {
		t.Fatalf("expected rebuy-unsettled rejected in Step with insufficient_cash=1, got %+v", res.RejectReasonCounts)
	}
}
