package court

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/eval"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	TrackAlpha     = "alpha"
	TrackBetaAudit = "beta_audit"

	StatusProvenValid   = "PROVEN_VALID"
	StatusDevPass       = "DEV_PASS"
	StatusUncountedPass = "UNCOUNTED_PASS"
	StatusRefuted       = "REFUTED"
	StatusAuditPass     = "AUDIT_PASS"
	StatusAuditFail     = "AUDIT_FAIL"

	MinDeflatedSharpeProb = 0.95
)

var (
	ErrAlphaLiquidityPolicy      = errors.New("court: the alpha track refuses liquidity policy etf_lp, which has no fill size limit; use volume_cap, or the beta_audit track")
	ErrInvalidTrack              = errors.New("court: invalid evaluation track")
	ErrBetaAuditHoldoutForbidden = errors.New("court: beta_audit track cannot unlock holdout")
	ErrMissingTrialLog           = errors.New("court: TrialLog required to unlock holdout")
	ErrMissingHypothesis         = errors.New("court: HypothesisID required when TrialLog is set")
	ErrMissingStrategy           = errors.New("court: StrategyFactory required")
	ErrMissingFactFactory        = errors.New("court: FactFactory required")
	ErrMissingDevManifest        = errors.New("court: DevManifestPath required")
	ErrMissingHoldoutManifest    = errors.New("court: HoldoutManifestPath required to unlock holdout")
	ErrMissingHoldoutWindow      = errors.New("court: HoldoutStart and HoldoutEnd required to unlock holdout")
	ErrMissingRegistry           = errors.New("court: Registry required")
	ErrMissingInitialCapital     = errors.New("court: InitialCapital required")
	ErrMissingReportingCurrency  = errors.New("court: ReportingCurrency required")
	ErrMissingReceiptSigner      = errors.New("court: ReceiptSigner required for canonical holdout unlock")
	ErrMissingReceipt            = errors.New("court: verdict carries no receipt")
	ErrNonFiniteMetric           = errors.New("court: non-finite float in verdict")
	ErrInvalidFamilyTrials       = errors.New("court: family trial count must be at least 1")
	ErrRefusedBeforeTrial        = errors.New("court: refused before a trial was recorded")
	ErrPreregMismatch            = errors.New("court: preregistration file sha256 does not match PreregSHA256")
	ErrUSEquityHoldoutForbidden  = errors.New("court: US_EQUITY holdout unlock is forbidden on alpha track")
	ErrMissingFXRate             = errors.New("court: missing FX rate for reporting currency conversion")
	ErrInvalidManifest           = errors.New("court: invalid dataset manifest")
	ErrInvalidEvalInterval       = errors.New("court: invalid evaluation return interval")
)

type TrialRequest struct {
	Track               string
	HypothesisID        string
	StrategyID          string
	SelectsByFilings    bool
	StrategyFactory     func() runtime.Strategy
	ValidateManifest    func(forward.ManifestMeta) error
	ValidateDevStream   func(forward.ManifestMeta, runtime.FactSource) error
	AssetSpecProvider   spec.AssetSpecProvider
	StrategyCodeSHA256  string
	Registry            *spec.Registry
	FactFactory         forward.FactIteratorFactory
	DevManifestPath     string
	HoldoutManifestPath string
	HoldoutStart        string
	HoldoutEnd          string
	AssetClass          spec.AssetClass
	DefaultRealm        spec.Realm
	InstrumentRealms    map[spec.InstrumentID]spec.Realm
	InitialCapital      map[spec.Realm]map[spec.AssetID]fixed.Int128
	ReportingCurrency   spec.AssetID
	EvalReturnInterval  spec.ReturnInterval
	LiquidityPolicy     spec.LiquidityPolicy
	MaxParticipationBps fixed.Bps
	BenchmarkID         spec.InstrumentID
	PreregPath          string
	PreregSHA256        string
	TrialLog            TrialLog
	UnlockHoldout       bool
	Now                 func() time.Time
	ReceiptSigner       forward.ReceiptSigner
	ReceiptKeyring      *forward.Keyring
	TrialLogCheckpoint  *forward.TrialLogCheckpoint
}

type Verdict struct {
	Status                  string
	Propositions            []forward.PropositionSummary
	Metrics                 forward.ReceiptMetrics
	HoldoutMetrics          *forward.ReceiptMetrics
	AuditMetrics            *forward.BetaAuditMetrics
	Receipt                 *forward.SignedReceiptV2
	DevEquityCurve          []timeline.EquityPoint
	UnderlyingPnL           map[string]runtime.UnderlyingPnL
	FirstFillUs             int64
	RejectedCount           int
	PeriodsPerYear          float64
	AssetClassAnnualSRVar   float64
	AssetClassSRSampleCount int
	QuarantinedDisclosures  []forward.QuarantinedDisclosureMeta
}

type holdoutPrecheck struct {
	summary        string
	counterexample string
	runErr         error
}

type holdoutRef struct {
	prereg       string
	hyp          string
	assetClass   spec.AssetClass
	manifestPath string
	manifestSHA  string
}

func (r holdoutRef) active() bool {
	return r.prereg != "" && r.hyp != "" && r.manifestSHA != ""
}

type edgeMetrics struct {
	netExcess fixed.Int128
	rfEnd     fixed.Int128
	finalEq   fixed.Int128
	runErr    error
}

type evalContext struct {
	req               TrialRequest
	cal               spec.Calendar
	devMeta           forward.ManifestMeta
	holdMeta          *forward.ManifestMeta
	devCfg            runtime.RunConfig
	holdCfg           runtime.RunConfig
	hyp               string
	strategyID        string
	preregSHA         string
	canonicalSpecSHA  string
	assetSpecSHA      string
	liquidityPolicy   spec.LiquidityPolicy
	trialDate         string
	existingLog       forward.TrialLog
	effectiveM        int
	priorDevSRs       []float64
	annualSRVar       float64
	srSampleN         int
	devPeriodsPerYear float64
	universeInfo      universeCostInfo
	devInitReporting  fixed.Int128
	holdInitReporting fixed.Int128
}

type receiptPayloadInput struct {
	ec           *evalContext
	status       string
	props        []forward.PropositionSummary
	metrics      forward.ReceiptMetrics
	holdMetrics  *forward.ReceiptMetrics
	auditMetrics *forward.BetaAuditMetrics
	anchor       *forward.TrialLogAnchor
	isHoldout    bool
}

type devEvalOutcome struct {
	ret      eval.ReturnsSeries
	dsr      eval.DSRResult
	p4       forward.PropositionSummary
	preOK    bool
	devSRStr string
	srVar    float64
	sampleN  int
}

type devOnlyInput struct {
	ec         *evalContext
	baseRes    runtime.RunResult
	devProps   [3]forward.PropositionSummary
	devEval    devEvalOutcome
	devMetrics forward.ReceiptMetrics
	devAllOK   bool
}

type holdoutEvalInput struct {
	ec         *evalContext
	baseRes    runtime.RunResult
	devProps   [3]forward.PropositionSummary
	devMetrics forward.ReceiptMetrics
	devSRStr   string
}

type holdFinalizeInput struct {
	in          holdoutEvalInput
	anchor      forward.TrialLogAnchor
	holdProps   [3]forward.PropositionSummary
	hEval       devEvalOutcome
	holdMetrics forward.ReceiptMetrics
}

func MarshalVerdictJSON(v Verdict) ([]byte, error) {
	if v.Receipt == nil {
		return nil, ErrMissingReceipt
	}
	return json.MarshalIndent(v.Receipt, "", "  ")
}

func FormatVerdict(v Verdict) string {
	var strat, hyp, prereg string
	var m int
	if v.Receipt != nil {
		strat = v.Receipt.Payload.StrategyID
		hyp = v.Receipt.Payload.HypothesisID
		m = v.Receipt.Payload.CumulativeTrialsM
		prereg = v.Receipt.Payload.PreregSHA256
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "VERDICT: %s | Strategy=%s | Hypothesis=%s | M=%d | Prereg=%s\n", v.Status, strat, hyp, m, prereg)
	for _, p := range v.Propositions {
		mark := "FALSE"
		if p.Passed {
			mark = "TRUE "
		}
		fmt.Fprintf(&sb, "  [%s] %s: %s\n", mark, p.ID, p.Summary)
		if !p.Passed && p.Counterexample != "" {
			fmt.Fprintf(&sb, "          -> Counterexample: %s\n", p.Counterexample)
		}
	}
	return sb.String()
}
