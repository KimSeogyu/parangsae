package court

import (
	"fmt"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/eval"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type judgeContext struct {
	trialLog        TrialLog
	prov            Provenance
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
	prop                Proposition
	holdMetrics         *HoldoutMetrics
	appendix            eval.AppendixStats
	effectiveM          int
	anchor              *TrialLogAnchor
	holdoutStreamSHA256 string
	holdoutUnlocked     bool
	sealedDevPass       bool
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
	if req.UnlockHoldout && req.TrialLog.path == "" {
		return ErrMissingTrialLog
	}
	if req.TrialLog.path == "" {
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
		trialLog:        req.TrialLog,
		prov:            newProvenance(*req, devStream, baseStrat),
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

func resolveInitialTrials(req TrialRequest, ctx judgeContext) (int, *TrialLogAnchor, error) {
	if ctx.trialLog.path == "" {
		return req.CumulativeTrialsM, nil, nil
	}
	existingTrials, err := forward.ReadTrials(ctx.trialLog.path)
	if err != nil {
		return 0, nil, err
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
			return 0, nil, forward.ErrHoldoutAlreadyUsed
		}
		return len(existingTrials) + 1, nil, nil
	}
	return recordJudgeTrial(ctx, forward.TrialRecord{
		HoldoutSHA256: ctx.holdoutSHA,
		Status:        "DEV",
	})
}

func recordDevRefuted(req TrialRequest, ctx judgeContext) (int, *TrialLogAnchor, error) {
	return recordJudgeTrial(ctx, forward.TrialRecord{
		HoldoutSHA256: req.HoldoutSHA256,
		Status:        "DEV_REFUTED",
	})
}

func recordHoldoutUnlocked(ctx judgeContext) (int, *TrialLogAnchor, error) {
	var holdNotes string
	if ctx.streamDigest != "" {
		holdNotes = streamDigestNotePrefix + ctx.streamDigest
	}
	return recordJudgeTrial(ctx, forward.TrialRecord{
		HoldoutSHA256:       ctx.holdoutSHA,
		HoldoutStreamSHA256: ctx.streamDigest,
		HoldoutStart:        ctx.holdoutStartISO,
		HoldoutFirstDate:    ctx.holdFirstDate,
		HoldoutLastDate:     ctx.holdLastDate,
		HoldoutUnlocked:     true,
		Status:              "HOLDOUT_UNLOCKED",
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

func verdictStatus(props [4]Proposition, sealedDevPass, counted bool) Status {
	devOK := props[0].Passed && props[1].Passed && props[2].Passed
	switch {
	case devOK && props[3].Passed:
		return StatusProvenValid
	case devOK && sealedDevPass && counted:
		return StatusDevPass
	case devOK && sealedDevPass:
		return StatusUncountedPass
	default:
		return StatusRefuted
	}
}

func finishVerdict(v *Verdict, devProps [3]Proposition, em edgeMetrics, p4r p4Result) {
	v.CumulativeTrialsM = p4r.effectiveM
	if p4r.anchor != nil {
		v.Provenance.TrialLog = p4r.anchor
	}
	v.Provenance.HoldoutStreamSHA256 = p4r.holdoutStreamSHA256
	v.Propositions = [4]Proposition{devProps[0], devProps[1], devProps[2], p4r.prop}
	v.NetExcessTicks = em.netExcess
	v.RiskFreeEndTicks = em.rfEnd
	v.FinalEquityTicks = em.finalEq
	v.Appendix = p4r.appendix
	v.Holdout = p4r.holdMetrics
	counted := v.Provenance.TrialLog != nil && v.Provenance.TrialLog.Canonical
	v.Status = verdictStatus(v.Propositions, p4r.sealedDevPass, counted)
}

func Judge(req TrialRequest) (Verdict, error) {
	baseStrat, err := validateJudgeRequest(req)
	if err != nil {
		return Verdict{}, err
	}
	if err := verifyRequestedTrialLog(req); err != nil {
		return Verdict{}, err
	}
	ctx := prepareJudgeContext(&req, baseStrat)
	effectiveM, anchor, err := resolveInitialTrials(req, ctx)
	if err != nil {
		return Verdict{}, err
	}
	v := Verdict{
		Status:            StatusRefuted,
		StrategyName:      ctx.strategyName,
		HypothesisID:      req.HypothesisID,
		PreregSHA256:      req.PreregSHA256,
		Provenance:        ctx.prov,
		CumulativeTrialsM: effectiveM,
	}
	v.Provenance.TrialLog = anchor
	baseRes, err := engine.Run(ctx.devStream, baseStrat, ctx.devCfg)
	if err != nil {
		if ctx.trialLog.path != "" && req.UnlockHoldout {
			if m, runAnchor, recErr := recordDevRefuted(req, ctx); recErr == nil {
				v.CumulativeTrialsM = m
				v.Provenance.TrialLog = runAnchor
			}
		}
		return v, err
	}
	v.devRun = baseRes
	p1 := judgeCausality(ctx.devStream, req.StrategyFactory, ctx.devCfg, baseRes)
	p2 := judgeRealFillsAndFreshMarks(baseRes, terminalWindowOf(ctx.devStream))
	p3, em := judgeRealEdgeAndFragility(ctx.devStream, req.StrategyFactory, ctx.devCfg, baseRes)
	req.CumulativeTrialsM = effectiveM
	p4r, err := evaluateP4(req, ctx, baseRes, [3]Proposition{p1, p2, p3})
	if err != nil {
		return Verdict{}, err
	}
	finishVerdict(&v, [3]Proposition{p1, p2, p3}, em, p4r)
	if p4r.holdoutUnlocked {
		return v, recordHoldoutResult(ctx, v)
	}
	return v, nil
}
