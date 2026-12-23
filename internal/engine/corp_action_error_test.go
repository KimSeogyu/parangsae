package engine

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestCorpActionErrorNamesSymbolAndDate(t *testing.T) {
	d0 := timeline.MakeDate(2024, time.January, 4)
	d1 := timeline.MakeDate(2024, time.January, 5)
	d2 := timeline.MakeDate(2024, time.January, 8)
	kospi := instrument.MarketKRXKOSPI
	split := timeline.Fact{
		Kind: timeline.FactCorpAction, Symbol: "085370",
		TS:      timeline.Timestamps{Event: timeline.NewEventTs(d2.KSTMarketOpenMicros()), Available: timeline.NewAvailableTs(d2.KSTMarketOpenMicros())},
		Payload: ledger.CorpAction{Date: d2, Symbol: "085370", Market: kospi, Kind: ledger.CorpSplit, Num: 21920751, Den: 25871704},
	}
	stream := mustStream(t, []timeline.Fact{
		wp7Bar(t, d0, "085370", kospi, 10_000, 10_000, 10_000, 10_000, 10_000, 1_000_000),
		wp7Bar(t, d1, "085370", kospi, 10_000, 10_000, 10_000, 10_000, 10_000, 1_000_000),
		split,
		wp7Bar(t, d2, "085370", kospi, 11_800, 11_800, 11_800, 11_800, 11_800, 1_000_000),
	})
	initCash, _ := fixed.CashFromInt(1_000_000)
	_, err := Run(stream, &scriptedStrat{
		name: "hold_through_fractional_split",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() != d0 {
				return nil, nil
			}
			return []execution.OrderRequest{{ClientOrderID: "buy", Symbol: "085370", Market: kospi, Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: execution.TIFDay, Qty: wp7Q(t, 40), Date: d0}}, nil
		},
	}, RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: instrument.CostSchedule{Explicit: true, Market: kospi, BuyFeeBps: fixed.NewBps(1), SellFeeBps: fixed.NewBps(1)}, FillDelayBars: 1})
	if !errors.Is(err, ledger.ErrInvalidAction) {
		t.Fatalf("a fractional SPLIT without cash in lieu on a held position must fail with ErrInvalidAction, got %v", err)
	}
	if !strings.Contains(err.Error(), "085370 2024-01-08") {
		t.Fatalf("corporate action error must name the symbol and effective date, got %v", err)
	}
}
