package court

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWP6P1MutatedRunsStartOnlyAfterBaseRunCompletes(t *testing.T) {
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	totalFacts := int64(len(devFacts))

	for i := 0; i < 5; i++ {
		var factoryCalls atomic.Int64
		var baseFactsSeen atomic.Int64
		var earlyStarts atomic.Int64
		var lateStarts atomic.Int64

		req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
		req.StrategyFactory = func() runtime.Strategy {
			idx := factoryCalls.Add(1)
			inner := &multiTradeStrat{}
			if idx == 1 {
				return &funcTestStrat{
					name: "multi_trade_event",
					onFact: func(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
						baseFactsSeen.Add(1)
						return inner.OnFact(ev, view)
					},
					fn: inner.OnDecision,
				}
			}
			if baseFactsSeen.Load() < totalFacts {
				earlyStarts.Add(1)
			} else {
				lateStarts.Add(1)
			}
			return &funcTestStrat{
				name:   "multi_trade_event",
				onFact: inner.OnFact,
				fn:     inner.OnDecision,
			}
		}

		v, err := Judge(context.Background(), req)
		if err != nil {
			t.Fatalf("iteration %d: %v", i, err)
		}
		if !v.Propositions[0].Passed {
			t.Fatalf("iteration %d: expected P1 to pass, got %+v", i, v.Propositions[0])
		}
		if earlyStarts.Load() != 0 {
			t.Fatalf("iteration %d: %d mutated runs started before base run finished", i, earlyStarts.Load())
		}
		if lateStarts.Load() == 0 {
			t.Fatalf("iteration %d: expected mutated runs after base run finished", i)
		}
	}
}
