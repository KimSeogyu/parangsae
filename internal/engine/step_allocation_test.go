package engine

import (
	"fmt"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestBarOnlyStepsDoNotAllocatePerSymbolMarkState(t *testing.T) {
	const days, symbols = 200, 200
	facts := make([]timeline.Fact, 0, days*symbols)
	date := timeline.MakeDate(2015, time.January, 2)
	for range days {
		for s := range symbols {
			facts = append(facts, mkTestKRXBarFact(uint64(len(facts)+1), date, fmt.Sprintf("%06d", s+1), instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000))
		}
		date = instrument.AddKRXTradingDays(date, 1)
	}
	stream := mustStream(t, facts)
	initCash, err := fixed.CashFromInt(1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	cfg := RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1}
	idle := &funcStrat{fn: func(*CausalContext) ([]execution.OrderRequest, error) { return nil, nil }}
	allocs := testing.AllocsPerRun(3, func() {
		if _, err := Run(stream, idle, cfg); err != nil {
			t.Fatal(err)
		}
	})
	if perStep := allocs / days; perStep >= 3 {
		t.Fatalf("a run over bars without quotes makes %.1f allocations per step, want fewer than 3", perStep)
	}
}

func TestVerifiedBarCloseOutranksTheQuoteOfTheSameStep(t *testing.T) {
	const kospi = instrument.MarketKRXKOSPI
	date := timeline.MakeDate(2024, time.March, 5)
	unit, err := fixed.QtyFromInt(1)
	if err != nil {
		t.Fatal(err)
	}
	quote := func(seq uint64, sym string) timeline.Fact {
		at := date.KSTMarketCloseMicros()
		return timeline.Fact{
			TS: timeline.Timestamps{Event: timeline.NewEventTs(at), Available: timeline.NewAvailableTs(at)}, Seq: seq, Symbol: sym, Kind: timeline.FactQuoteL1,
			Payload: pit.QuoteL1{Symbol: sym, Market: kospi, TimestampUs: at, BidPrice: mustPrice(10_100), AskPrice: mustPrice(10_300), BidQty: unit, AskQty: unit},
		}
	}
	stream := mustStream(t, []timeline.Fact{
		quote(1, "005930"),
		mkTestKRXBarFact(2, date, "005930", kospi, 10_000, 10_000, 10_000, 10_000, 10_000),
		quote(3, "000660"),
	})
	initCash, err := fixed.CashFromInt(1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Run(stream, &funcStrat{fn: func(*CausalContext) ([]execution.OrderRequest, error) { return nil, nil }},
		RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: instrument.DefaultKRXSchedule(kospi), FillDelayBars: 1})
	if err != nil {
		t.Fatal(err)
	}
	if res.Marks["005930"] != mustPrice(10_000) || res.Marks["000660"] != mustPrice(10_200) {
		t.Fatalf("marks = %+v, want the bar close for 005930 and the quote midpoint for 000660", res.Marks)
	}
}
