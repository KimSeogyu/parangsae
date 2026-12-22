package court

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"parangsae/internal/engine"
	"parangsae/internal/eval"
	"parangsae/internal/timeline"
)

type Status string

const (
	StatusProvenValid Status = "PROVEN_VALID"
	StatusRefuted     Status = "REFUTED"
)

const MinDeflatedSharpeProb = 0.95

const streamDigestNotePrefix = "stream_sha256="

var (
	ErrMissingHoldoutStart = errors.New("court: HoldoutStart date required")
	ErrNonFiniteMetric     = errors.New("court: non-finite float in verdict appendix")
	ErrMissingTrialLog     = errors.New("court: TrialLogPath required to unlock holdout")
	ErrMissingHypothesis   = errors.New("court: HypothesisID required when TrialLogPath is set")
	ErrMissingStream       = errors.New("court: Stream required")
	ErrMissingStrategy     = errors.New("court: StrategyFactory required")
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

type Verdict struct {
	Status            Status             `json:"status"`
	StrategyName      string             `json:"strategy_name"`
	HypothesisID      string             `json:"hypothesis_id"`
	PreregSHA256      string             `json:"prereg_sha256"`
	CumulativeTrialsM int                `json:"cumulative_trials_m"`
	Propositions      [4]Proposition     `json:"propositions"`
	NetExcessTicks    int64              `json:"net_excess_ticks"`
	RiskFreeEndTicks  int64              `json:"risk_free_end_ticks"`
	FinalEquityTicks  int64              `json:"final_equity_ticks"`
	Appendix          eval.AppendixStats `json:"appendix"`
	Holdout           *HoldoutMetrics    `json:"holdout,omitempty"`
}

type TrialRequest struct {
	HypothesisID      string
	PreregSHA256      string
	DataSHA256        string
	HoldoutSHA256     string
	CumulativeTrialsM int
	MaxTrialsM        int
	TrialLogPath      string
	Date              string
	Stream            *timeline.Stream
	StrategyFactory   func() engine.Strategy
	Config            engine.RunConfig
	UnlockHoldout     bool
	HoldoutStream     *timeline.Stream
}

type holdoutPrecheck struct {
	ok             bool
	summary        string
	counterexample string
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

func MarshalVerdictJSON(v Verdict) ([]byte, error) {
	if !appendixFinite(v.Appendix) {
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
