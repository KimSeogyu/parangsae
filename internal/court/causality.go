package court

import (
	"fmt"
	"sort"
	"sync"

	"parangsae/internal/engine"
	"parangsae/internal/timeline"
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
	mutRes *engine.RunResult
}

type causalityRunSpec struct {
	winStream *timeline.Stream
	cfg       engine.RunConfig
	hold      holdoutRef
}

func judgeCausality(stream *timeline.Stream, factory func() engine.Strategy, cfg engine.RunConfig, baseRes *engine.RunResult) Proposition {
	return judgeCausalityWithHoldout(causalityRunSpec{
		winStream: activeWindowStreamForMode(stream, cfg, false),
		cfg:       cfg,
	}, factory, baseRes)
}

func judgeCausalityWithHoldout(spec causalityRunSpec, factory func() engine.Strategy, baseRes *engine.RunResult) Proposition {
	prop := Proposition{
		Index: 1,
		Name:  "Causality (No Lookahead)",
	}
	times := spec.winStream.DecisionTimes()
	cutIndices := causalityCutoffIndices(len(times))
	if len(cutIndices) == 0 {
		prop.Passed = true
		prop.Summary = "0 future cutoffs required (<2 timestamps)"
		return prop
	}
	outcomes := runCausalityCutoffs(spec, factory, times, cutIndices)
	if summary, ce, failed := firstCausalityFailure(baseRes, outcomes); failed {
		prop.Summary = summary
		prop.Counterexample = ce
		return prop
	}
	prop.Passed = true
	prop.Summary = "0-tick prefix diff across future price, disclosure, corporate action, fundamental & series mutations"
	return prop
}

func runCausalityCutoffs(spec causalityRunSpec, factory func() engine.Strategy, times []timeline.DecisionTime, cutIndices []int) []cutoffOutcome {
	outcomes := make([]cutoffOutcome, len(cutIndices))
	strats := make([]engine.Strategy, len(cutIndices))
	for i := range cutIndices {
		strats[i] = factory()
	}
	sem := make(chan struct{}, min(len(cutIndices), 8))
	var wg sync.WaitGroup
	for i, ci := range cutIndices {
		cutoff := times[ci]
		strat := strats[i]
		wg.Add(1)
		sem <- struct{}{}
		go func(slot int, cut timeline.DecisionTime, st engine.Strategy) {
			defer wg.Done()
			defer func() { <-sem }()
			outcomes[slot] = runSingleCausalityCutoff(spec, cut, st)
		}(i, cutoff, strat)
	}
	wg.Wait()
	return outcomes
}

func runSingleCausalityCutoff(spec causalityRunSpec, cut timeline.DecisionTime, st engine.Strategy) cutoffOutcome {
	mutStream, err := spec.winStream.MutateAfter(cut, mutateFutureFact)
	if err != nil {
		return cutoffOutcome{cutoff: cut, mutErr: err}
	}
	mutCfg := spec.cfg
	mutCfg.StopAfterDecision = cut
	if spec.hold.active() {
		sess, sErr := openSingleUseHoldoutSession(spec.hold.prereg, spec.hold.hyp)
		if sErr != nil {
			return cutoffOutcome{cutoff: cut, runErr: sErr}
		}
		defer sess.Close()
		mutCfg.AuthorizeHoldout(sess)
	}
	mutRes, err := engine.Run(mutStream, st, mutCfg)
	return cutoffOutcome{cutoff: cut, runErr: err, mutRes: mutRes}
}

func firstCausalityFailure(baseRes *engine.RunResult, outcomes []cutoffOutcome) (string, string, bool) {
	for _, out := range outcomes {
		if out.mutErr != nil {
			return "future mutation construction failed", fmt.Sprintf("mutate after cutoff=%d failed: %v", out.cutoff.Micros(), out.mutErr), true
		}
		if out.runErr != nil {
			return "mutated future simulation failed", fmt.Sprintf("mutated run failed at cutoff=%d: %v", out.cutoff.Micros(), out.runErr), true
		}
		if diff := firstPrefixDiff(baseRes, out.mutRes, out.cutoff); diff != "" {
			return "prefix changed under future mutation", diff, true
		}
	}
	return "", "", false
}
