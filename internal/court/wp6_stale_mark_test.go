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
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func wp6KRXSessions(start timeline.Date, n int) []timeline.Date {
	var out []timeline.Date
	for d := start; len(out) < n; d = d.AddDays(1) {
		if instrument.IsKRXTradingDay(d) {
			out = append(out, d)
		}
	}
	return out
}

func wp6HoldStaleScenario(totalSessions, staleLastIdx int) (*timeline.Stream, func() engine.Strategy) {
	days := wp6KRXSessions(timeline.MakeDate(2024, time.January, 2), totalSessions)
	var facts []timeline.Fact
	seq := uint64(1)
	for i, d := range days {
		if i <= staleLastIdx {
			facts = append(facts, mkCourtBarFact(seq, d, "STALE1", 13_000, 0, true))
			seq++
		}
		facts = append(facts, mkCourtBarFact(seq, d, "LIVE02", 10_000, 0, true))
		seq++
	}
	s, err := timeline.NewStream(facts)
	if err != nil {
		panic(err)
	}
	factory := func() engine.Strategy {
		return &funcTestStrat{name: "hold_stale", fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() != days[1] {
				return nil, nil
			}
			q, _ := fixed.QtyFromInt(10)
			return []execution.OrderRequest{{
				ClientOrderID: "stale-buy",
				Symbol:        "STALE1",
				Market:        instrument.MarketKRXKOSPI,
				Side:          ledger.SideBuy,
				Type:          execution.OrderMarket,
				Qty:           q,
			}}, nil
		}}
	}
	return s, factory
}

func wp6JudgeStale(t *testing.T, totalSessions, staleLastIdx int) Verdict {
	t.Helper()
	s, factory := wp6HoldStaleScenario(totalSessions, staleLastIdx)
	v, err := Judge(TrialRequest{
		HypothesisID:      "H_WP6_STALE",
		PreregSHA256:      "wp6_stale_prereg",
		CumulativeTrialsM: 1,
		Stream:            s,
		StrategyFactory:   factory,
		Config:            defaultCourtTestConfig(),
	})
	if err != nil {
		t.Fatalf("Judge error: %v", err)
	}
	return v
}

func TestWP6P2RejectsStaleVerifiedTerminalMark(t *testing.T) {
	v := wp6JudgeStale(t, 200, 10)
	p2 := v.Propositions[1]
	if p2.Passed {
		t.Fatalf("P2 must refute a held position whose last verified bar is 189 sessions older than the run end:\n%s", FormatVerdict(v))
	}
	if !strings.Contains(p2.Summary, "stale terminal mark") || !strings.Contains(p2.Counterexample, "symbol=STALE1") {
		t.Fatalf("P2 refutation must name the stale terminal mark and symbol, got summary=%q counterexample=%q", p2.Summary, p2.Counterexample)
	}
	if v.Status == StatusProvenValid {
		t.Fatalf("stale terminal mark must never be PROVEN_VALID")
	}
}

func TestWP6P2StaleTerminalMarkBoundaryInKRXSessions(t *testing.T) {
	const total = 40
	limit := engine.MaxMissingBarSessions
	atLimit := wp6JudgeStale(t, total, total-1-limit)
	if !atLimit.Propositions[1].Passed {
		t.Fatalf("a terminal mark exactly %d sessions old must still pass P2:\n%s", limit, FormatVerdict(atLimit))
	}
	overLimit := wp6JudgeStale(t, total, total-2-limit)
	if overLimit.Propositions[1].Passed {
		t.Fatalf("a terminal mark %d sessions old must refute P2:\n%s", limit+1, FormatVerdict(overLimit))
	}
}
