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

type heldRightCase struct {
	soldShares int64
	later      [][2]int64
	exercise   bool
}

func rightAction(kind ledger.CorpActionKind) ledger.CorpAction {
	return ledger.CorpAction{
		Symbol: "AAPL", Market: instrument.MarketUS, Kind: kind, Num: 1, Den: 1,
		CashPerShare: mustPxTest(80), EntitlementSymbol: "AAPL.RT",
	}
}

func dailyQuote(bid, ask int64) pit.QuoteL1 {
	q := pit.QuoteL1{Symbol: "AAPL", Market: instrument.MarketUS}
	if bid > 0 {
		q.BidPrice, q.BidQty = mustPxTest(bid), mustQtyTest(50)
	}
	if ask > 0 {
		q.AskPrice, q.AskQty = mustPxTest(ask), mustQtyTest(50)
	}
	return q
}

func oneFactPerSession(t *testing.T, payloads []any) *timeline.Stream {
	t.Helper()
	facts := make([]timeline.Fact, 0, len(payloads))
	date := timeline.MakeDate(2024, time.January, 2)
	for _, payload := range payloads {
		for !instrument.IsNYSETradingDay(date) {
			date = date.AddDays(1)
		}
		f := timeline.Fact{Seq: uint64(len(facts) + 1), Symbol: "AAPL"}
		switch p := payload.(type) {
		case pit.QuoteL1:
			f.Kind, f.Payload = timeline.FactQuoteL1, p
		case ledger.CorpAction:
			p.Date = date
			f.Kind, f.Payload = timeline.FactCorpAction, p
		}
		open := date.USMarketOpenMicros()
		f.TS = timeline.Timestamps{Event: timeline.NewEventTs(open), Available: timeline.NewAvailableTs(open)}
		facts = append(facts, f)
		date = date.AddDays(1)
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

func judgeHeldRight(t *testing.T, tc heldRightCase) (*engine.RunResult, Proposition) {
	t.Helper()
	payloads := []any{dailyQuote(99, 100), dailyQuote(99, 100), rightAction(ledger.CorpRightsEntitlement), dailyQuote(99, 100)}
	for _, q := range tc.later {
		payloads = append(payloads, dailyQuote(q[0], q[1]))
	}
	if tc.exercise {
		payloads = append(payloads, rightAction(ledger.CorpRightsExercise))
	}
	stream := oneFactPerSession(t, payloads)
	cash, err := fixed.CashFromInt(2_000)
	if err != nil {
		t.Fatal(err)
	}
	step := -1
	res, err := engine.Run(stream, &funcTestStrat{name: "keep_the_right", fn: func(*engine.CausalContext) ([]execution.OrderRequest, error) {
		step++
		switch step {
		case 0:
			return []execution.OrderRequest{{ClientOrderID: "buy", Symbol: "AAPL", Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: mustQtyTest(10)}}, nil
		case 2:
			return []execution.OrderRequest{{ClientOrderID: "sell", Symbol: "AAPL", Side: ledger.SideSell, Type: execution.OrderMarket, Qty: mustQtyTest(tc.soldShares), LocateID: "locate"}}, nil
		}
		return nil, nil
	}}, engine.RunConfig{
		Mode: execution.ModeBacktest, InitialCash: cash, FillDelayBars: 1, AllowShort: true,
		Costs: instrument.DefaultKRXSchedule(instrument.MarketUS),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Fills) != 2 {
		t.Fatalf("setup: %d fills, want the buy and the sale", len(res.Fills))
	}
	return res, judgeRealFillsAndFreshMarks(res, terminalWindowOf(stream))
}

func TestAskOnlyQuoteAfterAWideQuoteDoesNotLiftEquity(t *testing.T) {
	for name, exercise := range map[string]bool{"right kept": false, "right exercised": true} {
		t.Run(name, func(t *testing.T) {
			res, p2 := judgeHeldRight(t, heldRightCase{soldShares: 10, later: [][2]int64{{99, 1901}, {0, 1901}}, exercise: exercise})
			if !p2.Passed {
				t.Fatalf("P2 refused with %q %q, want the last bid to be fresh", p2.Summary, p2.Counterexample)
			}
			if final := res.EquityCurve[len(res.EquityCurve)-1].Equity; final.Ticks() > 2_190*fixed.Scale {
				t.Fatalf("final equity %s, want at most 2,000 and the 190 the right is worth at the bid of 99", fixed.FormatDecimal(final.Ticks()))
			}
		})
	}
}

func TestMarkOfARightIsAsOldAsTheBidOfItsUnderlying(t *testing.T) {
	daily := func(bid, ask int64) [][2]int64 {
		out := make([][2]int64, engine.MaxMissingBarSessions+1)
		for i := range out {
			out[i] = [2]int64{bid, ask}
		}
		return out
	}
	for name, tc := range map[string]struct {
		soldShares int64
		later      [][2]int64
		wantOldBid bool
	}{
		"flat, asks only":  {10, daily(0, 100), true},
		"short, asks only": {20, daily(0, 100), true},
		"short, both":      {20, daily(99, 100), false},
		"flat, bids only":  {10, daily(99, 0), false},
	} {
		t.Run(name, func(t *testing.T) {
			_, p2 := judgeHeldRight(t, heldRightCase{soldShares: tc.soldShares, later: tc.later})
			if oldBid := strings.Contains(p2.Counterexample, "sessions_since_last_bar"); oldBid != tc.wantOldBid {
				t.Fatalf("P2 passed=%t %q %q, want stale bid=%t", p2.Passed, p2.Summary, p2.Counterexample, tc.wantOldBid)
			}
		})
	}
}
