// Package court exposes the 4-proposition epistemic refutation court and beta audit judge.
package court

import (
	"strings"

	"github.com/KimSeogyu/parangsae/engine"
	intcourt "github.com/KimSeogyu/parangsae/internal/court"
	intengine "github.com/KimSeogyu/parangsae/internal/engine"
	intexecution "github.com/KimSeogyu/parangsae/internal/execution"
	intforward "github.com/KimSeogyu/parangsae/internal/forward"
	intledger "github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/strategy"
	"github.com/KimSeogyu/parangsae/timeline"
)

// Status identifies the epistemic verdict state returned by Judge.
type Status = intcourt.Status

// Track selects the evaluation track (TrackAlpha or TrackBetaAudit).
type Track = intcourt.Track

// Proposition records the pass/fail result and counterexample for a court proposition.
type Proposition = intcourt.Proposition

// Verdict captures the complete court judgement, propositions, and metrics.
type Verdict = intcourt.Verdict

// BetaAuditMetrics summarizes risk-return and benchmark attribution for TrackBetaAudit.
type BetaAuditMetrics = intcourt.BetaAuditMetrics

// HoldoutMetrics reports single-shot sealed holdout evaluation results.
type HoldoutMetrics = intcourt.HoldoutMetrics

// Provenance binds a Verdict to code version, data digest, config, and trial log anchor.
type Provenance = intcourt.Provenance

// TrialLogAnchor records the hash-chained trial log position of a judged run.
type TrialLogAnchor = intcourt.TrialLogAnchor

const (
	// StatusProvenValid indicates all 4 propositions passed including sealed single-shot holdout.
	StatusProvenValid Status = intcourt.StatusProvenValid

	// StatusDevPass indicates dev propositions and DSR passed while holdout stayed sealed.
	StatusDevPass Status = intcourt.StatusDevPass

	// StatusUncountedPass indicates dev gates passed without canonical trial log counting.
	StatusUncountedPass Status = intcourt.StatusUncountedPass

	// StatusRefuted indicates at least one Alpha Court proposition failed.
	StatusRefuted Status = intcourt.StatusRefuted

	// StatusAuditPass indicates TrackBetaAudit passed causality, conservation, and stress checks,
	// and that the run and both of its stress runs traded.
	StatusAuditPass Status = intcourt.StatusAuditPass

	// StatusAuditFail indicates TrackBetaAudit failed at least one audit proposition.
	StatusAuditFail Status = intcourt.StatusAuditFail

	// TrackAlpha selects the default 4-proposition Alpha Court.
	TrackAlpha Track = intcourt.TrackAlpha

	// TrackBetaAudit selects the portfolio/beta audit track.
	TrackBetaAudit Track = intcourt.TrackBetaAudit
)

// Request configures a strategy trial evaluation by Judge.
type Request struct {
	// HypothesisID identifies the preregistered hypothesis being tested.
	HypothesisID string

	// PreregPath optionally points to a frozen preregistration markdown file. Unless
	// ScratchTrialLogPath is set, the file must be in research/prereg of a clone or fork of
	// this repository, and the run is counted in the trials.jsonl next to it. Any other
	// location is an error, so another module can reach at most StatusUncountedPass, either with
	// ScratchTrialLogPath or with an empty PreregPath and PreregSHA256 set.
	PreregPath string

	// PreregSHA256 supplies or overrides the hex SHA-256 digest of the preregistration.
	PreregSHA256 string

	// DataSHA256 optionally records the digest of the raw input dataset.
	DataSHA256 string

	// ScratchTrialLogPath optionally writes trial rows to a non-canonical scratch log.
	ScratchTrialLogPath string

	// Stream is the primary bitemporal event stream evaluated by the court. A run with a trial log
	// is refused before the trial when an account of Config.Costs.Market can trade nothing in
	// the facts before Config.HoldoutStart.
	Stream *timeline.Stream

	// HoldoutStream is the sealed out-of-sample stream that UnlockHoldout evaluates. It is
	// used only by a counted run inside this repository. Judge refuses it before the unlock when
	// it has no tradable symbol in common with Stream.
	HoldoutStream *timeline.Stream

	// UnlockHoldout evaluates HoldoutStream once. It needs a PreregPath inside this repository
	// and is refused with ScratchTrialLogPath, without a trial log, and in TrackBetaAudit. One
	// unlock closes the period of HoldoutStream for every strategy in the trial log, also when the
	// run then ends with an error. A stream that Judge refuses before the unlock does not
	// use up the period but still counts one trial.
	UnlockHoldout bool

	// StrategyFactory constructs fresh isolated strategy instances for stress and mutation runs.
	StrategyFactory func() strategy.Strategy

	// Config configures the underlying fixed-point engine run. Judge returns an error before it
	// records a trial when the engine would refuse Config, when InitialCash is not above zero, when
	// IdleCashRateBps is negative, or when the development period cannot be replayed with them
	// even without an order, for example because the interest overflows.
	Config engine.Config

	// Track selects TrackAlpha (default) or TrackBetaAudit. Outside this repository TrackAlpha
	// returns at most StatusUncountedPass; TrackBetaAudit has no such limit.
	Track Track

	// BenchmarkSymbol optionally selects a symbol in Stream for Beta Audit attribution. A run
	// with a trial log is refused before the trial when the symbol has fewer than three closes.
	BenchmarkSymbol string
}

// Judge evaluates req through the epistemic court or beta audit track.
func Judge(req Request) (Verdict, error) {
	if req.StrategyFactory == nil {
		return Verdict{}, intcourt.ErrMissingStrategy
	}
	trialLog, err := resolveTrialLog(req)
	if err != nil {
		return Verdict{}, err
	}
	preregSHA := strings.TrimSpace(req.PreregSHA256)
	if preregSHA == "" && strings.TrimSpace(req.PreregPath) != "" {
		preregSHA, err = intforward.SHA256File(req.PreregPath)
		if err != nil {
			return Verdict{}, err
		}
	}
	cumTrials := 0
	if req.ScratchTrialLogPath == "" && req.PreregPath == "" {
		cumTrials = 1
	}
	factory := func() intengine.Strategy {
		s := req.StrategyFactory()
		if s == nil {
			return nil
		}
		return engine.ToEngineStrategy(s)
	}
	intReq := intcourt.TrialRequest{
		HypothesisID:      req.HypothesisID,
		PreregSHA256:      preregSHA,
		DataSHA256:        req.DataSHA256,
		CumulativeTrialsM: cumTrials,
		TrialLog:          trialLog,
		Stream:            req.Stream,
		StrategyFactory:   factory,
		UnlockHoldout:     req.UnlockHoldout,
		HoldoutStream:     req.HoldoutStream,
		Track:             req.Track,
		BenchmarkSymbol:   req.BenchmarkSymbol,
		Config: intengine.RunConfig{
			Mode:                intexecution.ModeBacktest,
			InitialCash:         req.Config.InitialCash,
			Costs:               req.Config.Costs,
			LiquidityPolicy:     req.Config.LiquidityPolicy,
			IdleCashRateBps:     req.Config.IdleCashRateBps,
			FillDelayBars:       req.Config.FillDelayBars,
			MaxParticipationBps: req.Config.MaxParticipationBps,
			AllowShort:          req.Config.AllowShort,
			HoldoutStart:        req.Config.HoldoutStart,
			Accounting:          intledger.LotAccounting(req.Config.Accounting),
		},
	}
	return intcourt.Judge(intReq)
}

func resolveTrialLog(req Request) (intcourt.TrialLog, error) {
	if req.ScratchTrialLogPath != "" {
		return intcourt.ScratchTrialLog(req.ScratchTrialLogPath)
	}
	if strings.TrimSpace(req.PreregPath) != "" {
		return intcourt.CanonicalTrialLog(req.PreregPath)
	}
	return intcourt.TrialLog{}, nil
}

// FormatVerdict formats a Verdict as a human-readable multi-line summary.
func FormatVerdict(v Verdict) string {
	return intcourt.FormatVerdict(v)
}

// MarshalVerdictJSON serializes a Verdict to indented JSON, rejecting non-finite floats.
func MarshalVerdictJSON(v Verdict) ([]byte, error) {
	return intcourt.MarshalVerdictJSON(v)
}
