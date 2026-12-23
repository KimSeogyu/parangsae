package engine

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestSpinOffKeepsEquityUntilTheChildTrades(t *testing.T) {
	const parent, child = "005930", "00593S"
	const kospi = instrument.MarketKRXKOSPI
	buyDecision := timeline.MakeDate(2024, time.March, 5)
	buyFill := timeline.MakeDate(2024, time.March, 6)
	spinOff := timeline.MakeDate(2024, time.March, 7)
	waiting := timeline.MakeDate(2024, time.March, 8)
	childListed := timeline.MakeDate(2024, time.March, 11)
	qty, err := fixed.QtyFromInt(100)
	if err != nil {
		t.Fatal(err)
	}
	initCash, err := fixed.CashFromInt(10_000_000)
	if err != nil {
		t.Fatal(err)
	}
	flat := func(seq uint64, d timeline.Date, sym string, px int64) timeline.Fact {
		return mkTestKRXBarFact(seq, d, sym, kospi, px, px, px, px, px)
	}
	for _, accounting := range []ledger.LotAccounting{ledger.AccountingFIFO, ledger.AccountingAvgCost} {
		for _, closeBeforeSpinOff := range []int64{50_000, 4_000} {
			stream := mustStream(t, []timeline.Fact{
				flat(1, buyDecision, parent, 10_000),
				mkTestKRXBarFact(2, buyFill, parent, kospi, 10_000, max(10_000, closeBeforeSpinOff), min(10_000, closeBeforeSpinOff), closeBeforeSpinOff, 10_000),
				{
					TS:     timeline.Timestamps{Event: timeline.NewEventTs(spinOff.KSTMarketOpenMicros()), Available: timeline.NewAvailableTs(spinOff.KSTMarketOpenMicros())},
					Seq:    3,
					Symbol: parent,
					Kind:   timeline.FactCorpAction,
					Payload: ledger.CorpAction{
						Date: spinOff, Symbol: parent, Market: kospi, Kind: ledger.CorpSpinOff,
						Num: 2, Den: 5, EntitlementSymbol: child,
					},
				},
				flat(4, spinOff, parent, closeBeforeSpinOff),
				flat(5, waiting, parent, closeBeforeSpinOff),
				flat(6, childListed, parent, closeBeforeSpinOff),
				flat(7, childListed, child, closeBeforeSpinOff),
			})
			res, err := Run(stream, &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
				if ctx.Date() == buyDecision {
					return []execution.OrderRequest{{ClientOrderID: "buy", Symbol: parent, Market: kospi, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qty}}, nil
				}
				return nil, nil
			}}, RunConfig{
				Mode:          execution.ModeBacktest,
				InitialCash:   initCash,
				Costs:         instrument.DefaultKRXSchedule(kospi),
				FillDelayBars: 1,
				Accounting:    accounting,
			})
			if err != nil || res.ConservationErr != nil {
				t.Fatalf("run err=%v conservation=%v", err, res.ConservationErr)
			}
			if held := res.FinalLedger.Positions[child]; held == nil || held.Qty.Ticks() != 40*fixed.Scale {
				t.Fatalf("child position = %+v, want 40 shares", held)
			}
			var before fixed.Cash
			for _, pt := range res.EquityCurve {
				if pt.Date == buyFill {
					before = pt.Equity
					continue
				}
				if pt.Date.After(buyFill) && pt.Equity != before {
					t.Fatalf("accounting %v close %d: equity on %s = %d, want %d as before the spin-off", accounting, closeBeforeSpinOff, pt.Date.ISO(), pt.Equity.Ticks(), before.Ticks())
				}
			}
		}
	}
}
