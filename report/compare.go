package report

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/court"
	"github.com/KimSeogyu/parangsae/engine"
	intcourt "github.com/KimSeogyu/parangsae/internal/court"
	intengine "github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/timeline"
)

// ErrCompareHoldoutForbidden indicates Compare refused an UnlockHoldout request or holdout-evaluated verdict.
var ErrCompareHoldoutForbidden = errors.New("report: Compare operates strictly in UNCOUNTED mode and refuses holdout unlock")

// CompareOutcome holds the verdict and backtest output produced by evaluating one candidate strategy.
type CompareOutcome struct {
	// Verdict holds the court or beta-audit judgement.
	Verdict court.Verdict

	// Result holds the optional public engine Result.
	Result *engine.Result

	// RawResult holds the optional internal engine RunResult.
	RawResult *intengine.RunResult
}

// CompareContext passes stream, configuration, and uncounted trial-log settings to a candidate evaluator.
type CompareContext struct {
	// Stream is the bitemporal event stream shared across all compared strategies.
	Stream *timeline.Stream

	// Config configures the engine parameters for the comparison run.
	Config engine.Config

	// Track selects TrackAlpha or TrackBetaAudit.
	Track court.Track

	// BenchmarkSymbol optionally specifies a benchmark symbol in Stream.
	BenchmarkSymbol string

	// ScratchTrialLogPath optionally specifies a non-canonical scratch trial log path.
	ScratchTrialLogPath string
}

// CompareCandidate describes one strategy included in a multi-strategy comparison.
type CompareCandidate struct {
	// Name identifies the candidate strategy in the comparison table and charts.
	Name string

	// Evaluate runs the candidate strategy in UNCOUNTED mode for Compare.
	Evaluate func(ctx CompareContext) (CompareOutcome, error)

	// Outcome supplies a pre-evaluated uncounted outcome when Evaluate is nil.
	Outcome *CompareOutcome
}

// CompareRequest configures a side-by-side multi-strategy comparison run.
type CompareRequest struct {
	// Stream is the shared bitemporal event stream.
	Stream *timeline.Stream

	// Config configures the engine parameters for all candidates.
	Config engine.Config

	// Track selects TrackAlpha or TrackBetaAudit.
	Track court.Track

	// BenchmarkSymbol optionally specifies a benchmark symbol for overlay and beta metrics.
	BenchmarkSymbol string

	// ScratchTrialLogPath optionally specifies a validated scratch trial log outside research/prereg.
	ScratchTrialLogPath string

	// UnlockHoldout must remain false; Compare refuses holdout evaluation.
	UnlockHoldout bool

	// Candidates lists the strategies to evaluate and rank.
	Candidates []CompareCandidate
}

// CompareRow summarizes one ranked candidate in a CompareReport.
type CompareRow struct {
	// Rank is the 1-based rank ordered by ExcessSharpe, FinalEquity, and Name.
	Rank int

	// Name is the candidate strategy label.
	Name string

	// Status is the court or beta-audit verdict status.
	Status court.Status

	// FinalEquity is the ending mark-to-market equity in major currency units.
	FinalEquity float64

	// NetReturnPct is the percentage return relative to initial cash.
	NetReturnPct float64

	// CAGR is the annualized compound growth rate as a decimal fraction.
	CAGR float64

	// RawSharpe is the annualized Sharpe ratio at zero risk-free rate.
	RawSharpe float64

	// ExcessSharpe is the annualized Sharpe ratio over IdleCashRateBps.
	ExcessSharpe float64

	// DSR is the Deflated Sharpe Ratio probability at CumulativeTrialsM.
	DSR float64

	// MaxDrawdown is the maximum peak-to-trough equity drawdown as a decimal fraction.
	MaxDrawdown float64

	// WinRate is the winning trade fraction in [0, 1].
	WinRate float64

	// TotalTrades is the total number of trade episodes.
	TotalTrades int

	// RejectedCount is the number of rejected orders during the run.
	RejectedCount int

	// Verdict is the underlying Verdict for the candidate.
	Verdict court.Verdict

	// Closes stores the session-close equity curve used for comparative plotting.
	Closes []engine.EquityPoint
}

// CompareReport holds the ranked rows and comparative curves produced by Compare.
type CompareReport struct {
	// Track records the evaluation track used for the comparison.
	Track court.Track

	// BenchmarkSymbol records the optional benchmark symbol.
	BenchmarkSymbol string

	// InitialCashTicks records the starting cash in 10^8 ticks.
	InitialCashTicks int64

	// IdleCashRateBps records the annualized risk-free rate in basis points.
	IdleCashRateBps int64

	// Rows contains the ranked comparison rows.
	Rows []CompareRow

	// Benchmark contains the optional extracted benchmark equity curve.
	Benchmark []engine.EquityPoint
}

// Compare evaluates multiple strategies over req.Stream strictly in UNCOUNTED mode and ranks them.
func Compare(req CompareRequest) (CompareReport, error) {
	if req.UnlockHoldout {
		return CompareReport{}, ErrCompareHoldoutForbidden
	}
	if req.Stream == nil {
		return CompareReport{}, fmt.Errorf("%w: nil stream", ErrInvalidReportInput)
	}
	if len(req.Candidates) == 0 {
		return CompareReport{}, fmt.Errorf("%w: at least one candidate required", ErrInvalidReportInput)
	}
	if strings.TrimSpace(req.ScratchTrialLogPath) != "" {
		if _, err := intcourt.ScratchTrialLog(req.ScratchTrialLogPath); err != nil {
			return CompareReport{}, err
		}
	}
	ctx := CompareContext{
		Stream:              req.Stream,
		Config:              req.Config,
		Track:               req.Track,
		BenchmarkSymbol:     strings.TrimSpace(req.BenchmarkSymbol),
		ScratchTrialLogPath: strings.TrimSpace(req.ScratchTrialLogPath),
	}
	rows, err := evaluateCompareCandidates(ctx, req.Candidates)
	if err != nil {
		return CompareReport{}, err
	}
	sortCompareRows(rows)
	return CompareReport{
		Track:            req.Track,
		BenchmarkSymbol:  ctx.BenchmarkSymbol,
		InitialCashTicks: req.Config.InitialCash.Ticks(),
		IdleCashRateBps:  req.Config.IdleCashRateBps.Int64(),
		Rows:             rows,
		Benchmark:        ExtractBenchmarkCurve(req.Stream, ctx.BenchmarkSymbol),
	}, nil
}

func evaluateCompareCandidates(ctx CompareContext, cands []CompareCandidate) ([]CompareRow, error) {
	rows := make([]CompareRow, 0, len(cands))
	for _, cand := range cands {
		out, err := resolveCompareOutcome(ctx, cand)
		if err != nil {
			return nil, err
		}
		if out.Verdict.Holdout != nil && out.Verdict.Holdout.Evaluated {
			return nil, ErrCompareHoldoutForbidden
		}
		raw := out.RawResult
		if raw == nil && out.Result != nil {
			raw = out.Result.InternalResult()
		}
		rows = append(rows, buildCompareRow(cand.Name, ctx.Config, out.Verdict, raw))
	}
	return rows, nil
}

func resolveCompareOutcome(ctx CompareContext, cand CompareCandidate) (CompareOutcome, error) {
	if cand.Evaluate != nil {
		return cand.Evaluate(ctx)
	}
	if cand.Outcome != nil {
		return *cand.Outcome, nil
	}
	return CompareOutcome{}, fmt.Errorf("%w: candidate %q has neither Evaluate nor Outcome", ErrInvalidReportInput, cand.Name)
}

func buildCompareRow(name string, cfg engine.Config, v court.Verdict, raw *intengine.RunResult) CompareRow {
	if strings.TrimSpace(name) == "" {
		name = v.StrategyName
	}
	closes := sessionClosePoints(raw)
	initTicks := cfg.InitialCash.Ticks()
	if initTicks == 0 {
		initTicks = v.Provenance.Config.InitialCashTicks
	}
	finalTicks := v.FinalEquityTicks
	if finalTicks == 0 && len(closes) > 0 {
		finalTicks = closes[len(closes)-1].Equity.Ticks()
	}
	cs := computeCurveStats(closes, initTicks, cfg.IdleCashRateBps.Int64())
	rawSR, exSR, cagr := cs.rawSharpe, cs.exSharpe, cs.cagr
	mdd := v.Appendix.MaxDrawdown
	if cs.hasCurve && mdd == 0 {
		mdd = cs.maxDD
	}
	if v.AuditMetrics != nil {
		rawSR = v.AuditMetrics.RawAnnualSharpe
		exSR = v.AuditMetrics.ExcessAnnualSharpe
		cagr = v.AuditMetrics.CAGR
		mdd = v.AuditMetrics.MaxDrawdown
	} else if !cs.hasCurve {
		exSR = v.Appendix.AnnualSharpe
	}
	retPct := 0.0
	if initTicks > 0 {
		retPct = (ticksToFloat(finalTicks-initTicks) / ticksToFloat(initTicks)) * 100.0
	}
	rejected := v.Appendix.RejectedCount
	if raw != nil && rejected == 0 {
		rejected = len(raw.RejectedOrders)
	}
	return CompareRow{
		Name:          name,
		Status:        v.Status,
		FinalEquity:   ticksToFloat(finalTicks),
		NetReturnPct:  retPct,
		CAGR:          cagr,
		RawSharpe:     rawSR,
		ExcessSharpe:  exSR,
		DSR:           v.Appendix.DSR,
		MaxDrawdown:   mdd,
		WinRate:       v.Appendix.WinRate,
		TotalTrades:   v.Appendix.TotalTrades,
		RejectedCount: rejected,
		Verdict:       v,
		Closes:        closes,
	}
}

func sortCompareRows(rows []CompareRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].ExcessSharpe != rows[j].ExcessSharpe {
			return rows[i].ExcessSharpe > rows[j].ExcessSharpe
		}
		if rows[i].FinalEquity != rows[j].FinalEquity {
			return rows[i].FinalEquity > rows[j].FinalEquity
		}
		return rows[i].Name < rows[j].Name
	})
	for i := range rows {
		rows[i].Rank = i + 1
	}
}
