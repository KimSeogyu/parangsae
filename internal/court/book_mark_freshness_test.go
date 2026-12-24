package court

import (
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func judgeHeldThroughQuotes(t *testing.T, side ledger.Side, tradedSessions, laterSessions int, bid, ask int64) (*engine.RunResult, Proposition) {
	t.Helper()
	var facts []timeline.Fact
	date := timeline.MakeDate(2024, time.January, 2)
	for len(facts) < tradedSessions+laterSessions {
		if !instrument.IsNYSETradingDay(date) {
			date = date.AddDays(1)
			continue
		}
		q := pit.QuoteL1{Symbol: "AAPL", Market: instrument.MarketUS, TimestampUs: date.USMarketOpenMicros()}
		sessionBid, sessionAsk := int64(99), int64(100)
		if len(facts) >= tradedSessions {
			sessionBid, sessionAsk = bid, ask
		}
		if sessionBid > 0 {
			q.BidPrice, q.BidQty = mustPxTest(sessionBid), mustQtyTest(50)
		}
		if sessionAsk > 0 {
			q.AskPrice, q.AskQty = mustPxTest(sessionAsk), mustQtyTest(50)
		}
		facts = append(facts, timeline.Fact{
			TS:  timeline.Timestamps{Event: timeline.NewEventTs(q.TimestampUs), Available: timeline.NewAvailableTs(q.TimestampUs)},
			Seq: uint64(len(facts) + 1), Symbol: "AAPL", Kind: timeline.FactQuoteL1, Payload: q,
		})
		date = date.AddDays(1)
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	cash, err := fixed.CashFromInt(2_000)
	if err != nil {
		t.Fatal(err)
	}
	opened := false
	res, err := engine.Run(stream, &funcTestStrat{name: "open_and_hold", fn: func(*engine.CausalContext) ([]execution.OrderRequest, error) {
		if opened {
			return nil, nil
		}
		opened = true
		return []execution.OrderRequest{{ClientOrderID: "open", Symbol: "AAPL", Side: side, Type: execution.OrderMarket, Qty: mustQtyTest(10), LocateID: "locate"}}, nil
	}}, engine.RunConfig{
		Mode: execution.ModeBacktest, InitialCash: cash, FillDelayBars: 1, AllowShort: true,
		Costs: instrument.DefaultKRXSchedule(instrument.MarketUS),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Fills) != 1 {
		t.Fatalf("setup: %d fills, want the opening fill", len(res.Fills))
	}
	return res, judgeRealFillsAndFreshMarks(res, terminalWindowOf(stream))
}

func TestOnlyQuotesThatMarkTheHoldingKeepItsMarkFresh(t *testing.T) {
	limit := engine.MaxMissingBarSessions
	for name, tc := range map[string]struct {
		side     ledger.Side
		sessions int
		bid, ask int64
		fresh    bool
	}{
		"long, both sides":                 {ledger.SideBuy, limit + 1, 99, 100, true},
		"long, bids only":                  {ledger.SideBuy, limit + 1, 99, 0, true},
		"long, asks only up to the limit":  {ledger.SideBuy, limit, 0, 3_000, true},
		"long, asks only over the limit":   {ledger.SideBuy, limit + 1, 0, 3_000, false},
		"short, asks only":                 {ledger.SideSell, limit + 1, 0, 100, true},
		"short, bids only up to the limit": {ledger.SideSell, limit, 1, 0, true},
		"short, bids only over the limit":  {ledger.SideSell, limit + 1, 1, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			res, p2 := judgeHeldThroughQuotes(t, tc.side, 3, tc.sessions, tc.bid, tc.ask)
			if p2.Passed != tc.fresh || (!tc.fresh && !strings.Contains(p2.Summary, "stale terminal mark")) {
				t.Fatalf("P2 passed=%t summary=%q counterexample=%q, want fresh=%t", p2.Passed, p2.Summary, p2.Counterexample, tc.fresh)
			}
			if final := res.EquityCurve[len(res.EquityCurve)-1].Equity; final.Ticks() > 2_000*fixed.Scale {
				t.Fatalf("final equity %s, want no gain from quotes that never rose", fixed.FormatDecimal(final.Ticks()))
			}
		})
	}
}
