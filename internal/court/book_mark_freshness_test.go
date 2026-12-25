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

func judgeHeldThroughQuotes(t *testing.T, side spec.Side, tradedSessions, laterSessions int, bid, ask int64) (runtime.RunResult, forward.PropositionSummary) {
	t.Helper()
	reg := testMarketsRegistry(t)
	cal, _ := spec.CalendarByName("KRX")
	interner := spec.NewMutableInternerFrom(nil)
	id := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	k := interner.Intern(id, spec.BoardKOSPI)

	var facts []timeline.Fact
	date := timeline.MakeDate(2024, time.January, 2)
	for len(facts) < tradedSessions+laterSessions {
		if !cal.IsTradingDay(date) {
			date = date.AddDays(1)
			continue
		}
		openUs := cal.SessionOpenMicros(date)
		sessionBid, sessionAsk := int64(99), int64(100)
		if len(facts) >= tradedSessions {
			sessionBid, sessionAsk = bid, ask
		}
		var qp timeline.QuoteL1Payload
		if sessionBid > 0 {
			qp.BidPrice, qp.BidQty = mustInt128(sessionBid), mustInt128(50)
		}
		if sessionAsk > 0 {
			qp.AskPrice, qp.AskQty = mustInt128(sessionAsk), mustInt128(50)
		}
		ts := timeline.Timestamps{SourceEvent: openUs, SourceAvailable: openUs, LocalReceived: openUs, IngestSeq: uint64(len(facts) + 1)}
		facts = append(facts, timeline.NewQuoteL1Fact(ts, k, qp))
		date = date.AddDays(1)
	}
	realm := krxTestRealm()
	opened := false
	cfg := runtime.RunConfig{
		Mode:              runtime.RunModeSimulatedBacktest,
		Registry:          reg,
		Interner:          interner,
		DefaultRealm:      realm,
		DefaultSleeveID:   "default",
		InitialCapital:    map[spec.Realm]map[spec.AssetID]fixed.Int128{realm: {spec.AssetKRW: mustInt128(20_000)}},
		ReportingCurrency: spec.AssetKRW,
		BarInterval:       "1d",
		FillDelayBars:     1,
	}
	res, err := runtime.Run(context.Background(), cfg, &sliceFactIterator{facts: facts}, &funcTestStrat{
		name: "open_and_hold",
		fn: func(int64, runtime.PortfolioView) ([]runtime.Intent, error) {
			if opened {
				return nil, nil
			}
			opened = true
			return []runtime.Intent{{
				IntentID: "open", Action: runtime.IntentSubmit, Realm: realm, InstrumentID: id,
				Side: side, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustInt128(10), LocateID: "locate",
			}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.FillCount != 1 {
		t.Fatalf("setup: %d fills, want 1 (rejects=%v)", res.FillCount, res.RejectReasonCounts)
	}
	return res, judgeRealFillsAndFreshMarks(TrackAlpha, cfg, res)
}

func TestOnlyQuotesThatMarkTheHoldingKeepItsMarkFresh(t *testing.T) {
	const limit = 2
	for name, tc := range map[string]struct {
		side     spec.Side
		sessions int
		bid, ask int64
		fresh    bool
	}{
		"long, both sides":                 {spec.SideBuy, limit + 1, 99, 100, true},
		"long, bids only":                  {spec.SideBuy, limit + 1, 99, 0, true},
		"long, asks only up to the limit":  {spec.SideBuy, limit, 0, 3_000, true},
		"long, asks only over the limit":   {spec.SideBuy, limit + 1, 0, 3_000, false},
		"short, asks only":                 {spec.SideSell, limit + 1, 0, 100, true},
		"short, bids only up to the limit": {spec.SideSell, limit, 1, 0, true},
		"short, bids only over the limit":  {spec.SideSell, limit + 1, 1, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			res, p2 := judgeHeldThroughQuotes(t, tc.side, 3, tc.sessions, tc.bid, tc.ask)
			if p2.Passed != tc.fresh || (!tc.fresh && !strings.Contains(p2.Summary, "stale terminal mark")) {
				t.Fatalf("P2 passed=%t summary=%q counterexample=%q, want fresh=%t", p2.Passed, p2.Summary, p2.Counterexample, tc.fresh)
			}
			if len(res.EquityCurve) > 0 && res.EquityCurve[len(res.EquityCurve)-1].Equity.Cmp(mustInt128(20_100)) > 0 {
				t.Fatalf("final equity %s > 20100", res.EquityCurve[len(res.EquityCurve)-1].Equity.String())
			}
		})
	}
}
