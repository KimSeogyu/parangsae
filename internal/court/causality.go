package court

import (
	"context"
	"fmt"
	stdruntime "runtime"
	"slices"
	"sort"
	"sync"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
)

const maxCausalityCutoffs = 32

type causalityRunSpec struct {
	req  TrialRequest
	cfg  runtime.RunConfig
	hold holdoutRef
}

type cutoffOutcome struct {
	availUs int64
	runErr  error
	diff    string
}

func selectCausalityCutoffs(checkpoints []runtime.HashCheckpoint, maxAvailUs int64) []runtime.HashCheckpoint {
	var valid []runtime.HashCheckpoint
	for _, cp := range checkpoints {
		if cp.AvailUs > 0 && cp.AvailUs < maxAvailUs {
			valid = append(valid, cp)
		}
	}
	if len(valid) <= maxCausalityCutoffs {
		return valid
	}
	chosen := make(map[int]bool, maxCausalityCutoffs)
	pickMutatedCheckpoints(valid, chosen)
	fillRemainingCheckpoints(valid, chosen)
	indices := make([]int, 0, len(chosen))
	for idx := range chosen {
		indices = append(indices, idx)
	}
	sort.Ints(indices)
	out := make([]runtime.HashCheckpoint, len(indices))
	for i, idx := range indices {
		out[i] = valid[idx]
	}
	return out
}

func pickMutatedCheckpoints(valid []runtime.HashCheckpoint, chosen map[int]bool) {
	var mutIdx []int
	for i, cp := range valid {
		if cp.HasStateMutation {
			mutIdx = append(mutIdx, i)
		}
	}
	const maxMut = maxCausalityCutoffs / 2
	if len(mutIdx) <= maxMut {
		for _, idx := range mutIdx {
			chosen[idx] = true
		}
		return
	}
	for k := range maxMut {
		pos := (k * (len(mutIdx) - 1)) / (maxMut - 1)
		chosen[mutIdx[pos]] = true
	}
}

func fillRemainingCheckpoints(valid []runtime.HashCheckpoint, chosen map[int]bool) {
	n := len(valid)
	chosen[0] = true
	chosen[n-1] = true
	slots := maxCausalityCutoffs - len(chosen)
	for i := 1; i <= slots && len(chosen) < maxCausalityCutoffs; i++ {
		idx := (i * (n - 1)) / (slots + 1)
		for idx < n && chosen[idx] {
			idx++
		}
		if idx < n {
			chosen[idx] = true
		}
	}
}

func judgeCausality(ctx context.Context, runSpec causalityRunSpec, baseRes runtime.RunResult) (forward.PropositionSummary, error) {
	prop := forward.PropositionSummary{ID: "P1"}
	cutoffs := selectCausalityCutoffs(baseRes.PrefixCheckpoints, baseRes.RunEndAvailUs)
	if len(cutoffs) == 0 {
		prop.Passed = true
		prop.Summary = "0 future cutoffs required (<2 timestamps)"
		return prop, nil
	}
	outcomes := runCausalityCutoffs(ctx, runSpec, cutoffs)
	if fail := firstCausalityFailure(outcomes); fail.summary != "" {
		prop.Summary = fail.summary
		prop.Counterexample = fail.counterexample
		return prop, fail.runErr
	}
	prop.Passed = true
	prop.Summary = "0-ULP prefix hash invariance across future market, book, disclosure, corp_action, series, funding & fx mutations"
	return prop, nil
}

func runCausalityCutoffs(ctx context.Context, runSpec causalityRunSpec, cutoffs []runtime.HashCheckpoint) []cutoffOutcome {
	strats := make([]runtime.Strategy, len(cutoffs))
	for i := range strats {
		strats[i] = runSpec.req.StrategyFactory()
	}
	outcomes := make([]cutoffOutcome, len(cutoffs))
	sem := make(chan struct{}, max(1, stdruntime.GOMAXPROCS(0)))
	var wg sync.WaitGroup
	for i, cp := range slices.Backward(cutoffs) {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			outcomes[i] = evalSingleCutoff(ctx, runSpec, strats[i], cp)
		})
	}
	wg.Wait()
	return outcomes
}

func evalSingleCutoff(ctx context.Context, runSpec causalityRunSpec, strat runtime.Strategy, cp runtime.HashCheckpoint) cutoffOutcome {
	out := cutoffOutcome{availUs: cp.AvailUs}
	it, err := openFactSource(runSpec.req, runSpec.hold)
	if err != nil {
		out.runErr = err
		return out
	}
	mutIt := NewMutatingFactIterator(it, cp.AvailUs)
	mutCfg := runSpec.cfg
	mutCfg.PrefixHashCutoffUs = cp.AvailUs
	mutCfg.StopAfterExtraTimestamps = 2
	mutRes, err := runtime.Run(ctx, mutCfg, mutIt, strat)
	if err != nil {
		out.runErr = err
		return out
	}
	if mutRes.PrefixRollingHash != cp.Hash {
		out.diff = fmt.Sprintf("prefix rolling hash changed at cutoff=%d: got=%s want=%s",
			cp.AvailUs, mutRes.PrefixRollingHash.String(), cp.Hash.String())
	}
	return out
}

func firstCausalityFailure(outcomes []cutoffOutcome) holdoutPrecheck {
	for _, out := range outcomes {
		if out.runErr != nil {
			return holdoutPrecheck{
				summary:        "mutated future simulation failed",
				counterexample: fmt.Sprintf("mutated run failed at cutoff=%d: %v", out.availUs, out.runErr),
				runErr:         out.runErr,
			}
		}
		if out.diff != "" {
			return holdoutPrecheck{
				summary:        "prefix changed under future mutation",
				counterexample: out.diff,
			}
		}
	}
	return holdoutPrecheck{}
}
