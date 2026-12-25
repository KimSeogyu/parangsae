package court

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/eval"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func nowFunc(req TrialRequest) func() time.Time {
	if req.Now != nil {
		return req.Now
	}
	return func() time.Time { return time.Now().UTC() }
}

func Judge(ctx context.Context, req TrialRequest) (Verdict, error) {
	if ctx == nil {
		return Verdict{}, fmt.Errorf("court: nil context")
	}
	baseStrat, preregSHA, err := validateJudgeRequest(&req)
	if err != nil {
		return Verdict{}, err
	}
	ec, err := prepareEvalContext(req, baseStrat, preregSHA)
	if err != nil {
		return Verdict{}, err
	}
	if err := refuseHopelessTrial(ctx, req, ec.devCfg, ec.devMeta); err != nil {
		return Verdict{}, err
	}
	if err := runDevStreamValidation(req, ec.devMeta); err != nil {
		return Verdict{}, err
	}
	return executeAndJudgeDev(ctx, ec, baseStrat)
}

func executeAndJudgeDev(ctx context.Context, ec *evalContext, baseStrat runtime.Strategy) (Verdict, error) {
	it, err := openFactSource(ec.req, holdoutRef{})
	if err != nil {
		return Verdict{}, err
	}
	fxCap := newFXCaptureIterator(it, ec.devMeta.Interner, ec.cal, ec.req.EvalReturnInterval)
	baseRes, runErr := runtime.Run(ctx, ec.devCfg, fxCap, baseStrat)
	if runErr != nil {
		return handleDevRunFailure(ec, runErr)
	}
	initRep, fxErr := computeInitialCapitalReporting(ec.req, fxCap.capturedRates())
	if fxErr != nil {
		return handleDevRunFailure(ec, fxErr)
	}
	ec.devInitReporting = initRep

	if ec.req.Track == TrackBetaAudit {
		return judgeBetaAudit(ctx, ec, baseRes)
	}
	p1, _ := judgeCausality(ctx, causalityRunSpec{req: ec.req, cfg: ec.devCfg}, baseRes)
	p2 := judgeRealFillsAndFreshMarks(TrackAlpha, ec.devCfg, baseRes)
	p3, _ := judgeEdge(ctx, ec, baseRes)
	return evaluateAlphaP4AndFinalize(ctx, ec, baseRes, [3]forward.PropositionSummary{p1, p2, p3})
}

func judgeEdge(ctx context.Context, ec *evalContext, baseRes runtime.RunResult) (forward.PropositionSummary, edgeMetrics) {
	return judgeRealEdgeAndFragility(ctx, edgeRunSpec{
		req: ec.req, cfg: ec.devCfg, initReporting: ec.devInitReporting,
	}, baseRes)
}

func handleDevRunFailure(ec *evalContext, runErr error) (Verdict, error) {
	status := StatusRefuted
	rowStatus := "DEV_REFUTED"
	if ec.req.Track == TrackBetaAudit {
		status = StatusAuditFail
		rowStatus = StatusAuditFail
	}
	if !ec.req.TrialLog.IsZero() {
		_, _ = recordTrialRow1(ec, rowStatus, "", false)
	}
	return Verdict{Status: status}, runErr
}

func runDevStreamValidation(req TrialRequest, devMeta forward.ManifestMeta) error {
	if req.ValidateDevStream == nil {
		return nil
	}
	it, err := openFactSource(req, holdoutRef{})
	if err != nil {
		return err
	}
	defer func() { _ = it.Close() }()
	return req.ValidateDevStream(devMeta, it)
}

type evalContextInit struct {
	req       TrialRequest
	cal       spec.Calendar
	devMeta   forward.ManifestMeta
	baseStrat runtime.Strategy
	preregSHA string
	lp        spec.LiquidityPolicy
}

type evalContextExtras struct {
	hyp         string
	stratID     string
	existingLog forward.TrialLog
	holdMeta    *forward.ManifestMeta
}

func prepareEvalContext(req TrialRequest, baseStrat runtime.Strategy, preregSHA string) (*evalContext, error) {
	cal, err := assetClassCalendar(req.AssetClass)
	if err != nil {
		return nil, err
	}
	devMeta, err := req.FactFactory.InspectManifest(req.DevManifestPath)
	if err != nil {
		return nil, err
	}
	if err := checkDevManifest(req, devMeta); err != nil {
		return nil, err
	}
	lp, err := resolveLiquidityPolicy(req.Track, req.LiquidityPolicy, devMeta)
	if err != nil {
		return nil, err
	}
	if req.ValidateManifest != nil {
		if err := req.ValidateManifest(devMeta); err != nil {
			return nil, err
		}
	}
	return buildEvalContextDetails(evalContextInit{
		req: req, cal: cal, devMeta: devMeta, baseStrat: baseStrat,
		preregSHA: preregSHA, lp: lp,
	})
}

func verifyCanonicalCheckpoint(cp *forward.TrialLogCheckpoint, path string) error {
	if cp == nil {
		cp = forward.DefaultTrialLogCheckpoint()
	}
	if cp.PrefixBytes == 0 && cp.PrefixSHA256 == forward.SHA256Bytes(nil) {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return nil
		}
	}
	return cp.VerifyFile(path)
}

func loadExistingLogForEval(req TrialRequest) (forward.TrialLog, error) {
	if req.TrialLog.IsZero() {
		return forward.TrialLog{}, nil
	}
	if req.TrialLog.IsCanonical() {
		if err := verifyCanonicalCheckpoint(req.TrialLogCheckpoint, req.TrialLog.path); err != nil {
			return forward.TrialLog{}, err
		}
	}
	return forward.ReadTrialLog(req.TrialLog.path)
}

func inspectAndPrevalidateHoldout(in evalContextInit, existingLog forward.TrialLog, hyp string) (*forward.ManifestMeta, error) {
	if strings.TrimSpace(in.req.HoldoutManifestPath) == "" {
		return nil, nil
	}
	hm, err := in.req.FactFactory.InspectManifest(in.req.HoldoutManifestPath)
	if err != nil {
		return nil, err
	}
	if err := prevalidateHoldoutManifests(holdoutPrecheckInput{
		req: in.req, devMeta: in.devMeta, holdMeta: hm,
		existing: existingLog, hyp: hyp, prereg: in.preregSHA,
	}); err != nil {
		return nil, err
	}
	if !in.req.UnlockHoldout {
		return nil, nil
	}
	return &hm, nil
}

func buildEvalContextDetails(in evalContextInit) (*evalContext, error) {
	req := in.req
	hyp := strings.TrimSpace(req.HypothesisID)
	stratID := strings.TrimSpace(req.StrategyID)
	if stratID == "" {
		stratID = strings.TrimSpace(in.baseStrat.CanonicalSpec())
	}
	if hyp == "" && req.Track == TrackBetaAudit {
		hyp = stratID
	}
	existingLog, err := loadExistingLogForEval(req)
	if err != nil {
		return nil, err
	}
	holdMeta, err := inspectAndPrevalidateHoldout(in, existingLog, hyp)
	if err != nil {
		return nil, err
	}
	return finishEvalContext(in, evalContextExtras{
		hyp: hyp, stratID: stratID, existingLog: existingLog, holdMeta: holdMeta,
	})
}

func finishEvalContext(in evalContextInit, ex evalContextExtras) (*evalContext, error) {
	req := in.req
	uInfo, err := buildUniverseAndCostModel(req, in.devMeta, ex.holdMeta)
	if err != nil {
		return nil, err
	}
	mBefore := forward.CountByAssetClass(ex.existingLog, req.AssetClass, math.MaxInt)
	effectiveM := mBefore + 1
	if req.Track == TrackBetaAudit && req.TrialLog.IsZero() {
		effectiveM = max(1, mBefore)
	}
	priorSRs := parseSRStrings(forward.ValidDevSRStrings(ex.existingLog, req.AssetClass, math.MaxInt))
	srVar, srN := eval.EmpiricalSRVariance(priorSRs)
	assetSpecSHA := ""
	if req.AssetSpecProvider != nil {
		assetSpecSHA = req.AssetSpecProvider.AssetSpecCodeSHA256()
	}
	devCfg := buildRunConfig(req, in.devMeta.Interner, in.devMeta.BarInterval, in.lp)
	var holdCfg runtime.RunConfig
	if ex.holdMeta != nil {
		holdCfg = buildRunConfig(req, ex.holdMeta.Interner, ex.holdMeta.BarInterval, in.lp)
	}
	return &evalContext{
		req: req, cal: in.cal, devMeta: in.devMeta, holdMeta: ex.holdMeta,
		devCfg: devCfg, holdCfg: holdCfg, hyp: ex.hyp, strategyID: ex.stratID,
		preregSHA: in.preregSHA, canonicalSpecSHA: forward.SHA256Bytes([]byte(in.baseStrat.CanonicalSpec())),
		assetSpecSHA: assetSpecSHA, liquidityPolicy: in.lp,
		trialDate: nowFunc(req)().Format("2006-01-02"), existingLog: ex.existingLog,
		effectiveM: effectiveM, priorDevSRs: priorSRs, annualSRVar: srVar, srSampleN: srN,
		universeInfo: uInfo,
	}, nil
}

func buildRunConfig(req TrialRequest, interner spec.InstrumentInterner, barInterval string, lp spec.LiquidityPolicy) runtime.RunConfig {
	return runtime.RunConfig{
		Mode: runtime.RunModeSimulatedBacktest, Registry: req.Registry, Interner: interner,
		DefaultRealm: req.DefaultRealm, DefaultSleeveID: "default", InstrumentRealms: req.InstrumentRealms,
		InitialCapital: req.InitialCapital, ReportingCurrency: req.ReportingCurrency,
		BarInterval: barInterval, EvalReturnInterval: req.EvalReturnInterval, FillDelayBars: 1,
		CostStressMultiplier: 1, LiquidityPolicy: lp, MaxParticipationBps: req.MaxParticipationBps,
		AssetSpecProvider: req.AssetSpecProvider,
	}
}

func checkDevManifest(req TrialRequest, devMeta forward.ManifestMeta) error {
	if devMeta.Split != "" && devMeta.Split != "dev" {
		return fmt.Errorf("%w: dev manifest split=%q, want dev", ErrInvalidManifest, devMeta.Split)
	}
	if devMeta.AssetClass != req.AssetClass {
		return fmt.Errorf("%w: dev manifest asset_class=%q, want %q", ErrInvalidManifest, devMeta.AssetClass, req.AssetClass)
	}
	if devMeta.Interner == nil {
		return fmt.Errorf("%w: dev manifest missing interner", ErrInvalidManifest)
	}
	return nil
}
