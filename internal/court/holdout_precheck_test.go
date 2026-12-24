package court

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func holdoutFactsWith(t *testing.T, extra ...timeline.Fact) *timeline.Stream {
	t.Helper()
	src := buildSyntheticEdgeStream(2025)
	last, _ := src.LastAvailable()
	facts := slices.Clone(extra)
	for _, cf := range src.CausalSlice(timeline.NewDecisionTime(last.Micros())) {
		facts = append(facts, cf.Value())
	}
	return streamOfFacts(t, facts)
}

func streamOfFacts(t *testing.T, facts []timeline.Fact) *timeline.Stream {
	t.Helper()
	s, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func filingsOnly(t *testing.T, src *timeline.Stream) *timeline.Stream {
	t.Helper()
	last, _ := src.LastAvailable()
	var facts []timeline.Fact
	for _, cf := range src.CausalSlice(timeline.NewDecisionTime(last.Micros())) {
		if f := cf.Value(); f.Kind == timeline.FactDisclosure {
			facts = append(facts, f)
		}
	}
	return streamOfFacts(t, facts)
}

func holdoutBookFact(seq uint64, minute int, snapshot bool) timeline.Fact {
	us := timeline.MakeDate(2025, time.March, 4).KSTMarketOpenMicros() + timeline.UtcMicros(minute)*60_000_000
	bid, _ := fixed.PriceFromInt(9_990)
	ask, _ := fixed.PriceFromInt(10_000)
	qty, _ := fixed.QtyFromInt(100)
	return timeline.Fact{
		TS:  timeline.Timestamps{Event: timeline.NewEventTs(us), Available: timeline.NewAvailableTs(us)},
		Seq: 10_000 + seq, Symbol: "005930", Kind: timeline.FactOrderBookL2,
		Payload: pit.OrderBookL2{
			Symbol: "005930", Market: instrument.MarketKRXKOSPI, IsSnapshot: snapshot, Sequence: seq, TimestampUs: us,
			Bids: []pit.BookLevel{{Price: bid, Qty: qty}}, Asks: []pit.BookLevel{{Price: ask, Qty: qty}},
		},
	}
}

func holdoutBookOn(m instrument.Market) []timeline.Fact {
	f := holdoutBookFact(1, 1, true)
	book := f.Payload.(pit.OrderBookL2)
	book.Market = m
	f.Payload = book
	return []timeline.Fact{f}
}

func holdoutBarsChanged(t *testing.T, change func(*pit.MarketBar)) *timeline.Stream {
	t.Helper()
	var facts []timeline.Fact
	for f := range factsOf(buildSyntheticEdgeStream(2025)) {
		if bar, isBar := f.Payload.(pit.MarketBar); isBar {
			change(&bar)
			f.Payload = bar
		}
		facts = append(facts, f)
	}
	return streamOfFacts(t, facts)
}

func onMarket(m instrument.Market) func(*pit.MarketBar) {
	return func(bar *pit.MarketBar) { bar.Market = m }
}

func firstSessionsOf(t *testing.T, src *timeline.Stream, sessions int) *timeline.Stream {
	t.Helper()
	var facts []timeline.Fact
	seen := map[timeline.Date]bool{}
	for f := range factsOf(src) {
		if bar, isBar := f.Payload.(pit.MarketBar); isBar {
			seen[bar.Date] = true
		}
		if len(seen) > sessions {
			break
		}
		facts = append(facts, f)
	}
	return streamOfFacts(t, facts)
}

func TestAHoldoutStreamThatCannotBeJudgedLeavesTheHoldoutUnspent(t *testing.T) {
	for name, tc := range map[string]struct {
		holdout *timeline.Stream
		want    string
	}{
		"book delta before its snapshot": {holdoutFactsWith(t, holdoutBookFact(1, 1, false), holdoutBookFact(2, 2, true)), "before snapshot"},
		"book sequence going backwards":  {holdoutFactsWith(t, holdoutBookFact(5, 1, true), holdoutBookFact(4, 2, false)), "stale"},
		"dollar bars":                    {holdoutBarsChanged(t, onMarket(instrument.MarketUS)), "US"},
		"perpetual bars":                 {holdoutBarsChanged(t, onMarket(instrument.MarketCryptoPerp)), "CRYPTO_PERP"},
		"tether bars":                    {holdoutBarsChanged(t, onMarket(instrument.MarketCryptoSpot)), "CRYPTO_SPOT"},
		"stocks renamed to ETFs":         {holdoutBarsChanged(t, onMarket(instrument.MarketKRXETF)), "KRX_ETF"},
		"other symbols in dollars": {holdoutBarsChanged(t, func(bar *pit.MarketBar) {
			bar.Symbol, bar.Market = "X"+bar.Symbol, instrument.MarketUS
		}), "is US in the holdout and has no price in dev"},
		"a new symbol in dollars": {holdoutFactsWith(t, dollarBars(2025)...), "SPY is US in the holdout and has no price in dev"},
		"a new perpetual":         {holdoutFactsWith(t, holdoutBookOn(instrument.MarketCryptoPerp)...), "005930 is CRYPTO_PERP in the holdout and has no price in dev"},
		"unverified prices":       {holdoutBarsChanged(t, func(bar *pit.MarketBar) { bar.VerifiedRaw = false }), "no order can fill"},
		"one session":             {firstSessionsOf(t, buildSyntheticEdgeStream(2025), 1), "no order can fill"},
		"no price in the window":  {filingsOnly(t, buildSyntheticEdgeStream(2025)), "no bar"},
		"no fact in the window":   {streamOfFacts(t, nil), "empty"},
	} {
		t.Run(name, func(t *testing.T) {
			trialLog := canonicalTestLog(t)
			refused := w2JudgeOnLog(t, trialLog, "H_BAD_STREAM", w2Unlock(tc.holdout))
			p4 := refused.Propositions[3]
			if refused.Status != StatusRefuted || !strings.Contains(p4.Summary+p4.Counterexample, tc.want) {
				t.Errorf("the refusal must name %q:\n%s", tc.want, FormatVerdict(refused))
			}
			log, err := forward.ReadTrialLog(trialLog.path)
			if err != nil || len(log.Trials) != 1 || log.Trials[0].HoldoutUnlocked || len(log.Results) != 0 {
				t.Fatalf("a refused holdout stream must not write an unlock row: %+v err=%v", log, err)
			}
			repaired := holdoutFactsWith(t, holdoutBookFact(1, 1, true), holdoutBookFact(2, 2, false))
			if v := w2JudgeOnLog(t, trialLog, "H_BAD_STREAM", w2Unlock(repaired)); v.Status != StatusProvenValid {
				t.Fatalf("the holdout must still be usable with a repaired stream:\n%s", FormatVerdict(v))
			}
		})
	}
}
