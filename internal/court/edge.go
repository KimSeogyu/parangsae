package court

import (
	"context"
	"fmt"
	"sync"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
)

type stressOutcome struct {
	res runtime.RunResult
	err error
}

type stressPairResult struct {
	delayOut stressOutcome
	costOut  stressOutcome
	delayCfg runtime.RunConfig
	costCfg  runtime.RunConfig
}

type edgeRunSpec struct {
	req           TrialRequest
	cfg           runtime.RunConfig
	hold          holdoutRef
	initReporting fixed.Int128
}

func equitySummaryFromResult(res runtime.RunResult, initReporting fixed.Int128) (fixed.Int128, fixed.Int128, fixed.Int128) {
	if len(res.EquityCurve) == 0 {
		return initReporting, initReporting, fixed.Int128{}
	}
	last := res.EquityCurve[len(res.EquityCurve)-1]
	ex, err := last.Equity.Sub(last.RFBenchmark)
	if err != nil {
		return last.Equity, last.RFBenchmark, fixed.Int128{}
	}
	return last.Equity, last.RFBenchmark, ex
}

func judgeRealEdgeAndFragility(ctx context.Context, runSpec edgeRunSpec, baseRes runtime.RunResult) (forward.PropositionSummary, edgeMetrics) {
	prop := forward.PropositionSummary{ID: "P3"}
	finalEq, rfEnd, netExcess := equitySummaryFromResult(baseRes, runSpec.initReporting)
	em := edgeMetrics{netExcess: netExcess, rfEnd: rfEnd, finalEq: finalEq}
	if baseRes.FillCount == 0 {
		prop.Summary = "zero fills executed"
		prop.Counterexample = "no executed trades to prove edge"
		return prop, em
	}
	if netExcess.Sign() <= 0 {
		prop.Summary = "failed to beat risk-free cash baseline"
		prop.Counterexample = fmt.Sprintf("final=%s <= rf=%s", finalEq.String(), rfEnd.String())
		return prop, em
	}
	delayEx, costEx, fail := evaluateAlphaStressRuns(ctx, runSpec)
	if fail.summary != "" {
		em.runErr = fail.runErr
		prop.Summary = fail.summary
		prop.Counterexample = fail.counterexample
		return prop, em
	}
	remainingEx, fail := checkDropTop1Outlier(baseRes, netExcess)
	if fail.summary != "" {
		prop.Summary = fail.summary
		prop.Counterexample = fail.counterexample
		return prop, em
	}
	prop.Passed = true
	prop.Summary = fmt.Sprintf("excess=%s survives +1bar(%s), 2x_cost(%s), drop_top1(%s)",
		netExcess.String(), delayEx.String(), costEx.String(), remainingEx.String())
	return prop, em
}

func runStressVariant(ctx context.Context, runSpec edgeRunSpec, cfg runtime.RunConfig, strat runtime.Strategy) stressOutcome {
	it, err := openFactSource(runSpec.req, runSpec.hold)
	if err != nil {
		return stressOutcome{err: err}
	}
	res, err := runtime.Run(ctx, cfg, it, strat)
	return stressOutcome{res: res, err: err}
}

func runStressPair(ctx context.Context, runSpec edgeRunSpec) stressPairResult {
	delayCfg := runSpec.cfg
	delayCfg.FillDelayBars = runSpec.cfg.FillDelayBars + 1
	costCfg := runSpec.cfg
	costCfg.CostStressMultiplier = 2

	delayStrat := runSpec.req.StrategyFactory()
	costStrat := runSpec.req.StrategyFactory()

	var delayOut, costOut stressOutcome
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		delayOut = runStressVariant(ctx, runSpec, delayCfg, delayStrat)
	}()
	go func() {
		defer wg.Done()
		costOut = runStressVariant(ctx, runSpec, costCfg, costStrat)
	}()
	wg.Wait()
	return stressPairResult{delayOut: delayOut, costOut: costOut, delayCfg: delayCfg, costCfg: costCfg}
}

func evaluateAlphaStressRuns(ctx context.Context, runSpec edgeRunSpec) (fixed.Int128, fixed.Int128, holdoutPrecheck) {
	pair := runStressPair(ctx, runSpec)
	delayEx, fail := checkAlphaStressOutcome("+1 bar entry delay", pair.delayCfg, pair.delayOut, runSpec.initReporting)
	if fail.summary != "" {
		return fixed.Int128{}, fixed.Int128{}, fail
	}
	costEx, fail := checkAlphaStressOutcome("2x friction stress", pair.costCfg, pair.costOut, runSpec.initReporting)
	if fail.summary != "" {
		return fixed.Int128{}, fixed.Int128{}, fail
	}
	return delayEx, costEx, holdoutPrecheck{}
}

func checkAlphaStressOutcome(label string, cfg runtime.RunConfig, out stressOutcome, initRep fixed.Int128) (fixed.Int128, holdoutPrecheck) {
	if out.err != nil {
		return fixed.Int128{}, holdoutPrecheck{
			summary:        fmt.Sprintf("%s run failed", label),
			counterexample: fmt.Sprintf("%s error: %v", label, out.err),
			runErr:         out.err,
		}
	}
	p2 := judgeRealFillsAndFreshMarks(TrackAlpha, cfg, out.res)
	if !p2.Passed {
		return fixed.Int128{}, holdoutPrecheck{
			summary:        fmt.Sprintf("%s run failed accounting/mark check", label),
			counterexample: fmt.Sprintf("%s P2 failed: %s (%s)", label, p2.Summary, p2.Counterexample),
		}
	}
	if out.res.FillCount == 0 {
		return fixed.Int128{}, holdoutPrecheck{
			summary:        fmt.Sprintf("%s run executed zero fills", label),
			counterexample: fmt.Sprintf("%s run has 0 fills", label),
		}
	}
	_, _, ex := equitySummaryFromResult(out.res, initRep)
	if ex.Sign() <= 0 {
		return fixed.Int128{}, holdoutPrecheck{
			summary:        fmt.Sprintf("edge collapses under %s", label),
			counterexample: fmt.Sprintf("%s excess=%s <= 0", label, ex.String()),
		}
	}
	return ex, holdoutPrecheck{}
}
