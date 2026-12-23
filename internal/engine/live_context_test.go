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

func TestLiveFeedStateParityWithEngineRun(t *testing.T) {
	d1 := timeline.MakeDate(2026, time.April, 1)
	d2 := timeline.MakeDate(2026, time.April, 2)
	av1 := timeline.NewAvailableTs(d1.KSTMarketCloseMicros())
	av2 := timeline.NewAvailableTs(d2.KSTMarketCloseMicros())
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }

	facts := []timeline.Fact{
		{
			TS: timeline.Timestamps{Event: timeline.NewEventTs(av1.Micros()), Available: av1}, Seq: 1, Symbol: "005930", Kind: timeline.FactBar,
			Payload: pit.MarketBar{Date: d1, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: p(70_000), RawHigh: p(71_000), RawLow: p(69_500), RawClose: p(70_500), PrevClose: p(70_000), Volume: q(100_000), VerifiedRaw: true},
		},
		{
			TS: timeline.Timestamps{Event: timeline.NewEventTs(av1.Micros()), Available: av1}, Seq: 2, Symbol: "", Kind: timeline.FactSeries,
			Payload: pit.SeriesRecord{Date: d1, Series: "VKOSPI", Symbol: "", Unit: pit.UnitIndex, Value: 1800, ScaleExp: -2, RevisionID: "eod", AvailableTs: av1},
		},
		{
			TS: timeline.Timestamps{Event: timeline.NewEventTs(av2.Micros()), Available: av2}, Seq: 3, Symbol: "005930", Kind: timeline.FactBar,
			Payload: pit.MarketBar{Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: p(70_500), RawHigh: p(72_000), RawLow: p(70_000), RawClose: p(71_500), PrevClose: p(70_500), Volume: q(100_000), VerifiedRaw: true},
		},
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	mkStrat := func() Strategy {
		return &funcStrat{
			name: "parity_strat",
			fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
				if v, ok := ctx.LatestSeries("VKOSPI", ""); ok && v.Value > 0 && ctx.Date() == d1 {
					return []execution.OrderRequest{{
						ClientOrderID: "buy-1", Symbol: "005930", Market: instrument.MarketKRXKOSPI,
						Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q(10),
					}}, nil
				}
				return nil, nil
			},
		}
	}
	initCash, _ := fixed.CashFromInt(10_000_000)
	res, err := Run(stream, mkStrat(), RunConfig{
		Mode: execution.ModeBacktest, InitialCash: initCash,
		Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	feed := NewLiveFeedState()
	for _, f := range facts[:2] {
		if err := feed.IngestFact(f); err != nil {
			t.Fatal(err)
		}
	}
	liveOrders, err := feed.InvokeStrategy(InvokeRequest{
		Strategy:  mkStrat(),
		Ledger:    ledger.New(initCash, ledger.AccountingFIFO),
		Decision:  timeline.NewDecisionTime(av1.Micros()),
		Date:      d1,
		StepFacts: stream.CausalSlice(timeline.NewDecisionTime(av1.Micros())),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Decisions) != 1 || len(liveOrders) != len(res.Decisions[0].Orders) || liveOrders[0].ClientOrderID != res.Decisions[0].Orders[0].ClientOrderID || liveOrders[0].Qty != res.Decisions[0].Orders[0].Qty {
		t.Fatalf("backtest/live parity mismatch: bt=%+v live=%+v", res.Decisions, liveOrders)
	}
	badPtr := timeline.Fact{
		TS: timeline.Timestamps{Event: timeline.NewEventTs(av1.Micros()), Available: av1}, Seq: 9, Symbol: "005930", Kind: timeline.FactFundamental,
		Payload: &pit.FundamentalRecord{Symbol: "005930"},
	}
	if err := feed.IngestFact(badPtr); err == nil {
		t.Fatalf("expected error on pointer fundamental payload")
	}
}
