package engine

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestBlackboxEngineShortAndSpecialCACounterexamples(t *testing.T) {
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	mkTS := func(us timeline.UtcMicros) timeline.Timestamps {
		return timeline.Timestamps{
			Event:     timeline.NewEventTs(us),
			Available: timeline.NewAvailableTs(us),
			Received:  timeline.NewReceivedTs(us),
		}
	}

	d0 := timeline.MakeDate(2026, time.June, 1)
	d1 := timeline.MakeDate(2026, time.June, 2)
	d2 := timeline.MakeDate(2026, time.June, 3)
	d3 := timeline.MakeDate(2026, time.June, 4)
	d4 := timeline.MakeDate(2026, time.June, 15)

	facts := []timeline.Fact{
		{
			Kind: timeline.FactBar, Symbol: "005930", TS: mkTS(d0.KSTMarketCloseMicros()),
			Payload: pit.MarketBar{Symbol: "005930", Market: instrument.MarketKRXKOSPI, Date: d0, RawOpen: p(50_000), RawHigh: p(51_000), RawLow: p(49_000), RawClose: p(50_000), PrevClose: p(50_000), Volume: q(1_000_000), VerifiedRaw: true},
		},
		{
			Kind: timeline.FactBar, Symbol: "005930", TS: mkTS(d1.KSTMarketCloseMicros()),
			Payload: pit.MarketBar{Symbol: "005930", Market: instrument.MarketKRXKOSPI, Date: d1, RawOpen: p(50_000), RawHigh: p(51_000), RawLow: p(47_500), RawClose: p(48_000), PrevClose: p(50_000), Volume: q(1_000_000), VerifiedRaw: true},
		},
		{
			Kind: timeline.FactBar, Symbol: "005930", TS: mkTS(d2.KSTMarketCloseMicros()),
			Payload: pit.MarketBar{Symbol: "005930", Market: instrument.MarketKRXKOSPI, Date: d2, RawOpen: p(49_000), RawHigh: p(52_000), RawLow: p(49_000), RawClose: p(51_000), PrevClose: p(49_000), Volume: q(1_000_000), VerifiedRaw: true},
		},
		{
			Kind: timeline.FactBar, Symbol: "005930", TS: mkTS(d3.KSTMarketCloseMicros()),
			Payload: pit.MarketBar{Symbol: "005930", Market: instrument.MarketKRXKOSPI, Date: d3, RawOpen: p(51_000), RawHigh: p(51_000), RawLow: p(51_000), RawClose: p(51_000), PrevClose: p(51_000), Volume: q(1_000_000), IsVITriggered: true, VerifiedRaw: true},
		},
		{
			Kind: timeline.FactBar, Symbol: "005930", TS: mkTS(d4.KSTMarketCloseMicros()),
			Payload: pit.MarketBar{Symbol: "005930", Market: instrument.MarketKRXKOSPI, Date: d4, RawOpen: p(50_000), RawHigh: p(51_000), RawLow: p(49_000), RawClose: p(50_000), PrevClose: p(51_000), Volume: q(1_000_000), VerifiedRaw: true},
		},
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(5_000_000)
	res, err := Run(stream, &scriptedStrat{
		name: "bb_short_uptick_moc_vi",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() == d0 {
				return []execution.OrderRequest{
					{ClientOrderID: "moc-down", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, TIF: execution.TIFMOC, Qty: q(5), LocateID: "NSDS-1", Date: d0},
					{ClientOrderID: "mkt-flat", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, TIF: execution.TIFDay, Qty: q(5), LocateID: "NSDS-1", Date: d0},
				}, nil
			}
			return nil, nil
		},
	}, RunConfig{
		Mode: execution.ModeBacktest, InitialCash: initCash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		FillDelayBars: 1, AllowShort: true, ShortCollateralBps: fixed.NewBps(10_500), ShortMaturityDays: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := res.FinalLedger.VerifyConservation(res.Marks); err != nil {
		t.Fatal(err)
	}
	rej := make(map[string]string)
	for _, r := range res.RejectedOrders {
		rej[r.ClientOrderID] = r.Reason
	}
	if rej["moc-down"] != "uptick_rule_violation" {
		t.Fatalf("expected TIFMOC short with RawClose<PrevClose rejected as uptick_rule_violation, got %q (%+v)", rej["moc-down"], res.RejectedOrders)
	}
	if len(res.Fills) != 2 {
		t.Fatalf("expected 2 fills (open at flat RawOpen=PrevClose despite slippage, auto-cover on d4 after d3 VI halt), got %+v", res.Fills)
	}
	if res.Fills[1].Date != d4 {
		t.Fatalf("expected expired short auto-cover delayed past d3 VI halt to d4, got %s", res.Fills[1].Date.ISO())
	}
}

func TestBlackboxAllocatorMaliciousBypassDefense(t *testing.T) {
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	mkTS := func(d timeline.Date) timeline.Timestamps {
		av := d.KSTMarketCloseMicros()
		return timeline.Timestamps{Event: timeline.NewEventTs(av), Available: timeline.NewAvailableTs(av), Received: timeline.NewReceivedTs(av)}
	}
	d0 := timeline.MakeDate(2026, time.June, 1)
	d1 := timeline.MakeDate(2026, time.June, 2)
	d2 := timeline.MakeDate(2026, time.June, 3)
	d3 := timeline.MakeDate(2026, time.June, 4)

	stream, err := timeline.NewStream([]timeline.Fact{
		{Kind: timeline.FactBar, Symbol: "005930", TS: mkTS(d0), Payload: pit.MarketBar{Symbol: "005930", Market: instrument.MarketKRXKOSPI, Date: d0, RawOpen: p(100_000), RawHigh: p(101_000), RawLow: p(99_000), RawClose: p(100_000), PrevClose: p(100_000), Volume: q(1_000_000), VerifiedRaw: true}},
		{Kind: timeline.FactBar, Symbol: "005930", TS: mkTS(d1), Payload: pit.MarketBar{Symbol: "005930", Market: instrument.MarketKRXKOSPI, Date: d1, RawOpen: p(100_000), RawHigh: p(101_000), RawLow: p(99_000), RawClose: p(100_000), PrevClose: p(100_000), Volume: q(1_000_000), VerifiedRaw: true}},
		{Kind: timeline.FactBar, Symbol: "005930", TS: mkTS(d2), Payload: pit.MarketBar{Symbol: "005930", Market: instrument.MarketKRXKOSPI, Date: d2, RawOpen: p(120_000), RawHigh: p(121_000), RawLow: p(119_000), RawClose: p(120_000), PrevClose: p(100_000), Volume: q(1_000_000), VerifiedRaw: true}},
		{Kind: timeline.FactBar, Symbol: "005930", TS: mkTS(d3), Payload: pit.MarketBar{Symbol: "005930", Market: instrument.MarketKRXKOSPI, Date: d3, RawOpen: p(120_000), RawHigh: p(121_000), RawLow: p(119_000), RawClose: p(120_000), PrevClose: p(120_000), Volume: q(1_000_000), VerifiedRaw: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	factory, err := AllocatorFactory(AllocatorConfig{
		Name:           "bb_alloc",
		MaxDrawdownBps: fixed.NewBps(500),
		Sleeves: []SleeveSpec{
			{
				Name:      "s1",
				WeightBps: fixed.NewBps(3000),
				Factory: func() Strategy {
					return &scriptedStrat{name: "s1", fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
						switch ctx.Date() {
						case d0:
							return []execution.OrderRequest{
								{ClientOrderID: "huge-short", Symbol: "005930", Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q(50), LocateID: "NSDS-1", Date: d0},
								{ClientOrderID: "unpriced-stop", Symbol: "UNKNOWN", Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q(10), Date: d0},
							}, nil
						case d2:
							return []execution.OrderRequest{
								{ClientOrderID: "flip-attack", Symbol: "005930", Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q(100), Date: d2},
								{ClientOrderID: "safe-cover", Symbol: "005930", Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: ctx.ShortPositionQty("005930"), ReduceOnly: true, Date: d2},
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
		Mode: execution.ModeBacktest, InitialCash: initCash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		FillDelayBars: 1, AllowShort: true, ShortCollateralBps: fixed.NewBps(10_500), ShortMaturityDays: 90,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := res.FinalLedger.VerifyConservation(res.Marks); err != nil {
		t.Fatal(err)
	}
	if len(res.Decisions[0].Orders) != 1 || res.Decisions[0].Orders[0].ClientOrderID != "s1:huge-short" || res.Decisions[0].Orders[0].Qty != q(3) {
		t.Fatalf("expected huge short capped to qty=3 (30%% of 1M @ 100k) and unpriced order dropped, got %+v", res.Decisions[0].Orders)
	}
	if len(res.Decisions[1].Orders) != 1 || res.Decisions[1].Orders[0].ClientOrderID != "s1:safe-cover" {
		t.Fatalf("expected flip-attack blocked under drawdown halt while safe-cover allowed, got %+v", res.Decisions[1].Orders)
	}
}
