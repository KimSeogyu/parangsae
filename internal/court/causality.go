package court

import (
	"fmt"
	"runtime"
	"slices"
	"sort"
	"sync"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func activeWindowStream(stream *timeline.Stream, cfg engine.RunConfig) *timeline.Stream {
	return activeWindowStreamForMode(stream, cfg, cfg.HoldoutAuthorized())
}

func activeWindowStreamForMode(stream *timeline.Stream, cfg engine.RunConfig, isHoldout bool) *timeline.Stream {
	if isHoldout || cfg.HoldoutAuthorized() {
		if !cfg.HoldoutStart.IsZero() {
			return engine.FilterHoldoutStream(stream, cfg.HoldoutStart)
		}
		return stream
	}
	if !cfg.HoldoutStart.IsZero() {
		return engine.FilterDevStream(stream, cfg.HoldoutStart)
	}
	return stream
}

func causalityCutoffIndices(n int) []int {
	if n < 2 {
		return nil
	}
	const maxCutoffs = 32
	if n-1 <= maxCutoffs {
		out := make([]int, n-1)
		for i := 0; i < n-1; i++ {
			out[i] = i
		}
		return out
	}
	seen := make(map[int]bool, maxCutoffs)
	add := func(idx int) {
		if idx < 0 {
			idx = 0
		}
		if idx > n-2 {
			idx = n - 2
		}
		seen[idx] = true
	}
	add(0)
	add(1)
	add(n - 3)
	add(n - 2)
	slots := maxCutoffs - len(seen)
	for i := 1; i <= slots; i++ {
		idx := (i * (n - 2)) / (slots + 1)
		add(idx)
	}
	out := make([]int, 0, len(seen))
	for idx := range seen {
		out = append(out, idx)
	}
	sort.Ints(out)
	return out
}

type cutoffOutcome struct {
	cutoff timeline.DecisionTime
	mutErr error
	runErr error
	diff   string
}

type causalityRunSpec struct {
	winStream *timeline.Stream
	cfg       engine.RunConfig
	hold      holdoutRef
}

func judgeCausality(stream *timeline.Stream, factory func() engine.Strategy, cfg engine.RunConfig, baseRes *engine.RunResult) Proposition {
	prop, _ := judgeCausalityWithHoldout(causalityRunSpec{
		winStream: activeWindowStreamForMode(stream, cfg, false),
		cfg:       cfg,
	}, factory, baseRes)
	return prop
}

func judgeCausalityWithHoldout(spec causalityRunSpec, factory func() engine.Strategy, baseRes *engine.RunResult) (Proposition, error) {
	prop := Proposition{
		Index: 1,
		Name:  "Causality (No Lookahead)",
	}
	times := spec.winStream.DecisionTimes()
	cutIndices := causalityCutoffIndices(len(times))
	if len(cutIndices) == 0 {
		prop.Passed = true
		prop.Summary = "0 future cutoffs required (<2 timestamps)"
		return prop, nil
	}
	cutoffs := make([]timeline.DecisionTime, len(cutIndices))
	for i, ci := range cutIndices {
		cutoffs[i] = times[ci]
	}
	if fail := firstCausalityFailure(runCausalityCutoffs(spec, factory, baseRes, cutoffs)); fail.summary != "" {
		prop.Summary = fail.summary
		prop.Counterexample = fail.counterexample
		return prop, fail.runErr
	}
	prop.Passed = true
	prop.Summary = "0-tick prefix diff across future price, disclosure, corporate action, fundamental & series mutations"
	return prop, nil
}

func runCausalityCutoffs(spec causalityRunSpec, factory func() engine.Strategy, baseRes *engine.RunResult, cutoffs []timeline.DecisionTime) []cutoffOutcome {
	strats := make([]engine.Strategy, len(cutoffs))
	for i := range strats {
		strats[i] = factory()
	}
	mutation := spec.winStream.MutateFuture(mutateFutureFact)
	outcomes := make([]cutoffOutcome, len(cutoffs))
	sem := make(chan struct{}, runtime.GOMAXPROCS(0))
	var wg sync.WaitGroup
	for i, cutoff := range slices.Backward(cutoffs) {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			outcomes[i] = cutoffOutcome{cutoff: cutoff}
			mutStream, err := mutation.After(cutoff)
			if err != nil {
				outcomes[i].mutErr = err
				return
			}
			mutRes, err := runMutatedFuture(spec, mutStream, strats[i], cutoff)
			if err != nil {
				outcomes[i].runErr = err
				return
			}
			outcomes[i].diff = firstPrefixDiff(baseRes, mutRes, cutoff)
		})
	}
	wg.Wait()
	return outcomes
}

func runMutatedFuture(spec causalityRunSpec, mutStream *timeline.Stream, strat engine.Strategy, cutoff timeline.DecisionTime) (*engine.RunResult, error) {
	mutCfg := spec.cfg
	mutCfg.StopAfterDecision = cutoff
	if spec.hold.active() {
		sess, err := openSingleUseHoldoutSession(spec.hold.prereg, spec.hold.hyp)
		if err != nil {
			return nil, err
		}
		defer sess.Close()
		mutCfg.AuthorizeHoldout(sess)
	}
	return engine.Run(mutStream, strat, mutCfg)
}

func firstCausalityFailure(outcomes []cutoffOutcome) holdoutPrecheck {
	for _, out := range outcomes {
		if out.mutErr != nil {
			return holdoutPrecheck{
				summary:        "future mutation construction failed",
				counterexample: fmt.Sprintf("mutate after cutoff=%d failed: %v", out.cutoff.Micros(), out.mutErr),
				runErr:         out.mutErr,
			}
		}
		if out.runErr != nil {
			return holdoutPrecheck{
				summary:        "mutated future simulation failed",
				counterexample: fmt.Sprintf("mutated run failed at cutoff=%d: %v", out.cutoff.Micros(), out.runErr),
				runErr:         out.runErr,
			}
		}
		if out.diff != "" {
			return holdoutPrecheck{summary: "prefix changed under future mutation", counterexample: out.diff}
		}
	}
	return holdoutPrecheck{}
}
