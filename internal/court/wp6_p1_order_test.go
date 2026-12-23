package court

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
)

type p1OrderProbe struct {
	id          int64
	lastMicros  int64
	baseDone    *atomic.Bool
	earlyStarts *atomic.Int64
	lateStarts  *atomic.Int64
	started     bool
	inner       multiTradeStrat
}

func (s *p1OrderProbe) Name() string { return "p1_order_probe" }

func (s *p1OrderProbe) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.id == 0 {
		if int64(ctx.DecisionTime().Micros()) == s.lastMicros {
			s.baseDone.Store(true)
		}
	} else if !s.started {
		s.started = true
		if s.baseDone.Load() {
			s.lateStarts.Add(1)
		} else {
			s.earlyStarts.Add(1)
		}
	}
	return s.inner.OnDecision(ctx)
}

func TestWP6P1MutatedRunsStartOnlyAfterBaseRunCompletes(t *testing.T) {
	cfg := defaultCourtTestConfig()
	stream := buildSyntheticEdgeStream(2024)
	times := engine.FilterDevStream(stream, cfg.HoldoutStart).DecisionTimes()
	if len(times) < 3 {
		t.Fatalf("probe stream too short: %d decision times", len(times))
	}
	lastMicros := int64(times[len(times)-1].Micros())
	for iter := 0; iter < 20; iter++ {
		var (
			next        atomic.Int64
			baseDone    atomic.Bool
			earlyStarts atomic.Int64
			lateStarts  atomic.Int64
			mu          sync.Mutex
			instances   int
		)
		factory := func() engine.Strategy {
			mu.Lock()
			instances++
			mu.Unlock()
			return &p1OrderProbe{
				id:          next.Add(1) - 1,
				lastMicros:  lastMicros,
				baseDone:    &baseDone,
				earlyStarts: &earlyStarts,
				lateStarts:  &lateStarts,
			}
		}
		v, err := Judge(TrialRequest{
			HypothesisID:      "H_WP6_F3",
			PreregSHA256:      "wp6_f3_prereg",
			CumulativeTrialsM: 1,
			Stream:            stream,
			StrategyFactory:   factory,
			Config:            cfg,
		})
		if err != nil {
			t.Fatalf("iter %d: Judge error: %v", iter, err)
		}
		if !baseDone.Load() {
			t.Fatalf("iter %d: base run never reached the last decision time; probe misconfigured", iter)
		}
		if !v.Propositions[0].Passed {
			t.Fatalf("iter %d: P1 must pass for the honest probe strategy:\n%s", iter, FormatVerdict(v))
		}
		if lateStarts.Load() == 0 {
			t.Fatalf("iter %d: no mutated P1 run observed (instances=%d)", iter, instances)
		}
		if n := earlyStarts.Load(); n != 0 {
			t.Fatalf("iter %d: %d strategy instances started deciding before the base run completed; P1 mutated runs must not overlap the base run", iter, n)
		}
	}
}
