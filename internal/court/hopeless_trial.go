package court

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type idleStrategy struct{}

func (idleStrategy) OnFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}
func (idleStrategy) OnWarmupFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}
func (idleStrategy) OnDecision(int64, runtime.PortfolioView) ([]runtime.Intent, error) {
	return nil, nil
}
func (idleStrategy) Ready() bool               { return true }
func (idleStrategy) CanonicalSpec() string     { return "idle" }
func (idleStrategy) Snapshot() ([]byte, error) { return nil, nil }
func (idleStrategy) Restore([]byte) error      { return nil }

func refuseHopelessTrial(ctx context.Context, req TrialRequest, devCfg runtime.RunConfig, devMeta forward.ManifestMeta) error {
	if err := checkInitialCapitalPositive(req); err != nil {
		return fmt.Errorf("%w: %w", ErrRefusedBeforeTrial, err)
	}
	if len(devMeta.TradableInstrumentKeys) == 0 {
		return fmt.Errorf("%w: development manifest has zero tradable instruments", ErrRefusedBeforeTrial)
	}
	if err := checkIdleDevReplay(ctx, req, devCfg); err != nil {
		return fmt.Errorf("%w: %w", ErrRefusedBeforeTrial, err)
	}
	if req.Track == TrackBetaAudit && !req.BenchmarkID.IsZero() {
		if err := checkBenchmarkAvailable(req, devMeta); err != nil {
			return fmt.Errorf("%w: %w", ErrRefusedBeforeTrial, err)
		}
	}
	return nil
}

func checkRealmInitialCapital(r spec.Realm, assets map[spec.AssetID]fixed.Int128) (bool, error) {
	if err := r.Validate(); err != nil {
		return false, err
	}
	pos := false
	for a, amt := range assets {
		if a == "" {
			return false, fmt.Errorf("empty asset id in initial capital for realm %s", r.String())
		}
		if amt.Sign() < 0 {
			return false, fmt.Errorf("negative initial capital %s for %s/%s", amt.String(), r.String(), a)
		}
		if amt.Sign() > 0 {
			pos = true
		}
	}
	return pos, nil
}

func checkInitialCapitalPositive(req TrialRequest) error {
	if len(req.InitialCapital) == 0 {
		return ErrMissingInitialCapital
	}
	totalPositive := false
	for r, assets := range req.InitialCapital {
		pos, err := checkRealmInitialCapital(r, assets)
		if err != nil {
			return err
		}
		if pos {
			totalPositive = true
		}
	}
	if !totalPositive {
		return fmt.Errorf("initial capital must have at least one positive asset balance")
	}
	return nil
}

func checkIdleDevReplay(ctx context.Context, req TrialRequest, devCfg runtime.RunConfig) error {
	it, err := openFactSource(req, holdoutRef{})
	if err != nil {
		return err
	}
	if _, err := runtime.Run(ctx, devCfg, it, idleStrategy{}); err != nil {
		return fmt.Errorf("development stream idle replay failed: %w", err)
	}
	return nil
}

func checkBenchmarkAvailable(req TrialRequest, devMeta forward.ManifestMeta) error {
	series, err := extractBenchmarkSeries(req, devMeta)
	if err != nil {
		return err
	}
	if len(series) < minBenchmarkSessions {
		return fmt.Errorf("benchmark %q has %d observations in development stream (< %d required)",
			req.BenchmarkID.String(), len(series), minBenchmarkSessions)
	}
	return nil
}

func validateJudgeRequest(req *TrialRequest) (runtime.Strategy, string, error) {
	if err := validateTrackAndBaseFields(req); err != nil {
		return nil, "", err
	}
	if err := verifyRequestedTrialLog(*req); err != nil {
		return nil, "", err
	}
	preregSHA, err := resolveAndCheckPrereg(*req)
	if err != nil {
		return nil, "", err
	}
	if err := validateLoggingAndUnlockRequirements(*req, preregSHA); err != nil {
		return nil, "", err
	}
	baseStrat := req.StrategyFactory()
	if baseStrat == nil {
		return nil, "", ErrMissingStrategy
	}
	return baseStrat, preregSHA, nil
}

func validateTrackAndBaseFields(req *TrialRequest) error {
	if req.Track == "" {
		req.Track = TrackAlpha
	}
	switch req.Track {
	case TrackAlpha:
	case TrackBetaAudit:
		if req.UnlockHoldout {
			return ErrBetaAuditHoldoutForbidden
		}
	default:
		return fmt.Errorf("%w: %q", ErrInvalidTrack, req.Track)
	}
	if !req.AssetClass.Valid() {
		return fmt.Errorf("court: invalid asset_class %q", req.AssetClass)
	}
	if err := checkRequiredRequestFields(*req); err != nil {
		return err
	}
	cal, err := assetClassCalendar(req.AssetClass)
	if err != nil {
		return err
	}
	if req.EvalReturnInterval == "" {
		req.EvalReturnInterval = spec.ReturnInterval1D
	}
	if req.EvalReturnInterval != spec.ReturnInterval1D && req.EvalReturnInterval != spec.ReturnInterval1H {
		return fmt.Errorf("%w: %q", ErrInvalidEvalInterval, req.EvalReturnInterval)
	}
	if !cal.Is24x7() && req.EvalReturnInterval == spec.ReturnInterval1H {
		return fmt.Errorf("%w: 1h unsupported for %s", ErrInvalidEvalInterval, cal.Name())
	}
	return nil
}

func checkRequiredRequestFields(req TrialRequest) error {
	switch {
	case req.Registry == nil:
		return ErrMissingRegistry
	case req.FactFactory == nil:
		return ErrMissingFactFactory
	case strings.TrimSpace(req.DevManifestPath) == "":
		return ErrMissingDevManifest
	case req.StrategyFactory == nil:
		return ErrMissingStrategy
	case req.ReportingCurrency == "":
		return ErrMissingReportingCurrency
	case len(req.InitialCapital) == 0:
		return ErrMissingInitialCapital
	default:
		return req.DefaultRealm.Validate()
	}
}

func resolveAndCheckPrereg(req TrialRequest) (string, error) {
	preregSHA := strings.ToLower(strings.TrimSpace(req.PreregSHA256))
	if strings.TrimSpace(req.PreregPath) == "" {
		return preregSHA, nil
	}
	raw, err := os.ReadFile(req.PreregPath)
	if err != nil {
		return "", fmt.Errorf("court: read prereg %s: %w", req.PreregPath, err)
	}
	fileSHA := forward.SHA256Bytes(raw)
	if preregSHA != "" && fileSHA != preregSHA {
		return "", fmt.Errorf("%w: file=%s flag=%s", ErrPreregMismatch, fileSHA, preregSHA)
	}
	return fileSHA, nil
}

func validateLoggingAndUnlockRequirements(req TrialRequest, preregSHA string) error {
	if req.UnlockHoldout {
		if err := checkUnlockRequiredFields(req); err != nil {
			return err
		}
	}
	if req.TrialLog.IsZero() {
		return nil
	}
	return validateLoggedTrialRequirements(req, preregSHA)
}

func validateLoggedTrialRequirements(req TrialRequest, preregSHA string) error {
	if req.Track == TrackBetaAudit && req.TrialLog.IsCanonical() {
		return fmt.Errorf("beta_audit cannot write to canonical trial log: %w", ErrTrialLogNotCanonical)
	}
	if strings.TrimSpace(req.HypothesisID) == "" {
		return ErrMissingHypothesis
	}
	if req.Track != TrackAlpha {
		return nil
	}
	if req.TrialLog.IsCanonical() && strings.TrimSpace(req.PreregPath) == "" {
		return fmt.Errorf("%w: canonical alpha track requires PreregPath", forward.ErrMissingPrereg)
	}
	if preregSHA == "" {
		return forward.ErrMissingPrereg
	}
	return nil
}

func checkUnlockRequiredFields(req TrialRequest) error {
	switch {
	case req.TrialLog.IsZero():
		return ErrMissingTrialLog
	case req.AssetClass == spec.AssetUSEquity:
		return ErrUSEquityHoldoutForbidden
	case strings.TrimSpace(req.HoldoutManifestPath) == "":
		return ErrMissingHoldoutManifest
	case strings.TrimSpace(req.HoldoutStart) == "" || strings.TrimSpace(req.HoldoutEnd) == "":
		return ErrMissingHoldoutWindow
	case req.ReceiptSigner == nil:
		return ErrMissingReceiptSigner
	default:
		return nil
	}
}
