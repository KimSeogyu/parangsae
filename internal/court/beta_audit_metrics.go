package court

import (
	"fmt"
	"math"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/eval"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const minBenchmarkSessions = 3

type alignedAuditPoint struct {
	date       timeline.Date
	stratTicks int64
	benchTicks int64
}

func judgeBetaAuditP4(req TrialRequest, ctx judgeContext, baseRes *engine.RunResult) (Proposition, *BetaAuditMetrics) {
	prop := Proposition{
		Index: 4,
		Name:  "Beta Audit Metrics & Benchmark",
	}
	closes := sessionCloseEquity(baseRes.EquityCurve)
	metrics := computeBetaAuditMetrics(baseRes, ctx.devCfg, closes)
	benchSym := strings.TrimSpace(req.BenchmarkSymbol)
	if benchSym != "" {
		ok, reason := populateBenchmarkMetrics(&metrics, closes, ctx.devStream, benchSym)
		if !ok {
			prop.Summary = "benchmark reconciliation failed"
			prop.Counterexample = reason
			return prop, &metrics
		}
	}
	if !auditMetricsFinite(&metrics) {
		prop.Summary = "non-finite beta audit metrics"
		prop.Counterexample = "one or more BetaAuditMetrics fields are NaN or Inf"
		return prop, &metrics
	}
	prop.Passed = true
	prop.Summary = formatBetaAuditSummary(metrics)
	return prop, &metrics
}

func formatBetaAuditSummary(m BetaAuditMetrics) string {
	base := fmt.Sprintf("raw_sr=%.4f ex_sr=%.4f cagr=%.4f vol=%.4f mdd=%.4f rejected=%d",
		m.RawAnnualSharpe, m.ExcessAnnualSharpe, m.CAGR, m.AnnualVol, m.MaxDrawdown, m.RejectedCount)
	if m.BenchmarkSymbol == "" {
		return base
	}
	return fmt.Sprintf("%s bench(%s cagr=%.4f sr=%.4f te=%.4f ir=%.4f beta=%.4f)",
		base, m.BenchmarkSymbol, m.BenchmarkCAGR, m.BenchmarkSharpe, m.TrackingError, m.InformationRatio, m.Beta)
}

func computeBetaAuditMetrics(baseRes *engine.RunResult, cfg engine.RunConfig, closes []engine.EquityPoint) BetaAuditMetrics {
	m := BetaAuditMetrics{
		RejectedCount: len(baseRes.RejectedOrders),
		CAGR:          computeAuditCAGR(closes, cfg.InitialCash),
	}
	n := len(closes)
	if n == 0 {
		return m
	}
	dates := make([]timeline.Date, n)
	ticks := make([]int64, n)
	eqFloats := make([]float64, n)
	for i, pt := range closes {
		dates[i] = pt.Date
		ticks[i] = pt.Equity.Ticks()
		eqFloats[i] = float64(pt.Equity.Ticks()) / float64(fixed.Scale)
	}
	if mdd, err := eval.MaxDrawdown(eqFloats); err == nil {
		m.MaxDrawdown = mdd
	}
	rawRet, rawPeriods := eval.DailyExcessReturns(dates, ticks, fixed.NewBps(0))
	if len(rawRet) >= 2 && rawPeriods > 0 {
		m.RawAnnualSharpe = eval.AnnualizedSharpe(rawRet, rawPeriods)
		m.AnnualVol = eval.SampleStd(rawRet) * math.Sqrt(rawPeriods)
	}
	exRet, exPeriods := eval.DailyExcessReturns(dates, ticks, cfg.IdleCashRateBps)
	if len(exRet) >= 2 && exPeriods > 0 {
		m.ExcessAnnualSharpe = eval.AnnualizedSharpe(exRet, exPeriods)
	}
	return m
}

func computeAuditCAGR(closes []engine.EquityPoint, initCash fixed.Cash) float64 {
	if len(closes) < 2 || initCash.Ticks() <= 0 {
		return 0
	}
	days := float64(closes[len(closes)-1].Date.DaysSince(closes[0].Date))
	if days <= 0 {
		return 0
	}
	initEq := float64(initCash.Ticks()) / float64(fixed.Scale)
	finalEq := float64(closes[len(closes)-1].Equity.Ticks()) / float64(fixed.Scale)
	if finalEq <= 0 {
		return -1
	}
	return math.Pow(finalEq/initEq, 365.25/days) - 1
}

func populateBenchmarkMetrics(m *BetaAuditMetrics, closes []engine.EquityPoint, stream *timeline.Stream, benchSym string) (bool, string) {
	m.BenchmarkSymbol = benchSym
	benchByDate := extractBenchmarkCloses(stream, benchSym)
	if len(benchByDate) == 0 {
		return false, fmt.Sprintf("benchmark symbol %q not found in stream", benchSym)
	}
	aligned := alignBenchmarkSeries(closes, benchByDate)
	if len(aligned) < minBenchmarkSessions {
		return false, fmt.Sprintf("benchmark %q has %d aligned sessions (< %d required for >= 2 returns)", benchSym, len(aligned), minBenchmarkSessions)
	}
	ar := computeAlignedReturns(aligned)
	if ar.totalDays <= 0 {
		return false, fmt.Sprintf("benchmark %q aligned span has non-positive calendar days", benchSym)
	}
	periodsPerYear := 365.25 * float64(len(ar.benchRet)) / float64(ar.totalDays)
	firstBench := float64(aligned[0].benchTicks)
	lastBench := float64(aligned[len(aligned)-1].benchTicks)
	m.BenchmarkCAGR = math.Pow(lastBench/firstBench, 365.25/float64(ar.totalDays)) - 1
	m.BenchmarkSharpe = eval.AnnualizedSharpe(ar.benchRet, periodsPerYear)
	m.TrackingError = eval.SampleStd(ar.diffRet) * math.Sqrt(periodsPerYear)
	if m.TrackingError > 0 {
		m.InformationRatio = eval.Mean(ar.diffRet) * periodsPerYear / m.TrackingError
	}
	m.Beta = computeSampleBeta(ar.stratRet, ar.benchRet)
	return true, ""
}

func extractBenchmarkCloses(stream *timeline.Stream, benchSym string) map[timeline.Date]int64 {
	out := make(map[timeline.Date]int64)
	if stream == nil || stream.Len() == 0 {
		return out
	}
	lastAv, ok := stream.LastAvailable()
	if !ok {
		return out
	}
	cur := stream.Cursor()
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	for {
		cf, hasNext := cur.NextAt(endDT)
		if !hasNext {
			return out
		}
		sym, bar, isBar := marketBarOf(cf.Value())
		if !isBar || sym != benchSym || !bar.VerifiedRaw || bar.IsDelisted || bar.RawClose.Ticks() <= 0 {
			continue
		}
		out[bar.Date] = bar.RawClose.Ticks()
	}
}

func alignBenchmarkSeries(closes []engine.EquityPoint, benchByDate map[timeline.Date]int64) []alignedAuditPoint {
	out := make([]alignedAuditPoint, 0, len(closes))
	for _, pt := range closes {
		if pt.Equity.Ticks() <= 0 {
			continue
		}
		bTicks := benchByDate[pt.Date]
		if bTicks <= 0 {
			continue
		}
		out = append(out, alignedAuditPoint{
			date:       pt.Date,
			stratTicks: pt.Equity.Ticks(),
			benchTicks: bTicks,
		})
	}
	return out
}

type alignedReturnSeries struct {
	stratRet  []float64
	benchRet  []float64
	diffRet   []float64
	totalDays int64
}

func computeAlignedReturns(aligned []alignedAuditPoint) alignedReturnSeries {
	n := len(aligned) - 1
	out := alignedReturnSeries{
		stratRet: make([]float64, n),
		benchRet: make([]float64, n),
		diffRet:  make([]float64, n),
	}
	for i := 1; i < len(aligned); i++ {
		out.totalDays += aligned[i].date.DaysSince(aligned[i-1].date)
		sr := float64(aligned[i].stratTicks-aligned[i-1].stratTicks) / float64(aligned[i-1].stratTicks)
		br := float64(aligned[i].benchTicks-aligned[i-1].benchTicks) / float64(aligned[i-1].benchTicks)
		out.stratRet[i-1] = sr
		out.benchRet[i-1] = br
		out.diffRet[i-1] = sr - br
	}
	return out
}

func computeSampleBeta(stratRet, benchRet []float64) float64 {
	if len(stratRet) < 2 || len(stratRet) != len(benchRet) || eval.SampleStd(benchRet) == 0 {
		return 0
	}
	meanS := eval.Mean(stratRet)
	meanB := eval.Mean(benchRet)
	var covSum, varSum float64
	for i := range stratRet {
		ds := stratRet[i] - meanS
		db := benchRet[i] - meanB
		covSum += ds * db
		varSum += db * db
	}
	if varSum <= 0 {
		return 0
	}
	beta := covSum / varSum
	if !isFiniteFloat(beta) {
		return 0
	}
	return beta
}
