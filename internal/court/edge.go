package court

import (
	"fmt"
	"sync"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func computeRiskFreeEnd(cfg engine.RunConfig, curve []engine.EquityPoint) int64 {
	if len(curve) < 2 {
		return cfg.InitialCash.Ticks()
	}
	rfLed := ledger.New(cfg.InitialCash, ledger.AccountingFIFO)
	for i := 1; i < len(curve); i++ {
		days := curve[i].Date.DaysSince(curve[i-1].Date)
		if days > 0 {
			_ = rfLed.AccrueIdleCashInterest(cfg.IdleCashRateBps, days)
		}
	}
	return rfLed.Cash.Ticks()
}

func finalEquityTicksOf(cfg engine.RunConfig, curve []engine.EquityPoint) int64 {
	if len(curve) == 0 {
		return cfg.InitialCash.Ticks()
	}
	return curve[len(curve)-1].Equity.Ticks()
}

func computeWindfallMaxInterest(principalTicks int64, rateBps fixed.Bps, sinceDate timeline.Date, curve []engine.EquityPoint) int64 {
	if principalTicks <= 0 || rateBps.Int64() <= 0 || len(curve) < 2 {
		return 0
	}
	rfLed := ledger.New(fixed.NewCash(principalTicks), ledger.AccountingFIFO)
	for i := 1; i < len(curve); i++ {
		if !sinceDate.IsZero() && !curve[i].Date.After(sinceDate) {
			continue
		}
		prev := curve[i-1].Date
		if !sinceDate.IsZero() && prev.Before(sinceDate) {
			prev = sinceDate
		}
		days := curve[i].Date.DaysSince(prev)
		if days > 0 {
			_ = rfLed.AccrueIdleCashInterest(rateBps, days)
		}
	}
	return rfLed.InterestEarned.Ticks()
}

type stressOutcome struct {
	res *engine.RunResult
	err error
}

type stressSpec struct {
	stream   *timeline.Stream
	cfg      engine.RunConfig
	hold     holdoutRef
	scaleErr error
	delayCfg engine.RunConfig
	costCfg  engine.RunConfig
}

type edgeRunSpec struct {
	stream *timeline.Stream
	cfg    engine.RunConfig
	hold   holdoutRef
}

func judgeRealEdgeAndFragility(stream *timeline.Stream, factory func() engine.Strategy, cfg engine.RunConfig, baseRes *engine.RunResult) (Proposition, edgeMetrics) {
	return judgeRealEdgeAndFragilityWithHoldout(edgeRunSpec{stream: stream, cfg: cfg}, factory, baseRes)
}

func judgeRealEdgeAndFragilityWithHoldout(spec edgeRunSpec, factory func() engine.Strategy, baseRes *engine.RunResult) (Proposition, edgeMetrics) {
	prop := Proposition{
		Index: 3,
		Name:  "Real Edge & Fragility Survival",
	}
	rfEnd := computeRiskFreeEnd(spec.cfg, baseRes.EquityCurve)
	finalEq := finalEquityTicksOf(spec.cfg, baseRes.EquityCurve)
	em := edgeMetrics{netExcess: finalEq - rfEnd, rfEnd: rfEnd, finalEq: finalEq}
	if len(baseRes.Fills) == 0 {
		prop.Summary = "zero fills executed"
		prop.Counterexample = "no executed trades to prove edge"
		return prop, em
	}
	if em.netExcess <= 0 {
		prop.Summary = "failed to beat risk-free cash baseline"
		prop.Counterexample = fmt.Sprintf("final=%s <= rf=%s", fixed.FormatDecimal(finalEq), fixed.FormatDecimal(rfEnd))
		return prop, em
	}
	delayExcess, costExcess, fail := evaluateStressRuns(spec.stream, factory, spec.cfg, spec.hold)
	if fail.summary != "" {
		em.runErr = fail.runErr
		prop.Summary = fail.summary
		prop.Counterexample = fail.counterexample
		return prop, em
	}
	remainingExcess, fail := checkDropTop1Outlier(spec.cfg, baseRes, em.netExcess)
	if fail.summary != "" {
		prop.Summary = fail.summary
		prop.Counterexample = fail.counterexample
		return prop, em
	}
	prop.Passed = true
	prop.Summary = fmt.Sprintf("excess=%s survives +1bar(%s), 2x_cost(%s), drop_top1(%s)",
		fixed.FormatDecimal(em.netExcess),
		fixed.FormatDecimal(delayExcess),
		fixed.FormatDecimal(costExcess),
		fixed.FormatDecimal(remainingExcess),
	)
	return prop, em
}

func runWithOptionalHoldout(stream *timeline.Stream, strat engine.Strategy, cfg engine.RunConfig, hold holdoutRef) stressOutcome {
	if hold.active() {
		sess, sErr := openSingleUseHoldoutSession(hold.prereg, hold.hyp)
		if sErr != nil {
			return stressOutcome{err: sErr}
		}
		defer sess.Close()
		cfg.AuthorizeHoldout(sess)
	}
	res, err := engine.Run(stream, strat, cfg)
	return stressOutcome{res: res, err: err}
}

func evaluateStressRuns(stream *timeline.Stream, factory func() engine.Strategy, cfg engine.RunConfig, hold holdoutRef) (int64, int64, holdoutPrecheck) {
	delayCfg := cfg
	delayCfg.FillDelayBars = cfg.FillDelayBars + 1
	delayStrat := factory()
	scaledCosts, scaleErr := cfg.Costs.Scaled(2)
	costCfg := cfg
	var costStrat engine.Strategy
	if scaleErr == nil {
		costCfg.Costs = scaledCosts
		costStrat = factory()
	}
	spec := stressSpec{stream: stream, cfg: cfg, hold: hold, scaleErr: scaleErr, delayCfg: delayCfg, costCfg: costCfg}
	delayOut, costOut := runStressPair(spec, delayStrat, costStrat)
	window := terminalWindowOf(activeWindowStreamForMode(stream, cfg, hold.active()))
	delayExcess, fail := checkDelayStressOutcome(delayCfg, delayOut, window)
	if fail.summary != "" {
		return 0, 0, fail
	}
	costExcess, fail := checkCostStressOutcome(costCfg, scaleErr, costOut, window)
	if fail.summary != "" {
		return 0, 0, fail
	}
	return delayExcess, costExcess, holdoutPrecheck{}
}

func runStressPair(spec stressSpec, delayStrat, costStrat engine.Strategy) (stressOutcome, stressOutcome) {
	var delayOut, costOut stressOutcome
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		delayOut = runWithOptionalHoldout(spec.stream, delayStrat, spec.delayCfg, spec.hold)
	}()
	if spec.scaleErr == nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			costOut = runWithOptionalHoldout(spec.stream, costStrat, spec.costCfg, spec.hold)
		}()
	}
	wg.Wait()
	return delayOut, costOut
}

func checkDelayStressOutcome(delayCfg engine.RunConfig, out stressOutcome, window terminalWindow) (int64, holdoutPrecheck) {
	if out.err != nil {
		return 0, holdoutPrecheck{
			summary:        "+1 bar entry delay run failed",
			counterexample: fmt.Sprintf("+1 bar delay run error: %v", out.err),
			runErr:         out.err,
		}
	}
	p2 := judgeRealFillsAndFreshMarks(out.res, window)
	if !p2.Passed {
		return 0, holdoutPrecheck{
			summary:        "+1 bar entry delay run failed accounting/mark check",
			counterexample: fmt.Sprintf("+1 bar delay P2 failed: %s (%s)", p2.Summary, p2.Counterexample),
		}
	}
	if len(out.res.Fills) == 0 {
		return 0, holdoutPrecheck{
			summary:        "+1 bar entry delay run executed zero fills",
			counterexample: "+1 bar delay run has 0 fills",
		}
	}
	excess := finalEquityTicksOf(delayCfg, out.res.EquityCurve) - computeRiskFreeEnd(delayCfg, out.res.EquityCurve)
	if excess <= 0 {
		return 0, holdoutPrecheck{
			summary:        "edge collapses under +1 bar entry delay",
			counterexample: fmt.Sprintf("delay+1 excess=%s <= 0", fixed.FormatDecimal(excess)),
		}
	}
	return excess, holdoutPrecheck{}
}

func checkCostStressOutcome(costCfg engine.RunConfig, scaleErr error, out stressOutcome, window terminalWindow) (int64, holdoutPrecheck) {
	if scaleErr != nil {
		return 0, holdoutPrecheck{
			summary:        "invalid 2x friction schedule",
			counterexample: fmt.Sprintf("2x cost scale error: %v", scaleErr),
		}
	}
	if out.err != nil {
		return 0, holdoutPrecheck{
			summary:        "2x friction stress run failed",
			counterexample: fmt.Sprintf("2x cost run error: %v", out.err),
			runErr:         out.err,
		}
	}
	p2 := judgeRealFillsAndFreshMarks(out.res, window)
	if !p2.Passed {
		return 0, holdoutPrecheck{
			summary:        "2x friction stress run failed accounting/mark check",
			counterexample: fmt.Sprintf("2x cost P2 failed: %s (%s)", p2.Summary, p2.Counterexample),
		}
	}
	if len(out.res.Fills) == 0 {
		return 0, holdoutPrecheck{
			summary:        "2x friction stress run executed zero fills",
			counterexample: "2x cost run has 0 fills",
		}
	}
	excess := finalEquityTicksOf(costCfg, out.res.EquityCurve) - computeRiskFreeEnd(costCfg, out.res.EquityCurve)
	if excess <= 0 {
		return 0, holdoutPrecheck{
			summary:        "edge collapses under 2x friction stress",
			counterexample: fmt.Sprintf("2x_cost excess=%s <= 0", fixed.FormatDecimal(excess)),
		}
	}
	return excess, holdoutPrecheck{}
}
