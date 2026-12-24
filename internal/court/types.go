package court

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/eval"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type Status string

type Track string

const (
	TrackAlpha     Track = ""
	TrackBetaAudit Track = "beta_audit"
)

const (
	StatusProvenValid   Status = "PROVEN_VALID"
	StatusDevPass       Status = "DEV_PASS"
	StatusUncountedPass Status = "UNCOUNTED_PASS"
	StatusRefuted       Status = "REFUTED"
	StatusAuditPass     Status = "AUDIT_PASS"
	StatusAuditFail     Status = "AUDIT_FAIL"
)

const MinDeflatedSharpeProb = 0.95

const streamDigestNotePrefix = "stream_sha256="

var (
	ErrMissingHoldoutStart       = errors.New("court: HoldoutStart date required")
	ErrNonFiniteMetric           = errors.New("court: non-finite float in verdict appendix")
	ErrMissingTrialLog           = errors.New("court: TrialLog required to unlock holdout")
	ErrMissingHypothesis         = errors.New("court: HypothesisID required when TrialLog is set")
	ErrMissingStream             = errors.New("court: Stream required")
	ErrMissingStrategy           = errors.New("court: StrategyFactory required")
	ErrReceiptTrialLog           = errors.New("court: receipt does not match its anchored trial log record")
	ErrMissingDevRun             = errors.New("court: verdict carries no completed dev run")
	ErrInvalidFamilyTrials       = errors.New("court: family trial count must be at least 1")
	ErrInvalidTrack              = errors.New("court: invalid evaluation track")
	ErrBetaAuditHoldoutForbidden = errors.New("court: TrackBetaAudit cannot unlock holdout")
)

type Proposition struct {
	Index          int    `json:"index"`
	Name           string `json:"name"`
	Passed         bool   `json:"passed"`
	Summary        string `json:"summary"`
	Counterexample string `json:"counterexample,omitempty"`
}

type HoldoutMetrics struct {
	Evaluated        bool               `json:"evaluated"`
	NetExcessTicks   int64              `json:"net_excess_ticks"`
	RiskFreeEndTicks int64              `json:"risk_free_end_ticks"`
	FinalEquityTicks int64              `json:"final_equity_ticks"`
	Appendix         eval.AppendixStats `json:"appendix"`
}

type TrialLogAnchor struct {
	Seq          int    `json:"seq"`
	RecordSHA256 string `json:"record_sha256"`
	Canonical    bool   `json:"canonical"`
}

type Provenance struct {
	CodeVersion            string              `json:"code_version"`
	DataSHA256             string              `json:"data_sha256"`
	StreamSHA256           string              `json:"stream_sha256"`
	QuarantinedDisclosures int                 `json:"quarantined_disclosures,omitempty"`
	HoldoutStreamSHA256    string              `json:"holdout_stream_sha256,omitempty"`
	Config                 forward.TrialConfig `json:"config"`
	TrialLog               *TrialLogAnchor     `json:"trial_log,omitempty"`
}

type BetaAuditMetrics struct {
	RawAnnualSharpe    float64 `json:"raw_annual_sharpe"`
	ExcessAnnualSharpe float64 `json:"excess_annual_sharpe"`
	CAGR               float64 `json:"cagr"`
	AnnualVol          float64 `json:"annual_vol"`
	MaxDrawdown        float64 `json:"max_drawdown"`
	BenchmarkSymbol    string  `json:"benchmark_symbol,omitempty"`
	BenchmarkCAGR      float64 `json:"benchmark_cagr,omitempty"`
	BenchmarkSharpe    float64 `json:"benchmark_sharpe,omitempty"`
	TrackingError      float64 `json:"tracking_error,omitempty"`
	InformationRatio   float64 `json:"information_ratio,omitempty"`
	Beta               float64 `json:"beta,omitempty"`
	RejectedCount      int     `json:"rejected_count"`
}

type Verdict struct {
	Status            Status             `json:"status"`
	Track             Track              `json:"track,omitempty"`
	StrategyName      string             `json:"strategy_name"`
	HypothesisID      string             `json:"hypothesis_id"`
	PreregSHA256      string             `json:"prereg_sha256"`
	Provenance        Provenance         `json:"provenance"`
	CumulativeTrialsM int                `json:"cumulative_trials_m"`
	Propositions      [4]Proposition     `json:"propositions"`
	NetExcessTicks    int64              `json:"net_excess_ticks"`
	RiskFreeEndTicks  int64              `json:"risk_free_end_ticks"`
	FinalEquityTicks  int64              `json:"final_equity_ticks"`
	Appendix          eval.AppendixStats `json:"appendix"`
	AuditMetrics      *BetaAuditMetrics  `json:"audit_metrics,omitempty"`
	Holdout           *HoldoutMetrics    `json:"holdout,omitempty"`
	devRun            *engine.RunResult
}

type TrialRequest struct {
	HypothesisID      string
	PreregSHA256      string
	DataSHA256        string
	HoldoutSHA256     string
	CumulativeTrialsM int
	MaxTrialsM        int
	TrialLog          TrialLog
	Date              string
	Stream            *timeline.Stream
	StrategyFactory   func() engine.Strategy
	Config            engine.RunConfig
	UnlockHoldout     bool
	HoldoutStream     *timeline.Stream
	Track             Track
	BenchmarkSymbol   string
	SelectsByFilings  bool
}

type holdoutPrecheck struct {
	ok             bool
	summary        string
	counterexample string
	runErr         error
}

type holdoutRef struct {
	prereg string
	hyp    string
}

func (r holdoutRef) active() bool {
	return r.prereg != "" && r.hyp != ""
}

type edgeMetrics struct {
	netExcess int64
	rfEnd     int64
	finalEq   int64
	runErr    error
}

func isFiniteFloat(x float64) bool {
	return !math.IsNaN(x) && !math.IsInf(x, 0)
}

func appendixFinite(a eval.AppendixStats) bool {
	return isFiniteFloat(a.WinRate) &&
		isFiniteFloat(a.AnnualSharpe) &&
		isFiniteFloat(a.MaxDrawdown) &&
		isFiniteFloat(a.DSR) &&
		isFiniteFloat(a.PnLHHI)
}

func auditMetricsFinite(m *BetaAuditMetrics) bool {
	if m == nil {
		return true
	}
	return isFiniteFloat(m.RawAnnualSharpe) &&
		isFiniteFloat(m.ExcessAnnualSharpe) &&
		isFiniteFloat(m.CAGR) &&
		isFiniteFloat(m.AnnualVol) &&
		isFiniteFloat(m.MaxDrawdown) &&
		isFiniteFloat(m.BenchmarkCAGR) &&
		isFiniteFloat(m.BenchmarkSharpe) &&
		isFiniteFloat(m.TrackingError) &&
		isFiniteFloat(m.InformationRatio) &&
		isFiniteFloat(m.Beta)
}

func MarshalVerdictJSON(v Verdict) ([]byte, error) {
	if !appendixFinite(v.Appendix) || !auditMetricsFinite(v.AuditMetrics) {
		return nil, ErrNonFiniteMetric
	}
	if v.Holdout != nil && !appendixFinite(v.Holdout.Appendix) {
		return nil, ErrNonFiniteMetric
	}
	return json.MarshalIndent(v, "", "  ")
}

func FormatVerdict(v Verdict) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "VERDICT: %s | Strategy=%s | Hypothesis=%s | M=%d | Prereg=%s\n", v.Status, v.StrategyName, v.HypothesisID, v.CumulativeTrialsM, v.PreregSHA256)
	for _, p := range v.Propositions {
		mark := "FALSE"
		if p.Passed {
			mark = "TRUE "
		}
		fmt.Fprintf(&sb, "  [%s] P%d %s: %s\n", mark, p.Index, p.Name, p.Summary)
		if !p.Passed && p.Counterexample != "" {
			fmt.Fprintf(&sb, "          -> Counterexample: %s\n", p.Counterexample)
		}
	}
	return sb.String()
}
