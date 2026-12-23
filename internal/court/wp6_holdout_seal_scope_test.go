package court

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type wp6NamedStrat struct {
	multiTradeStrat
	name string
}

func (s *wp6NamedStrat) Name() string { return s.name }

func wp6ShiftedHoldout() *timeline.Stream {
	var facts []timeline.Fact
	seq := uint64(1)
	for _, d := range wp6KRXSessions(timeline.MakeDate(2025, time.March, 10), 40) {
		facts = append(facts, mkCourtBarFact(seq, d, "009990", 10_000, 0, true))
		seq++
	}
	s, err := timeline.NewStream(facts)
	if err != nil {
		panic(err)
	}
	return s
}

func TestWP6HoldoutSealIsWindowGlobalAcrossStrategyNames(t *testing.T) {
	trialLog := canonicalTestLog(t)
	unlock := func(hyp, prereg, name string, hold *timeline.Stream) (Verdict, error) {
		return Judge(TrialRequest{
			HypothesisID:    hyp,
			PreregSHA256:    prereg,
			DataSHA256:      strings.Repeat("d", 64),
			TrialLog:        trialLog,
			Stream:          buildSyntheticEdgeStream(2024),
			StrategyFactory: func() engine.Strategy { return &wp6NamedStrat{name: name} },
			Config:          defaultCourtTestConfig(),
			UnlockHoldout:   true,
			HoldoutStream:   hold,
		})
	}
	first, err := unlock("H_WP6_SEAL_A", strings.Repeat("a", 64), "strat_a", buildSyntheticEdgeStream(2025))
	if err != nil || first.Holdout == nil || !first.Holdout.Evaluated {
		t.Fatalf("first unlock must evaluate the holdout, err=%v:\n%s", err, FormatVerdict(first))
	}
	if _, err := unlock("H_WP6_SEAL_B", strings.Repeat("b", 64), "strat_b", wp6ShiftedHoldout()); !errors.Is(err, forward.ErrHoldoutAlreadyUsed) {
		t.Fatalf("a different strategy name, hypothesis, prereg and holdout stream over an overlapping window must stay sealed, got %v", err)
	}
}
