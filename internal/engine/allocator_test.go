package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestMultiStrategyAllocatorGuardsAndDrawdown(t *testing.T) {
	noop := func() Strategy {
		return &scriptedStrat{name: "noop", fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) { return nil, nil }}
	}
	if _, err := AllocatorFactory(AllocatorConfig{}); !errors.Is(err, ErrInvalidAllocatorConfig) {
		t.Fatalf("expected empty sleeves error, got %v", err)
	}
	if _, err := AllocatorFactory(AllocatorConfig{
		Sleeves: []SleeveSpec{{Name: "a:b", Factory: noop, WeightBps: fixed.NewBps(5000)}},
	}); !errors.Is(err, ErrInvalidAllocatorConfig) {
		t.Fatalf("expected delimiter error, got %v", err)
	}
	if _, err := AllocatorFactory(AllocatorConfig{
		Sleeves: []SleeveSpec{
			{Name: "s1", Factory: noop, WeightBps: fixed.NewBps(6000)},
			{Name: "s2", Factory: noop, WeightBps: fixed.NewBps(5000)},
		},
	}); !errors.Is(err, ErrInvalidAllocatorConfig) {
		t.Fatalf("expected weight sum > 10000 error, got %v", err)
	}

	d0 := timeline.MakeDate(2026, time.May, 4)
	d1 := timeline.MakeDate(2026, time.May, 5)
	d2 := timeline.MakeDate(2026, time.May, 6)
	d3 := timeline.MakeDate(2026, time.May, 7)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	mkBar := func(sym string, d timeline.Date, open, high, low, closePx int64) timeline.Fact {
		av := d.KSTMarketCloseMicros()
		return timeline.Fact{
			Kind:   timeline.FactBar,
			Symbol: sym,
			TS: timeline.Timestamps{
				Event:     timeline.NewEventTs(av),
				Available: timeline.NewAvailableTs(av),
				Received:  timeline.NewReceivedTs(av),
			},
			Payload: pit.MarketBar{
				Symbol: sym, Market: instrument.MarketKRXKOSPI, Date: d,
				RawOpen: p(open), RawHigh: p(high), RawLow: p(low), RawClose: p(closePx), PrevClose: p(open),
				Volume: q(1_000_000), VerifiedRaw: true,
			},
		}
	}
	stream, err := timeline.NewStream([]timeline.Fact{
		mkBar("005930", d0, 100_000, 101_000, 99_000, 100_000),
		mkBar("005930", d1, 100_000, 101_000, 99_000, 100_000),
		mkBar("005930", d2, 80_000, 81_000, 79_000, 80_000),
		mkBar("005930", d3, 80_000, 81_000, 79_000, 80_000),
	})
	if err != nil {
		t.Fatal(err)
	}

	factory, err := AllocatorFactory(AllocatorConfig{
		Name:           "test_alloc",
		MaxDrawdownBps: fixed.NewBps(500),
		Sleeves: []SleeveSpec{
			{
				Name:      "beta",
				WeightBps: fixed.NewBps(4000),
				Factory: func() Strategy {
					return &scriptedStrat{name: "beta", fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
						if ctx.Date() == d0 {
							return []execution.OrderRequest{
								{ClientOrderID: "buy", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q(10), Date: d0},
							}, nil
						}
						return nil, nil
					}}
				},
			},
			{
				Name:      "alpha",
				WeightBps: fixed.NewBps(5000),
				Factory: func() Strategy {
					return &scriptedStrat{name: "alpha", fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
						switch ctx.Date() {
						case d0:
							return []execution.OrderRequest{
								{ClientOrderID: "buy", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q(10), Date: d0},
							}, nil
						case d2:
							return []execution.OrderRequest{
								{ClientOrderID: "reopen", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q(1), Date: d2},
								{ClientOrderID: "exit", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: ctx.PositionQty("005930"), ReduceOnly: true, Date: d2},
							}, nil
						}
						return nil, nil
					}}
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(1_000_000)
	res, err := Run(stream, factory(), RunConfig{
		Mode:          execution.ModeBacktest,
		InitialCash:   initCash,
		Costs:         instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		FillDelayBars: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := res.FinalLedger.VerifyConservation(res.Marks); err != nil {
		t.Fatal(err)
	}
	if len(res.Decisions) < 2 {
		t.Fatalf("expected >=2 decision steps, got %+v", res.Decisions)
	}
	if len(res.Decisions[0].Orders) != 1 || res.Decisions[0].Orders[0].ClientOrderID != "alpha:buy" || res.Decisions[0].Orders[0].Qty != q(5) {
		t.Fatalf("expected sorted alpha to win collision and cap qty=5 (50%% of 1M @ 100k), got %+v", res.Decisions[0].Orders)
	}
	if len(res.Decisions[1].Orders) != 1 || res.Decisions[1].Orders[0].ClientOrderID != "alpha:exit" {
		t.Fatalf("expected drawdown breaker to block alpha:reopen while allowing alpha:exit, got %+v", res.Decisions[1].Orders)
	}
	if len(res.FinalLedger.Positions) != 0 {
		t.Fatalf("expected position closed after drawdown exit, got %+v", res.FinalLedger.Positions)
	}
}

func TestRedteamHardeningAllocatorClosingBudgetAndLimitBypass(t *testing.T) {
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	mkUSBar := func(sym string, d timeline.Date, px int64) timeline.Fact {
		av := d.USMarketCloseMicros()
		return timeline.Fact{
			Kind:   timeline.FactBar,
			Symbol: sym,
			TS: timeline.Timestamps{
				Event:     timeline.NewEventTs(av),
				Available: timeline.NewAvailableTs(av),
				Received:  timeline.NewReceivedTs(av),
			},
			Payload: pit.MarketBar{
				Symbol: sym, Market: instrument.MarketUS, Date: d,
				RawOpen: p(px), RawHigh: p(px), RawLow: p(px), RawClose: p(px), PrevClose: p(px),
				Volume: q(1_000_000), VerifiedRaw: true,
			},
		}
	}
	usCosts := instrument.CostSchedule{Explicit: true, Market: instrument.MarketUS, BuyFeeBps: fixed.NewBps(10), SellFeeBps: fixed.NewBps(10)}

	d0 := timeline.MakeDate(2026, time.May, 4)
	d1 := timeline.MakeDate(2026, time.May, 5)
	d2 := timeline.MakeDate(2026, time.May, 6)
	d3 := timeline.MakeDate(2026, time.May, 7)

	sHalt, err := timeline.NewStream([]timeline.Fact{
		mkUSBar("S", d0, 100),
		mkUSBar("S", d1, 100),
		mkUSBar("S", d2, 200),
		mkUSBar("S", d3, 200),
	})
	if err != nil {
		t.Fatal(err)
	}
	allocHalt, err := NewMultiStrategyAllocator(AllocatorConfig{
		Name:           "p0_2_halt",
		MaxDrawdownBps: fixed.NewBps(500),
		Sleeves: []SleeveSpec{
			{
				Name:      "s1",
				WeightBps: fixed.NewBps(1_000),
				Factory: func() Strategy {
					return &scriptedStrat{name: "s1", fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
						switch ctx.Date() {
						case d0:
							return []execution.OrderRequest{
								{ClientOrderID: "short", Symbol: "S", Market: instrument.MarketUS, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q(2), LocateID: "NSDS-1", Date: d0},
							}, nil
						case d2:
							sh := ctx.ShortPositionQty("S")
							if sh.IsZero() {
								return nil, nil
							}
							var ords []execution.OrderRequest
							for i := 0; i < 5; i++ {
								ords = append(ords, execution.OrderRequest{
									ClientOrderID: string(rune('a' + i)),
									Symbol:        "S",
									Market:        instrument.MarketUS,
									Side:          ledger.SideBuy,
									Type:          execution.OrderMarket,
									Qty:           sh,
									Date:          d2,
								})
							}
							return ords, nil
						}
						return nil, nil
					}}
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cash2k, _ := fixed.CashFromInt(2_000)
	resHalt, err := Run(sHalt, allocHalt, RunConfig{
		Mode: execution.ModeBacktest, InitialCash: cash2k, Costs: usCosts, FillDelayBars: 1,
		AllowShort: true, ShortCollateralBps: fixed.NewBps(10_500), ShortMaturityDays: 90,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !allocHalt.Halted() {
		t.Fatalf("expected allocator halted after 10%% drawdown")
	}
	if len(resHalt.FinalLedger.Positions) != 0 {
		t.Fatalf("repeated short-cover buys bypassed drawdown halt and opened LONG: %+v", resHalt.FinalLedger.Positions)
	}
	if len(resHalt.FinalLedger.ShortPositions) != 0 {
		t.Fatalf("expected first cover buy to close short, got %+v", resHalt.FinalLedger.ShortPositions)
	}
	if err := resHalt.FinalLedger.VerifyConservation(resHalt.Marks); err != nil {
		t.Fatal(err)
	}

	subPx, _ := fixed.NewPrice(fixed.Scale - 1)
	q1Tick, _ := fixed.NewQty(1)
	mkSubBar := func(sym string, d timeline.Date) timeline.Fact {
		av := d.USMarketCloseMicros()
		return timeline.Fact{
			Kind:   timeline.FactBar,
			Symbol: sym,
			TS: timeline.Timestamps{
				Event:     timeline.NewEventTs(av),
				Available: timeline.NewAvailableTs(av),
				Received:  timeline.NewReceivedTs(av),
			},
			Payload: pit.MarketBar{
				Symbol: sym, Market: instrument.MarketUS, Date: d,
				RawOpen: subPx, RawHigh: subPx, RawLow: subPx, RawClose: subPx, PrevClose: subPx,
				Volume: q(1_000_000), VerifiedRaw: true,
			},
		}
	}
	sSub, err := timeline.NewStream([]timeline.Fact{
		mkSubBar("PENNY", d0),
		mkSubBar("PENNY", d1),
	})
	if err != nil {
		t.Fatal(err)
	}
	allocSub, err := NewMultiStrategyAllocator(AllocatorConfig{
		Name: "p1_11_sub",
		Sleeves: []SleeveSpec{
			{
				Name:      "s1",
				WeightBps: fixed.NewBps(1),
				Factory: func() Strategy {
					return &scriptedStrat{name: "s1", fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
						if ctx.Date() != d0 {
							return nil, nil
						}
						var ords []execution.OrderRequest
						for i := 0; i < 50; i++ {
							ords = append(ords, execution.OrderRequest{
								ClientOrderID: string(rune('a'+(i/26))) + string(rune('a'+(i%26))),
								Symbol:        "PENNY",
								Market:        instrument.MarketUS,
								Side:          ledger.SideBuy,
								Type:          execution.OrderMarket,
								Qty:           q1Tick,
								Date:          d0,
							})
						}
						return ords, nil
					}}
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	resSub, err := Run(sSub, allocSub, RunConfig{
		Mode: execution.ModeBacktest, InitialCash: fixed.NewCash(10_000), Costs: usCosts, FillDelayBars: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resSub.Decisions) == 0 || len(resSub.Decisions[0].Orders) != 1 {
		t.Fatalf("expected budgetTicks=1 to permit exactly 1 sub-unit order, got %d", len(resSub.Decisions[0].Orders))
	}

	sLimit, err := timeline.NewStream([]timeline.Fact{
		mkUSBar("LIM", d0, 10),
		mkUSBar("LIM", d1, 100),
	})
	if err != nil {
		t.Fatal(err)
	}
	allocLimit, err := NewMultiStrategyAllocator(AllocatorConfig{
		Name: "p1_12_limit",
		Sleeves: []SleeveSpec{
			{
				Name:      "s1",
				WeightBps: fixed.NewBps(1_000),
				Factory: func() Strategy {
					return &scriptedStrat{name: "s1", fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
						if ctx.Date() != d0 {
							return nil, nil
						}
						return []execution.OrderRequest{
							{
								ClientOrderID: "high-limit",
								Symbol:        "LIM",
								Market:        instrument.MarketUS,
								Side:          ledger.SideBuy,
								Type:          execution.OrderLimit,
								Qty:           q(10),
								LimitPrice:    p(100),
								Date:          d0,
							},
						}, nil
					}}
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cash1100, _ := fixed.CashFromInt(1_100)
	resLimit, err := Run(sLimit, allocLimit, RunConfig{
		Mode: execution.ModeBacktest, InitialCash: cash1100, Costs: usCosts, FillDelayBars: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resLimit.Fills) != 1 {
		t.Fatalf("expected 1 capped limit fill, got %+v", resLimit.Fills)
	}
	filledNotional, _ := fixed.CalcNotionalCeil(resLimit.Fills[0].Price, resLimit.Fills[0].Qty)
	budgetMax, _ := fixed.NotionalFromInt(110)
	if filledNotional.Ticks() > budgetMax.Ticks() {
		t.Fatalf("LimitPrice=100 bypassed 10%% WeightBps budget: filled notional %d > budget %d", filledNotional.Ticks(), budgetMax.Ticks())
	}

	resZeroMint, err := Run(sSub, &scriptedStrat{
		name: "p0_1_mint",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() == d0 {
				return []execution.OrderRequest{
					{ClientOrderID: "m1", Symbol: "PENNY", Market: instrument.MarketUS, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q1Tick, Date: d0},
				}, nil
			}
			return nil, nil
		},
	}, RunConfig{
		Mode: execution.ModeBacktest, InitialCash: fixed.NewCash(0), Costs: usCosts, FillDelayBars: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resZeroMint.Fills) != 0 || len(resZeroMint.FinalLedger.Positions) != 0 {
		t.Fatalf("expected 0-cash micro-order rejected, got fills=%d pos=%+v", len(resZeroMint.Fills), resZeroMint.FinalLedger.Positions)
	}

	sAutoCover, err := timeline.NewStream([]timeline.Fact{
		mkUSBar("EXP", d0, 100),
		mkUSBar("EXP", d1, 100),
		mkUSBar("EXP", d2, 1000),
	})
	if err != nil {
		t.Fatal(err)
	}
	cash150, _ := fixed.CashFromInt(150)
	resAuto, err := Run(sAutoCover, &scriptedStrat{
		name: "p1_5_autocover",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() == d0 {
				return []execution.OrderRequest{
					{ClientOrderID: "sh", Symbol: "EXP", Market: instrument.MarketUS, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q(1), LocateID: "NSDS-EXP", Date: d0},
				}, nil
			}
			return nil, nil
		},
	}, RunConfig{
		Mode: execution.ModeBacktest, InitialCash: cash150, Costs: usCosts, FillDelayBars: 1,
		AllowShort: true, ShortCollateralBps: fixed.NewBps(10_500), ShortMaturityDays: 1,
	})
	if err != nil {
		t.Fatalf("expired short auto-cover insolvency must not crash engine.Run: %v", err)
	}
	if err := resAuto.FinalLedger.VerifyConservation(resAuto.Marks); err != nil {
		t.Fatalf("conservation failed after rejected insolvent auto-cover: %v", err)
	}
}

func TestR2_07_AllocatorHaltedDropsReduceOnlyWithoutPositionAndClampsToAvail(t *testing.T) {
	d0 := timeline.MakeDate(2026, time.January, 5)
	d1 := timeline.MakeDate(2026, time.January, 6)
	d2 := timeline.MakeDate(2026, time.January, 7)
	d3 := timeline.MakeDate(2026, time.January, 8)
	q := func(n int64) fixed.Qty {
		v, err := fixed.QtyFromInt(n)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	p := func(n int64) fixed.Price {
		v, err := fixed.PriceFromInt(n)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	mkBar := func(sym string, d timeline.Date, px int64, seq uint64) timeline.Fact {
		av := timeline.NewAvailableTs(d.KSTMarketCloseMicros())
		return timeline.Fact{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(av.Micros()), Available: av},
			Seq:    seq,
			Symbol: sym,
			Kind:   timeline.FactBar,
			Payload: pit.MarketBar{
				Date: d, Symbol: sym, Market: instrument.MarketUS,
				RawOpen: p(px), RawHigh: p(px), RawLow: p(px), RawClose: p(px), PrevClose: p(px),
				Volume: q(100_000), VerifiedRaw: true,
			},
		}
	}
	stream, err := timeline.NewStream([]timeline.Fact{
		mkBar("AAA", d0, 100, 1),
		mkBar("BBB", d0, 100, 2),
		mkBar("AAA", d1, 100, 3),
		mkBar("BBB", d1, 100, 4),
		mkBar("AAA", d2, 50, 5),
		mkBar("BBB", d2, 100, 6),
		mkBar("AAA", d3, 50, 7),
		mkBar("BBB", d3, 100, 8),
	})
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(1000)
	strat := &scriptedStrat{
		name: "s1",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() == d0 {
				return []execution.OrderRequest{{
					ClientOrderID: "open-a", Symbol: "AAA", Market: instrument.MarketUS,
					Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q(5), Date: d0,
				}}, nil
			}
			if ctx.Date() == d2 {
				return []execution.OrderRequest{
					{ClientOrderID: "ro-buy-ghost", Symbol: "BBB", Market: instrument.MarketUS, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q(10), ReduceOnly: true, Date: d2},
					{ClientOrderID: "ro-sell-over", Symbol: "AAA", Market: instrument.MarketUS, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q(20), ReduceOnly: true, Date: d2},
				}, nil
			}
			return nil, nil
		},
	}
	alloc, err := NewMultiStrategyAllocator(AllocatorConfig{
		Name:           "r2_07_halt_reduce_only",
		MaxDrawdownBps: fixed.NewBps(1000),
		Sleeves: []SleeveSpec{{
			Name:      "s1",
			WeightBps: fixed.NewBps(5000),
			Factory:   func() Strategy { return strat },
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := Run(stream, alloc, RunConfig{
		Mode: execution.ModeBacktest, InitialCash: initCash,
		Costs: instrument.CostSchedule{Market: instrument.MarketUS, BuyFeeBps: fixed.NewBps(1), Explicit: true}, FillDelayBars: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !alloc.Halted() {
		t.Fatalf("expected allocator halted after drawdown")
	}
	for _, dec := range res.Decisions {
		for _, ord := range dec.Orders {
			if ord.Symbol == "BBB" {
				t.Fatalf("halted allocator must drop ReduceOnly Buy with zero short position: %+v", ord)
			}
			if ord.Symbol == "AAA" && ord.Side == ledger.SideSell && ord.Qty.Ticks() > 5*fixed.Scale {
				t.Fatalf("allocator must clamp ReduceOnly Sell to available long qty (5): got %d", ord.Qty.Ticks())
			}
		}
	}
	if res.FinalLedger.Positions["BBB"] != nil {
		t.Fatalf("unexpected BBB position opened by ghost ReduceOnly Buy")
	}
}
