package court

import (
	"strings"
	"time"

	"parangsae/internal/engine"
	"parangsae/internal/eval"
	"parangsae/internal/forward"
	"parangsae/internal/timeline"
)

type judgeContext struct {
	trialLogPath    string
	hyp             string
	prereg          string
	trialDate       string
	strategyName    string
	devStream       *timeline.Stream
	devCfg          engine.RunConfig
	pre             holdoutPrecheck
	holdoutSHA      string
	streamDigest    string
	holdoutStartISO string
	holdFirstDate   string
	holdLastDate    string
}

type p4Result struct {
	prop        Proposition
	holdMetrics *HoldoutMetrics
	appendix    eval.AppendixStats
	effectiveM  int
}

func validateJudgeRequest(req TrialRequest) (engine.Strategy, error) {
	if req.Config.HoldoutStart.IsZero() {
		return nil, ErrMissingHoldoutStart
	}
	if req.Stream == nil {
		return nil, ErrMissingStream
	}
	if req.StrategyFactory == nil {
		return nil, ErrMissingStrategy
	}
	baseStrat := req.StrategyFactory()
	if baseStrat == nil {
		return nil, ErrMissingStrategy
	}
	if err := validateTrialLogFields(req); err != nil {
		return nil, err
	}
	if err := req.Config.Costs.Validate(); err != nil {
		return nil, err
	}
	if req.Config.FillDelayBars < 1 {
		return nil, engine.ErrInvalidDelay
	}
	return baseStrat, nil
}

func validateTrialLogFields(req TrialRequest) error {
	trialLogPath := strings.TrimSpace(req.TrialLogPath)
	if req.UnlockHoldout && trialLogPath == "" {
		return ErrMissingTrialLog
	}
	if trialLogPath == "" {
		return nil
	}
	if strings.TrimSpace(req.HypothesisID) == "" {
		return ErrMissingHypothesis
	}
	if strings.TrimSpace(req.PreregSHA256) == "" {
		return forward.ErrMissingPrereg
	}
	return nil
}

func prepareJudgeContext(req *TrialRequest, baseStrat engine.Strategy) judgeContext {
	trialDate := strings.TrimSpace(req.Date)
	if trialDate == "" {
		trialDate = time.Now().UTC().Format("2006-01-02")
	}
	devStream := engine.FilterDevStream(req.Stream, req.Config.HoldoutStart)
	ctx := judgeContext{
		trialLogPath:    strings.TrimSpace(req.TrialLogPath),
		hyp:             strings.TrimSpace(req.HypothesisID),
		prereg:          strings.TrimSpace(req.PreregSHA256),
		trialDate:       trialDate,
		strategyName:    baseStrat.Name(),
		devStream:       devStream,
		devCfg:          req.Config,
		holdoutSHA:      strings.TrimSpace(req.HoldoutSHA256),
		holdoutStartISO: req.Config.HoldoutStart.ISO(),
	}
	ctx.devCfg.SealHoldout()
	ctx.devCfg.StopAfterDecision = timeline.DecisionTime{}
	if req.HoldoutStream != nil {
		holdWin := engine.FilterHoldoutStream(req.HoldoutStream, req.Config.HoldoutStart)
		ctx.streamDigest = canonicalStreamSHA256(holdWin)
		ctx.holdFirstDate, ctx.holdLastDate = holdoutStreamDateBounds(holdWin)
	}
	if req.UnlockHoldout {
		if ctx.holdoutSHA == "" && ctx.streamDigest != "" {
			ctx.holdoutSHA = ctx.streamDigest
		}
		req.HoldoutSHA256 = ctx.holdoutSHA
		ctx.pre = prevalidateHoldout(*req, devStream)
	}
	return ctx
}

func resolveInitialTrials(req TrialRequest, ctx judgeContext) (int, error) {
	if ctx.trialLogPath == "" {
		return req.CumulativeTrialsM, nil
	}
	existingTrials, err := forward.ReadTrials(ctx.trialLogPath)
	if err != nil {
		return 0, err
	}
	if req.UnlockHoldout {
		q := holdoutUnlockQuery{
			hyp:          ctx.hyp,
			prereg:       ctx.prereg,
			holdoutSHA:   ctx.holdoutSHA,
			streamDigest: ctx.streamDigest,
			holdoutStart: ctx.holdoutStartISO,
			holdFirst:    ctx.holdFirstDate,
			holdLast:     ctx.holdLastDate,
		}
		if isHoldoutAlreadyUnlocked(existingTrials, q) {
			return 0, forward.ErrHoldoutAlreadyUsed
		}
		return len(existingTrials) + 1, nil
	}
	return forward.RecordTrial(ctx.trialLogPath, forward.TrialRecord{
		HypothesisID:    ctx.hyp,
		StrategyName:    ctx.strategyName,
		PreregSHA256:    ctx.prereg,
		DataSHA256:      req.DataSHA256,
		HoldoutSHA256:   ctx.holdoutSHA,
		HoldoutUnlocked: false,
		Status:          "DEV",
		Date:            ctx.trialDate,
	})
}

func recordDevRefuted(req TrialRequest, ctx judgeContext) (int, error) {
	return forward.RecordTrial(ctx.trialLogPath, forward.TrialRecord{
		HypothesisID:    ctx.hyp,
		StrategyName:    ctx.strategyName,
		PreregSHA256:    ctx.prereg,
		DataSHA256:      req.DataSHA256,
		HoldoutSHA256:   req.HoldoutSHA256,
		HoldoutUnlocked: false,
		Status:          "DEV_REFUTED",
		Date:            ctx.trialDate,
	})
}

func recordHoldoutUnlocked(req TrialRequest, ctx judgeContext) (int, error) {
	var holdNotes string
	if ctx.streamDigest != "" {
		holdNotes = streamDigestNotePrefix + ctx.streamDigest
	}
	return forward.RecordTrial(ctx.trialLogPath, forward.TrialRecord{
		HypothesisID:        ctx.hyp,
		StrategyName:        ctx.strategyName,
		PreregSHA256:        ctx.prereg,
		DataSHA256:          req.DataSHA256,
		HoldoutSHA256:       ctx.holdoutSHA,
		HoldoutStreamSHA256: ctx.streamDigest,
		HoldoutStart:        ctx.holdoutStartISO,
		HoldoutFirstDate:    ctx.holdFirstDate,
		HoldoutLastDate:     ctx.holdLastDate,
		HoldoutUnlocked:     true,
		Status:              "HOLDOUT_UNLOCKED",
		Date:                ctx.trialDate,
		Notes:               holdNotes,
	})
}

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

func evaluateP4(req TrialRequest, ctx judgeContext, baseRes *engine.RunResult, devProps [3]Proposition) (p4Result, error) {
	effectiveM := req.CumulativeTrialsM
	devAppendix := buildAppendix(*baseRes, ctx.devCfg.IdleCashRateBps, effectiveM)
	if !req.UnlockHoldout || ctx.trialLogPath == "" {
		p4, hm := judgeUnseenProof(req, effectiveM, devAppendix, ctx.pre)
		return p4Result{prop: p4, holdMetrics: hm, appendix: devAppendix, effectiveM: effectiveM}, nil
	}
	preProp, preOK := checkDevP4Preconditions(req, effectiveM, devAppendix, ctx.pre)
	devAllOK := devProps[0].Passed && devProps[1].Passed && devProps[2].Passed && preOK && req.HoldoutStream != nil
	if !devAllOK {
		m, recErr := recordDevRefuted(req, ctx)
		if recErr != nil {
			return p4Result{}, recErr
		}
		devAppendix = buildAppendix(*baseRes, ctx.devCfg.IdleCashRateBps, m)
		p4 := buildDevRefutedP4(preOK, preProp, req.HoldoutStream != nil)
		return p4Result{prop: p4, appendix: devAppendix, effectiveM: m}, nil
	}
	m, recErr := recordHoldoutUnlocked(req, ctx)
	if recErr != nil {
		return p4Result{}, recErr
	}
	devAppendix = buildAppendix(*baseRes, ctx.devCfg.IdleCashRateBps, m)
	p4, hm := judgeUnseenProof(req, m, devAppendix, ctx.pre)
	return p4Result{prop: p4, holdMetrics: hm, appendix: devAppendix, effectiveM: m}, nil
}

func Judge(req TrialRequest) (Verdict, error) {
	baseStrat, err := validateJudgeRequest(req)
	if err != nil {
		return Verdict{}, err
	}
	ctx := prepareJudgeContext(&req, baseStrat)
	effectiveM, err := resolveInitialTrials(req, ctx)
	if err != nil {
		return Verdict{}, err
	}
	v := Verdict{
		Status:            StatusRefuted,
		StrategyName:      ctx.strategyName,
		HypothesisID:      req.HypothesisID,
		PreregSHA256:      req.PreregSHA256,
		CumulativeTrialsM: effectiveM,
	}
	baseRes, err := engine.Run(ctx.devStream, baseStrat, ctx.devCfg)
	if err != nil {
		if ctx.trialLogPath != "" && req.UnlockHoldout {
			if m, recErr := recordDevRefuted(req, ctx); recErr == nil {
				v.CumulativeTrialsM = m
			}
		}
		return v, err
	}
	p1 := judgeCausality(ctx.devStream, req.StrategyFactory, ctx.devCfg, baseRes)
	p2 := judgeRealFillsAndFreshMarks(baseRes, lastBarBySymbol(ctx.devStream))
	p3, em := judgeRealEdgeAndFragility(ctx.devStream, req.StrategyFactory, ctx.devCfg, baseRes)
	req.CumulativeTrialsM = effectiveM
	p4r, err := evaluateP4(req, ctx, baseRes, [3]Proposition{p1, p2, p3})
	if err != nil {
		return Verdict{}, err
	}
	v.CumulativeTrialsM = p4r.effectiveM
	v.Propositions = [4]Proposition{p1, p2, p3, p4r.prop}
	v.NetExcessTicks = em.netExcess
	v.RiskFreeEndTicks = em.rfEnd
	v.FinalEquityTicks = em.finalEq
	v.Appendix = p4r.appendix
	v.Holdout = p4r.holdMetrics
	if p1.Passed && p2.Passed && p3.Passed && p4r.prop.Passed {
		v.Status = StatusProvenValid
	}
	return v, nil
}
