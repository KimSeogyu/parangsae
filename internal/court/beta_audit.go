package court

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func judgeBetaAudit(req TrialRequest, ctx judgeContext, v *Verdict, baseRes *engine.RunResult) {
	p1 := judgeCausality(ctx.devStream, req.StrategyFactory, ctx.devCfg, baseRes)
	p2 := judgeRealFillsAndFreshMarks(baseRes, terminalWindowOf(ctx.devStream))
	p3, em := judgeBetaAuditP3(ctx.devStream, req.StrategyFactory, ctx.devCfg, baseRes)
	p4, metrics := judgeBetaAuditP4(req, ctx, baseRes)
	v.Propositions = [4]Proposition{p1, p2, p3, p4}
	v.NetExcessTicks = em.netExcess
	v.RiskFreeEndTicks = em.rfEnd
	v.FinalEquityTicks = em.finalEq
	v.Appendix = buildAppendix(*baseRes, ctx.devCfg.IdleCashRateBps, max(1, v.CumulativeTrialsM))
	v.AuditMetrics = metrics
	if p1.Passed && p2.Passed && p3.Passed && p4.Passed {
		v.Status = StatusAuditPass
		return
	}
	v.Status = StatusAuditFail
}

func judgeBetaAuditP3(stream *timeline.Stream, factory func() engine.Strategy, cfg engine.RunConfig, baseRes *engine.RunResult) (Proposition, edgeMetrics) {
	prop := Proposition{
		Index: 3,
		Name:  "Portfolio Survival (Delay & 2x Cost)",
	}
	rfEnd := computeRiskFreeEnd(cfg, baseRes.EquityCurve)
	finalEq := finalEquityTicksOf(cfg, baseRes.EquityCurve)
	em := edgeMetrics{netExcess: finalEq - rfEnd, rfEnd: rfEnd, finalEq: finalEq}
	if len(baseRes.Fills) == 0 {
		prop.Summary = "zero fills executed"
		prop.Counterexample = "nothing traded, so there is no portfolio to audit: " + explainZeroFills(baseRes)
		return prop, em
	}
	if finalEq <= 0 {
		prop.Summary = "non-positive final equity"
		prop.Counterexample = fmt.Sprintf("final=%s <= 0", fixed.FormatDecimal(finalEq))
		return prop, em
	}
	delayEq, costEq, fail := evaluateBetaAuditStress(stream, factory, cfg)
	if fail.summary != "" {
		prop.Summary = fail.summary
		prop.Counterexample = fail.counterexample
		return prop, em
	}
	prop.Passed = true
	prop.Summary = fmt.Sprintf("final=%s > 0; survives +1bar(%s), 2x_cost(%s)",
		fixed.FormatDecimal(finalEq),
		fixed.FormatDecimal(delayEq),
		fixed.FormatDecimal(costEq),
	)
	return prop, em
}

func explainZeroFills(res *engine.RunResult) string {
	if len(res.EquityCurve) == 0 {
		return "the stream has no data in the audited period"
	}
	if len(res.RejectedOrders) > 0 {
		byReason := make(map[string]int)
		for _, order := range res.RejectedOrders {
			byReason[order.Reason]++
		}
		reasons := slices.Sorted(maps.Keys(byReason))
		top := slices.MaxFunc(reasons, func(a, b string) int { return cmp.Compare(byReason[a], byReason[b]) })
		return fmt.Sprintf("rejected orders: %d, most often for %q (%d)", len(res.RejectedOrders), top, byReason[top])
	}
	sent := 0
	for _, decision := range res.Decisions {
		sent += len(decision.Orders)
	}
	if sent == 0 {
		return "the strategy sent no order"
	}
	return fmt.Sprintf("orders sent: %d, but the stream ended before any could fill", sent)
}

func evaluateBetaAuditStress(stream *timeline.Stream, factory func() engine.Strategy, cfg engine.RunConfig) (int64, int64, holdoutPrecheck) {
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
	spec := stressSpec{stream: stream, cfg: cfg, scaleErr: scaleErr, delayCfg: delayCfg, costCfg: costCfg}
	delayOut, costOut := runStressPair(spec, delayStrat, costStrat)
	window := terminalWindowOf(activeWindowStreamForMode(stream, cfg, false))
	delayEq, fail := checkBetaStressOutcome(betaStressCheck{
		label: "+1 bar entry delay", cfg: delayCfg, out: delayOut, window: window,
	})
	if fail.summary != "" {
		return 0, 0, fail
	}
	costEq, fail := checkBetaStressOutcome(betaStressCheck{
		label: "2x friction stress", cfg: costCfg, prepErr: scaleErr, out: costOut, window: window,
	})
	if fail.summary != "" {
		return 0, 0, fail
	}
	return delayEq, costEq, holdoutPrecheck{}
}

type betaStressCheck struct {
	label   string
	cfg     engine.RunConfig
	prepErr error
	out     stressOutcome
	window  terminalWindow
}

func checkBetaStressOutcome(sc betaStressCheck) (int64, holdoutPrecheck) {
	if sc.prepErr != nil {
		return 0, holdoutPrecheck{
			summary:        fmt.Sprintf("invalid %s schedule", sc.label),
			counterexample: fmt.Sprintf("%s error: %v", sc.label, sc.prepErr),
		}
	}
	if sc.out.err != nil {
		return 0, holdoutPrecheck{
			summary:        fmt.Sprintf("%s run failed", sc.label),
			counterexample: fmt.Sprintf("%s error: %v", sc.label, sc.out.err),
		}
	}
	p2 := judgeRealFillsAndFreshMarks(sc.out.res, sc.window)
	if !p2.Passed {
		return 0, holdoutPrecheck{
			summary:        fmt.Sprintf("%s run failed accounting/mark check", sc.label),
			counterexample: fmt.Sprintf("%s P2 failed: %s (%s)", sc.label, p2.Summary, p2.Counterexample),
		}
	}
	if len(sc.out.res.Fills) == 0 {
		return 0, holdoutPrecheck{
			summary:        fmt.Sprintf("%s run executed zero fills", sc.label),
			counterexample: fmt.Sprintf("%s: %s", sc.label, explainZeroFills(sc.out.res)),
		}
	}
	finalEq := finalEquityTicksOf(sc.cfg, sc.out.res.EquityCurve)
	if finalEq <= 0 {
		return 0, holdoutPrecheck{
			summary:        fmt.Sprintf("equity collapses under %s", sc.label),
			counterexample: fmt.Sprintf("%s final=%s <= 0", sc.label, fixed.FormatDecimal(finalEq)),
		}
	}
	return finalEq, holdoutPrecheck{}
}
