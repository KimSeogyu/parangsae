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

func usDailyBarFact(t *testing.T, date timeline.Date) timeline.Fact {
	t.Helper()
	px := mustPrice(100)
	vol, err := fixed.QtyFromInt(1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	at := date.USMarketCloseMicros()
	return timeline.Fact{
		TS:     timeline.Timestamps{Event: timeline.NewEventTs(at), Available: timeline.NewAvailableTs(at)},
		Symbol: "AAPL",
		Kind:   timeline.FactBar,
		Payload: pit.MarketBar{
			Date: date, Symbol: "AAPL", Market: instrument.MarketUS,
			RawOpen: px, RawHigh: px, RawLow: px, RawClose: px, PrevClose: px,
			Volume: vol, VerifiedRaw: true,
		},
	}
}

func TestUSSaleSettlesOnTheCycleInForceOnItsTradeDate(t *testing.T) {
	cases := []struct {
		name  string
		trade timeline.Date
		want  timeline.Date
	}{
		{"three days in 2016", timeline.MakeDate(2016, time.March, 8), timeline.MakeDate(2016, time.March, 11)},
		{"last three-day trade", timeline.MakeDate(2017, time.September, 1), timeline.MakeDate(2017, time.September, 7)},
		{"first two-day trade", timeline.MakeDate(2017, time.September, 5), timeline.MakeDate(2017, time.September, 7)},
		{"last two-day trade", timeline.MakeDate(2024, time.May, 24), timeline.MakeDate(2024, time.May, 29)},
		{"first one-day trade", timeline.MakeDate(2024, time.May, 28), timeline.MakeDate(2024, time.May, 29)},
	}
	initCash, err := fixed.CashFromInt(100_000)
	if err != nil {
		t.Fatal(err)
	}
	qty, err := fixed.QtyFromInt(10)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buyDecision := instrument.AddNYSETradingDays(tc.trade, -2)
			sellDecision := instrument.AddNYSETradingDays(tc.trade, -1)
			stream := mustStream(t, []timeline.Fact{
				usDailyBarFact(t, buyDecision),
				usDailyBarFact(t, sellDecision),
				usDailyBarFact(t, tc.trade),
			})
			strat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
				switch ctx.Date() {
				case buyDecision:
					return []execution.OrderRequest{{ClientOrderID: "buy", Symbol: "AAPL", Market: instrument.MarketUS, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qty}}, nil
				case sellDecision:
					return []execution.OrderRequest{{ClientOrderID: "sell", Symbol: "AAPL", Market: instrument.MarketUS, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: qty}}, nil
				}
				return nil, nil
			}}
			res, err := Run(stream, strat, RunConfig{
				Mode:          execution.ModeBacktest,
				InitialCash:   initCash,
				Costs:         instrument.CostSchedule{Explicit: true, Market: instrument.MarketUS, SlippageBps: fixed.NewBps(5)},
				FillDelayBars: 1,
			})
			if err != nil || res.ConservationErr != nil {
				t.Fatalf("run err=%v conservation=%v", err, res.ConservationErr)
			}
			if len(res.Fills) != 2 {
				t.Fatalf("want a buy and a sell fill, got %+v rejects=%+v", res.Fills, res.RejectedOrders)
			}
			sell := res.Fills[1]
			if sell.Date != tc.trade || sell.SettleDate != tc.want {
				t.Fatalf("sale traded %s settles %s, want trade %s settling %s", sell.Date.ISO(), sell.SettleDate.ISO(), tc.trade.ISO(), tc.want.ISO())
			}
		})
	}
}
