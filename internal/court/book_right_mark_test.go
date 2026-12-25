package court

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type heldRightCase struct {
	soldShares int64
	later      [][2]int64
	exercise   bool
}

func rightActionPayload(kind timeline.CorpActionKind, entID string) timeline.CorpActionPayload {
	return timeline.CorpActionPayload{
		Kind: kind, Num: 1, Den: 1, CashPerShare: mustInt128(80), EntitlementInstrumentID: entID,
	}
}

func dailyAAPLQuote(bid, ask int64) timeline.QuoteL1Payload {
	var q timeline.QuoteL1Payload
	if bid > 0 {
		q.BidPrice, q.BidQty = mustInt128(bid), mustInt128(50)
	}
	if ask > 0 {
		q.AskPrice, q.AskQty = mustInt128(ask), mustInt128(50)
	}
	return q
}

func judgeHeldRight(t *testing.T, tc heldRightCase) (runtime.RunResult, forward.PropositionSummary) {
	t.Helper()
	reg := testMarketsRegistry(t)
	cal, _ := spec.CalendarByName("NYSE")
	interner := spec.NewMutableInternerFrom(nil)
	id := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "AAPL"}
	k := interner.Intern(id, spec.BoardUS)

	payloads := []any{dailyAAPLQuote(99, 100), dailyAAPLQuote(99, 100), rightActionPayload(timeline.CorpActionRightsEntitlement, "US:equity:AAPL.RT"), dailyAAPLQuote(99, 100)}
	for _, q := range tc.later {
		payloads = append(payloads, dailyAAPLQuote(q[0], q[1]))
	}
	if tc.exercise {
		payloads = append(payloads, rightActionPayload(timeline.CorpActionRightsExercise, "US:equity:AAPL.RT"))
	}
	facts := make([]timeline.Fact, 0, len(payloads))
	date := timeline.MakeDate(2024, time.January, 2)
	for _, payload := range payloads {
		date = cal.NextOrSameTradingDay(date)
		openUs := cal.SessionOpenMicros(date)
		ts := timeline.Timestamps{SourceEvent: openUs, SourceAvailable: openUs, LocalReceived: openUs, IngestSeq: uint64(len(facts) + 1)}
		switch p := payload.(type) {
		case timeline.QuoteL1Payload:
			facts = append(facts, timeline.NewQuoteL1Fact(ts, k, p))
		case timeline.CorpActionPayload:
			facts = append(facts, timeline.NewCorpActionFact(ts, k, p))
		}
		date = date.AddDays(1)
	}
	usRealm := spec.Realm{Env: spec.EnvBacktest, VenueID: spec.VenueIDUS, AccountID: "default"}
	cfg := runtime.RunConfig{
		Mode:              runtime.RunModeSimulatedBacktest,
		Registry:          reg,
		Interner:          interner,
		DefaultRealm:      usRealm,
		DefaultSleeveID:   "default",
		InitialCapital:    map[spec.Realm]map[spec.AssetID]fixed.Int128{usRealm: {spec.AssetUSD: mustInt128(2_000)}},
		ReportingCurrency: spec.AssetUSD,
		BarInterval:       "1d",
		FillDelayBars:     1,
	}
	step := -1
	res, err := runtime.Run(context.Background(), cfg, &sliceFactIterator{facts: facts}, &funcTestStrat{
		name: "keep_the_right",
		fn: func(int64, runtime.PortfolioView) ([]runtime.Intent, error) {
			step++
			switch step {
			case 0:
				return []runtime.Intent{{
					IntentID: "buy", Action: runtime.IntentSubmit, Realm: usRealm, InstrumentID: id,
					Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustInt128(10),
				}}, nil
			case 2:
				return []runtime.Intent{{
					IntentID: "sell", Action: runtime.IntentSubmit, Realm: usRealm, InstrumentID: id,
					Side: spec.SideSell, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustInt128(tc.soldShares), LocateID: "locate",
				}}, nil
			}
			return nil, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.FillCount != 2 {
		t.Fatalf("setup: %d fills, want 2", res.FillCount)
	}
	return res, judgeRealFillsAndFreshMarks(TrackAlpha, cfg, res)
}

func TestAskOnlyQuoteAfterAWideQuoteDoesNotLiftEquity(t *testing.T) {
	for name, tc := range map[string]struct {
		exercise bool
		later    [][2]int64
	}{
		"right kept":      {exercise: false, later: [][2]int64{{0, 1901}}},
		"right exercised": {exercise: true, later: [][2]int64{{99, 1901}, {0, 1901}}},
	} {
		t.Run(name, func(t *testing.T) {
			res, p2 := judgeHeldRight(t, heldRightCase{soldShares: 10, later: tc.later, exercise: tc.exercise})
			if !p2.Passed {
				t.Fatalf("P2 refused with %q %q, want last bid to be fresh", p2.Summary, p2.Counterexample)
			}
			if final := res.EquityCurve[len(res.EquityCurve)-1].Equity; final.Cmp(mustInt128(2_250)) > 0 {
				t.Fatalf("final equity %s > 2250", final.String())
			}
		})
	}
}

func TestMarkOfARightIsAsOldAsTheBidOfItsUnderlying(t *testing.T) {
	const limit = 2
	daily := func(bid, ask int64) [][2]int64 {
		out := make([][2]int64, limit+1)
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
		"flat, asks only": {10, daily(0, 100), true},
		"flat, bids only": {10, daily(99, 0), false},
	} {
		t.Run(name, func(t *testing.T) {
			_, p2 := judgeHeldRight(t, heldRightCase{soldShares: tc.soldShares, later: tc.later})
			if oldBid := strings.Contains(p2.Counterexample, "sessions_since_last_bar"); oldBid != tc.wantOldBid {
				t.Fatalf("P2 passed=%t %q %q, want stale bid=%t", p2.Passed, p2.Summary, p2.Counterexample, tc.wantOldBid)
			}
		})
	}
}
