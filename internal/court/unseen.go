package court

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/eval"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func buildDevRefutedP4(preOK bool, preProp Proposition, hasHoldoutStream bool) Proposition {
	if !preOK {
		return preProp
	}
	if !hasHoldoutStream {
		return Proposition{
			Index:          4,
			Name:           "Unseen Proof (Prereg + Sealed Holdout)",
			Summary:        "missing holdout stream",
			Counterexample: "holdout_stream is nil",
		}
	}
	return Proposition{
		Index:          4,
		Name:           "Unseen Proof (Prereg + Sealed Holdout)",
		Summary:        "holdout remained sealed because development propositions failed",
		Counterexample: "dev refutation blocked holdout unlock",
	}
}

func judgeSealedDevP4(req TrialRequest, effectiveM int, devAppendix eval.AppendixStats, pre holdoutPrecheck) p4Result {
	p4, preOK := checkDevP4Preconditions(req, effectiveM, devAppendix, pre)
	if preOK {
		p4.Summary = fmt.Sprintf("dev gates passed at M=%d (DSR=%.4f); holdout sealed and not evaluated", effectiveM, devAppendix.DSR)
	}
	return p4Result{prop: p4, appendix: devAppendix, effectiveM: effectiveM, sealedDevPass: preOK}
}

func evaluateP4(req TrialRequest, ctx judgeContext, baseRes *engine.RunResult, devProps [3]Proposition) (p4Result, error) {
	effectiveM := req.CumulativeTrialsM
	devAppendix := buildAppendix(*baseRes, ctx.devCfg.IdleCashRateBps, effectiveM)
	if !req.UnlockHoldout || ctx.trialLog.path == "" {
		return judgeSealedDevP4(req, effectiveM, devAppendix, ctx.pre), nil
	}
	preProp, preOK := checkDevP4Preconditions(req, effectiveM, devAppendix, ctx.pre)
	devAllOK := devProps[0].Passed && devProps[1].Passed && devProps[2].Passed && preOK && req.HoldoutStream != nil
	if devAllOK {
		preProp, preOK = checkDevP4Preconditions(req, effectiveM, devAppendix, checkHoldoutReplay(req, ctx.devStream))
		devAllOK = preOK
	}
	if !devAllOK {
		m, anchor, recErr := recordDevRefuted(req, ctx)
		if recErr != nil {
			return p4Result{}, recErr
		}
		devAppendix = buildAppendix(*baseRes, ctx.devCfg.IdleCashRateBps, m)
		p4 := buildDevRefutedP4(preOK, preProp, req.HoldoutStream != nil)
		return p4Result{prop: p4, appendix: devAppendix, effectiveM: m, anchor: anchor}, nil
	}
	m, anchor, recErr := recordHoldoutUnlocked(ctx)
	if recErr != nil {
		return p4Result{}, recErr
	}
	devAppendix = buildAppendix(*baseRes, ctx.devCfg.IdleCashRateBps, m)
	p4, hm := judgeUnseenProof(req, m, devAppendix, ctx.pre)
	return p4Result{
		prop: p4, holdMetrics: hm, appendix: devAppendix, effectiveM: m,
		anchor: anchor, holdoutStreamSHA256: ctx.streamDigest, holdoutUnlocked: true,
	}, nil
}

func checkDevP4Preconditions(req TrialRequest, effectiveM int, devAppendix eval.AppendixStats, pre holdoutPrecheck) (Proposition, bool) {
	prop := Proposition{
		Index: 4,
		Name:  "Unseen Proof (Prereg + Sealed Holdout)",
	}
	if fail, hasFail := checkDevP4Metadata(req, effectiveM); hasFail {
		prop.Summary = fail.summary
		prop.Counterexample = fail.counterexample
		return prop, false
	}
	if req.UnlockHoldout && !pre.ok {
		prop.Summary = pre.summary
		prop.Counterexample = pre.counterexample
		return prop, false
	}
	if devAppendix.DSR < MinDeflatedSharpeProb {
		prop.Summary = fmt.Sprintf("deflated sharpe DSR=%.4f < %.2f at M=%d", devAppendix.DSR, MinDeflatedSharpeProb, effectiveM)
		prop.Counterexample = fmt.Sprintf("DSR=%.4f below threshold %.2f", devAppendix.DSR, MinDeflatedSharpeProb)
		return prop, false
	}
	return prop, true
}

func checkDevP4Metadata(req TrialRequest, effectiveM int) (holdoutPrecheck, bool) {
	if req.Config.HoldoutStart.IsZero() {
		return holdoutPrecheck{summary: "HoldoutStart date required", counterexample: "HoldoutStart is zero"}, true
	}
	if strings.TrimSpace(req.PreregSHA256) == "" {
		return holdoutPrecheck{summary: "missing preregistration sha256", counterexample: "prereg_sha256 is empty"}, true
	}
	if strings.TrimSpace(req.HypothesisID) == "" {
		return holdoutPrecheck{summary: "missing hypothesis id", counterexample: "hypothesis_id is empty"}, true
	}
	if effectiveM < 1 {
		return holdoutPrecheck{summary: "trial counter M missing", counterexample: fmt.Sprintf("M=%d < 1", effectiveM)}, true
	}
	if req.MaxTrialsM < 0 {
		return holdoutPrecheck{summary: "invalid negative max_trials_m", counterexample: fmt.Sprintf("max_trials_m=%d < 0", req.MaxTrialsM)}, true
	}
	if req.MaxTrialsM > 0 && effectiveM > req.MaxTrialsM {
		return holdoutPrecheck{
			summary:        "trial budget M exceeded prereg cap",
			counterexample: fmt.Sprintf("M=%d > max_trials_m=%d", effectiveM, req.MaxTrialsM),
		}, true
	}
	return holdoutPrecheck{}, false
}

func judgeUnseenProof(req TrialRequest, effectiveM int, devAppendix eval.AppendixStats, pre holdoutPrecheck) (Proposition, *HoldoutMetrics) {
	prop, ok := checkDevP4Preconditions(req, effectiveM, devAppendix, pre)
	if !ok {
		return prop, nil
	}
	hold := holdoutRefOf(req)
	holdRes, err := runHoldoutBase(req, hold, req.StrategyFactory())
	if err != nil {
		prop.Summary = err.summary
		prop.Counterexample = err.counterexample
		return prop, nil
	}
	return evaluateHoldoutRun(holdoutEvalSpec{
		req:         req,
		hold:        hold,
		holdRes:     holdRes,
		effectiveM:  effectiveM,
		devAppendix: devAppendix,
	}, prop)
}

type holdoutEvalSpec struct {
	req         TrialRequest
	hold        holdoutRef
	holdRes     *engine.RunResult
	effectiveM  int
	devAppendix eval.AppendixStats
}

func holdoutRefOf(req TrialRequest) holdoutRef {
	return holdoutRef{
		prereg: strings.TrimSpace(req.PreregSHA256),
		hyp:    strings.TrimSpace(req.HypothesisID),
	}
}

func runHoldoutBase(req TrialRequest, hold holdoutRef, strat engine.Strategy) (*engine.RunResult, *holdoutPrecheck) {
	sess, err := openSingleUseHoldoutSession(hold.prereg, hold.hyp)
	if err != nil {
		return nil, &holdoutPrecheck{summary: "holdout session open failed", counterexample: err.Error()}
	}
	defer sess.Close()
	holdCfg := req.Config
	holdCfg.HoldoutStart = req.Config.HoldoutStart
	holdCfg.StopAfterDecision = timeline.DecisionTime{}
	holdCfg.AuthorizeHoldout(sess)
	holdRes, err := engine.Run(req.HoldoutStream, strat, holdCfg)
	if err != nil {
		return nil, &holdoutPrecheck{summary: "holdout run failed", counterexample: err.Error()}
	}
	return holdRes, nil
}

func evaluateHoldoutRun(spec holdoutEvalSpec, prop Proposition) (Proposition, *HoldoutMetrics) {
	baseHoldCfg := spec.req.Config
	baseHoldCfg.HoldoutStart = spec.req.Config.HoldoutStart
	baseHoldCfg.StopAfterDecision = timeline.DecisionTime{}
	holdWin := activeWindowStreamForMode(spec.req.HoldoutStream, baseHoldCfg, true)
	h1, causalityRunErr := judgeCausalityWithHoldout(causalityRunSpec{
		winStream: holdWin,
		cfg:       baseHoldCfg,
		hold:      spec.hold,
	}, spec.req.StrategyFactory, spec.holdRes)
	h2 := judgeRealFillsAndFreshMarks(spec.holdRes, terminalWindowOf(holdWin))
	h3, em := judgeRealEdgeAndFragilityWithHoldout(edgeRunSpec{
		stream: spec.req.HoldoutStream,
		cfg:    baseHoldCfg,
		hold:   spec.hold,
	}, spec.req.StrategyFactory, spec.holdRes)
	hm := &HoldoutMetrics{
		Evaluated:        causalityRunErr == nil && em.runErr == nil,
		NetExcessTicks:   em.netExcess,
		RiskFreeEndTicks: em.rfEnd,
		FinalEquityTicks: em.finalEq,
		Appendix:         buildAppendix(*spec.holdRes, baseHoldCfg.IdleCashRateBps, spec.effectiveM),
	}
	if summary, ce, failed := firstHoldoutPropFailure([3]Proposition{h1, h2, h3}, hm.Appendix.DSR, spec.effectiveM); failed {
		prop.Summary = summary
		prop.Counterexample = ce
		return prop, hm
	}
	prop.Passed = true
	prop.Summary = fmt.Sprintf("single-shot holdout PROVEN (M=%d, DSR=%.4f, holdout_DSR=%.4f, prereg=%s, excess=%s)", spec.effectiveM, spec.devAppendix.DSR, hm.Appendix.DSR, spec.hold.prereg[:min(8, len(spec.hold.prereg))], fixed.FormatDecimal(em.netExcess))
	return prop, hm
}

func firstHoldoutPropFailure(props [3]Proposition, holdDSR float64, effectiveM int) (string, string, bool) {
	if !props[0].Passed {
		return "holdout failed causality", props[0].Counterexample, true
	}
	if !props[1].Passed {
		return "holdout failed conservation", props[1].Counterexample, true
	}
	if !props[2].Passed {
		return "holdout failed real edge & fragility", props[2].Counterexample, true
	}
	if holdDSR < MinDeflatedSharpeProb {
		return fmt.Sprintf("holdout deflated sharpe DSR=%.4f < %.2f at M=%d", holdDSR, MinDeflatedSharpeProb, effectiveM),
			fmt.Sprintf("holdout DSR=%.4f below threshold %.2f at M=%d", holdDSR, MinDeflatedSharpeProb, effectiveM),
			true
	}
	return "", "", false
}

func buildAppendix(res engine.RunResult, idleRateBps fixed.Bps, trialsM int) eval.AppendixStats {
	st := eval.AppendixStats{
		TotalTrades:   len(res.TradePnLs),
		RejectedCount: len(res.RejectedOrders),
	}
	posPnLs := make([]float64, 0, len(res.TradePnLs))
	for _, tr := range res.TradePnLs {
		if tr.NetPnL.Ticks() > 0 {
			st.WinningTrades++
			posPnLs = append(posPnLs, float64(tr.NetPnL.Ticks())/float64(fixed.Scale))
		}
	}
	if st.TotalTrades > 0 {
		st.WinRate = float64(st.WinningTrades) / float64(st.TotalTrades)
	}
	st.PnLHHI = eval.HHI(posPnLs)
	n := len(res.EquityCurve)
	eq := make([]float64, n)
	dates := make([]timeline.Date, n)
	equityTicks := make([]int64, n)
	for i, pt := range res.EquityCurve {
		dates[i] = pt.Date
		equityTicks[i] = pt.Equity.Ticks()
		eq[i] = float64(pt.Equity.Ticks()) / float64(fixed.Scale)
	}
	if mdd, err := eval.MaxDrawdown(eq); err == nil {
		st.MaxDrawdown = mdd
	}
	if len(res.Fills) > 0 {
		excess, periodsPerYear := eval.DailyExcessReturns(dates, equityTicks, idleRateBps)
		if len(excess) >= 2 && periodsPerYear > 0 {
			st.AnnualSharpe = eval.AnnualizedSharpe(excess, periodsPerYear)
			st.DSR = eval.DSR(excess, max(1, trialsM), 0)
		}
	}
	return st
}
