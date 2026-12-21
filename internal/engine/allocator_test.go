package engine

import (
	"errors"
	"testing"
	"time"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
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
