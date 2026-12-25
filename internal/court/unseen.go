package court

import (
	"context"
	"fmt"
	"strconv"

	"github.com/KimSeogyu/parangsae/internal/eval"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
)

func evaluateAlphaP4AndFinalize(ctx context.Context, ec *evalContext, baseRes runtime.RunResult, devProps [3]forward.PropositionSummary) (Verdict, error) {
	devEval := evaluateCurveDSR(ec, baseRes, ec.effectiveM, true)
	ec.devPeriodsPerYear = devEval.ret.PeriodsPerYear
	devMetrics, err := formatReceiptMetrics(baseRes, devEval.dsr, ec.devInitReporting)
	if err != nil {
		return Verdict{}, err
	}
	devAllOK := devProps[0].Passed && devProps[1].Passed && devProps[2].Passed && devEval.preOK

	if !ec.req.UnlockHoldout || ec.req.TrialLog.IsZero() {
		return finalizeDevOnlyVerdict(devOnlyInput{
			ec: ec, baseRes: baseRes, devProps: devProps,
			devEval: devEval, devMetrics: devMetrics, devAllOK: devAllOK,
		})
	}
	if !devAllOK {
		return finalizeDevRefutedOnUnlock(devOnlyInput{
			ec: ec, baseRes: baseRes, devProps: devProps,
			devEval: devEval, devMetrics: devMetrics,
		})
	}
	return runAndFinalizeHoldout(ctx, holdoutEvalInput{
		ec: ec, baseRes: baseRes, devProps: devProps,
		devMetrics: devMetrics, devSRStr: devEval.devSRStr,
	})
}

func parseSRStrings(raw []string) []float64 {
	out := make([]float64, 0, len(raw))
	for _, s := range raw {
		if v, err := strconv.ParseFloat(s, 64); err == nil {
			out = append(out, v)
		}
	}
	return out
}

func evaluateCurveDSR(ec *evalContext, res runtime.RunResult, trialsM int, includeCurrentInVar bool) devEvalOutcome {
	p4 := forward.PropositionSummary{ID: "P4"}
	if hasBankruptcyOrNonPosCurve(res) {
		p4.Summary = "bankruptcy or non-positive equity"
		p4.Counterexample = "equity <= 0 or liquidation/bankruptcy triggered"
		return devEvalOutcome{p4: p4}
	}
	ret, retErr := eval.ReturnsFromCurve(res.EquityCurve, ec.req.EvalReturnInterval, ec.cal)
	if retErr != nil || res.FillCount == 0 {
		p4.Summary = fmt.Sprintf("insufficient return observations (fills=%d, err=%v)", res.FillCount, retErr)
		p4.Counterexample = p4.Summary
		return devEvalOutcome{ret: ret, p4: p4}
	}
	dsr1, err := eval.ComputeHACDSR(ret, 1, 0, 0)
	if err != nil {
		p4.Summary = "failed to compute Sharpe statistics"
		p4.Counterexample = err.Error()
		return devEvalOutcome{ret: ret, p4: p4}
	}
	devSRStr := ""
	srs := append([]float64(nil), ec.priorDevSRs...)
	if eval.SampleStd(ret.ExcessValues) > 0 {
		if s, err := eval.FormatStatFloat(dsr1.AnnualSharpe); err == nil {
			devSRStr = s
			if includeCurrentInVar {
				srs = append(srs, dsr1.AnnualSharpe)
			}
		}
	}
	srVar, sampleN := eval.EmpiricalSRVariance(srs)
	dsrRes, err := eval.ComputeHACDSR(ret, max(1, trialsM), srVar, sampleN)
	if err != nil {
		p4.Summary = "failed to compute HAC-DSR"
		p4.Counterexample = err.Error()
		return devEvalOutcome{ret: ret, p4: p4, devSRStr: devSRStr, srVar: srVar, sampleN: sampleN}
	}
	preOK := checkDevP4Threshold(&p4, ec, dsrRes, trialsM)
	return devEvalOutcome{ret: ret, dsr: dsrRes, p4: p4, preOK: preOK, devSRStr: devSRStr, srVar: srVar, sampleN: sampleN}
}

func hasBankruptcyOrNonPosCurve(res runtime.RunResult) bool {
	if len(res.BankruptRealms) > 0 || res.LiquidationCount > 0 {
		return true
	}
	for _, pt := range res.EquityCurve {
		if pt.Equity.Sign() <= 0 {
			return true
		}
	}
	return false
}

func checkDevP4Threshold(p4 *forward.PropositionSummary, ec *evalContext, dsr eval.DSRResult, trialsM int) bool {
	if !ec.req.TrialLog.IsZero() && ec.preregSHA == "" {
		p4.Summary = "missing preregistration sha256"
		p4.Counterexample = "prereg_sha256 is empty"
		return false
	}
	if !ec.req.TrialLog.IsZero() && ec.hyp == "" {
		p4.Summary = "missing hypothesis id"
		p4.Counterexample = "hypothesis_id is empty"
		return false
	}
	if dsr.DSR < MinDeflatedSharpeProb {
		p4.Summary = fmt.Sprintf("deflated sharpe DSR=%.4f < %.2f at M=%d", dsr.DSR, MinDeflatedSharpeProb, trialsM)
		p4.Counterexample = fmt.Sprintf("DSR=%.4f below threshold %.2f", dsr.DSR, MinDeflatedSharpeProb)
		return false
	}
	p4.Summary = fmt.Sprintf("dev gates passed at M=%d (DSR=%.4f); holdout sealed and not evaluated", trialsM, dsr.DSR)
	return true
}

func finalizeDevOnlyVerdict(in devOnlyInput) (Verdict, error) {
	status := StatusRefuted
	rowStatus := "DEV_REFUTED"
	if in.devAllOK {
		if !in.ec.req.TrialLog.IsZero() && in.ec.req.TrialLog.IsCanonical() {
			status = StatusDevPass
			rowStatus = StatusDevPass
		} else {
			status = StatusUncountedPass
			rowStatus = StatusUncountedPass
		}
	}
	var anchor *forward.TrialLogAnchor
	if !in.ec.req.TrialLog.IsZero() {
		a, err := recordTrialRow1(in.ec, rowStatus, in.devEval.devSRStr, false)
		if err != nil {
			return Verdict{}, err
		}
		anchor = &a
	}
	props := []forward.PropositionSummary{in.devProps[0], in.devProps[1], in.devProps[2], in.devEval.p4}
	payload := buildReceiptPayload(receiptPayloadInput{
		ec: in.ec, status: status, props: props, metrics: in.devMetrics, anchor: anchor,
	})
	return Verdict{
		Status: status, Propositions: props, Metrics: in.devMetrics,
		Receipt: unsignedReceipt(payload), DevEquityCurve: in.baseRes.EquityCurve,
		UnderlyingPnL: in.baseRes.UnderlyingPnL, FirstFillUs: in.baseRes.FirstFillUs,
		RejectedCount: in.baseRes.RejectedCount, PeriodsPerYear: in.devEval.ret.PeriodsPerYear,
		AssetClassAnnualSRVar: in.devEval.srVar, AssetClassSRSampleCount: in.devEval.sampleN,
		QuarantinedDisclosures: payload.QuarantinedDisclosures,
	}, nil
}

func finalizeDevRefutedOnUnlock(in devOnlyInput) (Verdict, error) {
	a, err := recordTrialRow1(in.ec, "DEV_REFUTED", in.devEval.devSRStr, false)
	if err != nil {
		return Verdict{}, err
	}
	if in.devEval.p4.Counterexample == "" {
		in.devEval.p4.Summary = "holdout remained sealed because development propositions failed"
		in.devEval.p4.Counterexample = "dev refutation blocked holdout unlock"
	}
	props := []forward.PropositionSummary{in.devProps[0], in.devProps[1], in.devProps[2], in.devEval.p4}
	payload := buildReceiptPayload(receiptPayloadInput{
		ec: in.ec, status: StatusRefuted, props: props, metrics: in.devMetrics, anchor: &a,
	})
	return Verdict{
		Status: StatusRefuted, Propositions: props, Metrics: in.devMetrics,
		Receipt: unsignedReceipt(payload), DevEquityCurve: in.baseRes.EquityCurve,
		UnderlyingPnL: in.baseRes.UnderlyingPnL, FirstFillUs: in.baseRes.FirstFillUs,
		RejectedCount: in.baseRes.RejectedCount, PeriodsPerYear: in.devEval.ret.PeriodsPerYear,
		AssetClassAnnualSRVar: in.devEval.srVar, AssetClassSRSampleCount: in.devEval.sampleN,
		QuarantinedDisclosures: payload.QuarantinedDisclosures,
	}, nil
}

func runAndFinalizeHoldout(ctx context.Context, in holdoutEvalInput) (Verdict, error) {
	anchor, err := recordTrialRow1(in.ec, "HOLDOUT_UNLOCKED", in.devSRStr, true)
	if err != nil {
		return Verdict{}, err
	}
	updatedLog, err := forward.ReadTrialLog(in.ec.req.TrialLog.path)
	if err != nil {
		return Verdict{}, err
	}
	in.ec.effectiveM = forward.CountByAssetClass(updatedLog, in.ec.req.AssetClass, anchor.TrialSeq)
	in.ec.priorDevSRs = parseSRStrings(forward.ValidDevSRStrings(updatedLog, in.ec.req.AssetClass, anchor.TrialSeq))

	hold := holdoutRef{
		prereg: in.ec.preregSHA, hyp: in.ec.hyp, assetClass: in.ec.req.AssetClass,
		manifestPath: in.ec.req.HoldoutManifestPath, manifestSHA: in.ec.holdMeta.ManifestSHA256,
	}
	return executeAndRecordHoldout(ctx, in, anchor, hold)
}

func executeAndRecordHoldout(ctx context.Context, in holdoutEvalInput, anchor forward.TrialLogAnchor, hold holdoutRef) (Verdict, error) {
	ec := in.ec
	rawIt, openErr := openFactSource(ec.req, hold)
	var holdRes runtime.RunResult
	var baseErr error
	var fxCap *fxCaptureIterator
	if openErr != nil {
		baseErr = openErr
	} else {
		guardIt, gErr := newHoldoutGuardIterator(rawIt, holdoutGuardSpec{
			ac: ec.req.AssetClass, start: ec.req.HoldoutStart, end: ec.req.HoldoutEnd, devRcepts: ec.devMeta.DisclosureRceptNos,
		})
		if gErr != nil {
			_ = rawIt.Close()
			baseErr = gErr
		} else {
			fxCap = newFXCaptureIterator(guardIt, ec.holdMeta.Interner, ec.cal, ec.req.EvalReturnInterval)
			holdRes, baseErr = runtime.Run(ctx, ec.holdCfg, fxCap, ec.req.StrategyFactory())
		}
	}
	if baseErr != nil {
		return recordHoldoutNotEvaluatedWithMetrics(holdoutSkipInput{
			in: in, anchor: anchor, summary: "holdout run failed", ce: baseErr.Error(),
		})
	}
	initRep, fxErr := computeInitialCapitalReporting(ec.req, fxCap.capturedRates())
	if fxErr != nil {
		return recordHoldoutNotEvaluatedWithMetrics(holdoutSkipInput{
			in: in, anchor: anchor, summary: "holdout initial capital FX conversion failed", ce: fxErr.Error(),
		})
	}
	ec.holdInitReporting = initRep
	return evaluateHoldoutSubruns(ctx, holdoutSubrunInput{
		in: in, anchor: anchor, hold: hold, holdRes: holdRes,
	})
}

type holdoutSubrunInput struct {
	in      holdoutEvalInput
	anchor  forward.TrialLogAnchor
	hold    holdoutRef
	holdRes runtime.RunResult
}

func evaluateHoldoutSubruns(ctx context.Context, s holdoutSubrunInput) (Verdict, error) {
	in, anchor, hold, holdRes := s.in, s.anchor, s.hold, s.holdRes
	ec := in.ec
	h1, h1Err := judgeCausality(ctx, causalityRunSpec{req: ec.req, cfg: ec.holdCfg, hold: hold}, holdRes)
	h2 := judgeRealFillsAndFreshMarks(TrackAlpha, ec.holdCfg, holdRes)
	h3, em := judgeRealEdgeAndFragility(ctx, edgeRunSpec{req: ec.req, cfg: ec.holdCfg, hold: hold, initReporting: ec.holdInitReporting}, holdRes)
	hEval := evaluateCurveDSR(ec, holdRes, ec.effectiveM, false)
	holdMetrics, err := formatReceiptMetrics(holdRes, hEval.dsr, ec.holdInitReporting)
	if err != nil {
		return Verdict{}, err
	}
	if h1Err != nil || em.runErr != nil {
		ce := h1.Counterexample
		if em.runErr != nil {
			ce = h3.Counterexample
		}
		return recordHoldoutNotEvaluatedWithMetrics(holdoutSkipInput{
			in: in, anchor: anchor, holdMetrics: &holdMetrics, summary: "holdout rerun failed", ce: ce,
		})
	}
	return finalizeEvaluatedHoldout(holdFinalizeInput{
		in: in, anchor: anchor, holdProps: [3]forward.PropositionSummary{h1, h2, h3},
		hEval: hEval, holdMetrics: holdMetrics,
	})
}

func finalizeEvaluatedHoldout(hf holdFinalizeInput) (Verdict, error) {
	ec := hf.in.ec
	p4 := hf.hEval.p4
	allOK := hf.holdProps[0].Passed && hf.holdProps[1].Passed && hf.holdProps[2].Passed && hf.hEval.preOK
	status := StatusRefuted
	if allOK {
		status = StatusProvenValid
		p4.Passed = true
		p4.Summary = fmt.Sprintf("single-shot holdout PROVEN (M=%d, DSR=%.4f, prereg=%s, excess=%s)",
			ec.effectiveM, hf.hEval.dsr.DSR, ec.preregSHA[:min(8, len(ec.preregSHA))], hf.holdMetrics.NetExcess)
		p4.Counterexample = ""
	} else {
		p4.Summary, p4.Counterexample = firstHoldoutFailSummary(hf.holdProps, p4)
	}
	props := []forward.PropositionSummary{hf.in.devProps[0], hf.in.devProps[1], hf.in.devProps[2], p4}
	payload := buildReceiptPayload(receiptPayloadInput{
		ec: ec, status: status, props: props, metrics: hf.in.devMetrics,
		holdMetrics: &hf.holdMetrics, anchor: &hf.anchor, isHoldout: true,
	})
	signed, err := signAndCloseHoldoutResult(holdoutSignInput{
		in: hf.in, anchor: hf.anchor, holdMetrics: hf.holdMetrics, status: status, payload: payload,
	})
	if err != nil {
		return Verdict{}, err
	}
	return Verdict{
		Status: status, Propositions: props, Metrics: hf.in.devMetrics,
		HoldoutMetrics: &hf.holdMetrics, Receipt: signed,
		DevEquityCurve: hf.in.baseRes.EquityCurve, UnderlyingPnL: hf.in.baseRes.UnderlyingPnL,
		FirstFillUs: hf.in.baseRes.FirstFillUs, RejectedCount: hf.in.baseRes.RejectedCount,
		PeriodsPerYear: hf.hEval.ret.PeriodsPerYear, AssetClassAnnualSRVar: hf.hEval.srVar,
		AssetClassSRSampleCount: hf.hEval.sampleN, QuarantinedDisclosures: payload.QuarantinedDisclosures,
	}, nil
}
