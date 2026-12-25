package court

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/eval"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const minBenchmarkSessions = 3

type benchmarkAlignPoint struct {
	availUs int64
	strat   fixed.Int128
	bench   fixed.Int128
}

func explainZeroFills(res runtime.RunResult) string {
	if len(res.EquityCurve) == 0 {
		return "the stream has no data in the audited period"
	}
	if res.RejectedCount > 0 && len(res.RejectReasonCounts) > 0 {
		reasons := slices.Sorted(maps.Keys(res.RejectReasonCounts))
		top := slices.MaxFunc(reasons, func(a, b string) int {
			return cmp.Compare(res.RejectReasonCounts[a], res.RejectReasonCounts[b])
		})
		return fmt.Sprintf("rejected orders: %d, most often for %q (%d)", res.RejectedCount, top, res.RejectReasonCounts[top])
	}
	if res.SentOrderCount == 0 {
		return "the strategy sent no order"
	}
	return fmt.Sprintf("orders sent: %d, but the stream ended before any could fill", res.SentOrderCount)
}

func int128ToFloat(v fixed.Int128) float64 {
	if v.IsZero() {
		return 0
	}
	f, _ := v.BigInt().Float64()
	return f / float64(fixed.Scale)
}

func computeAuditCAGR(curve []timeline.EquityPoint, initEq fixed.Int128) float64 {
	if len(curve) < 2 || initEq.Sign() <= 0 {
		return 0
	}
	days := float64(curve[len(curve)-1].AvailUs-curve[0].AvailUs) / (86_400_000_000.0)
	if days <= 0 {
		return 0
	}
	initF := int128ToFloat(initEq)
	finalF := int128ToFloat(curve[len(curve)-1].Equity)
	if initF <= 0 {
		return 0
	}
	if finalF <= 0 {
		return -1
	}
	return math.Pow(finalF/initF, 365.25/days) - 1
}

type betaAuditMetricValues struct {
	rawSR     float64
	exSR      float64
	totalRet  float64
	cagr      float64
	annVol    float64
	benchCAGR float64
	benchSR   float64
	te        float64
	ir        float64
	beta      float64
	mdd       float64
	turnover  float64
}

func computeBetaAuditP4(req TrialRequest, devMeta forward.ManifestMeta, baseRes runtime.RunResult, initRep fixed.Int128) (forward.PropositionSummary, *forward.BetaAuditMetrics) {
	prop := forward.PropositionSummary{ID: "P4"}
	cal, err := assetClassCalendar(req.AssetClass)
	if err != nil {
		prop.Summary = "invalid asset class calendar"
		prop.Counterexample = err.Error()
		return prop, nil
	}
	vals := computeBaseAuditValues(req, baseRes, initRep, cal)
	benchSym := ""
	if !req.BenchmarkID.IsZero() {
		benchSym = req.BenchmarkID.String()
		if err := computeBenchmarkAuditValues(benchmarkAuditReq{
			req: req, devMeta: devMeta, baseRes: baseRes, cal: cal,
		}, &vals); err != nil {
			prop.Summary = "benchmark reconciliation failed"
			prop.Counterexample = err.Error()
			m, _ := formatBetaAuditMetrics(vals, benchSym, baseRes)
			return prop, m
		}
	}
	metrics, err := formatBetaAuditMetrics(vals, benchSym, baseRes)
	if err != nil {
		prop.Summary = "non-finite beta audit metrics"
		prop.Counterexample = err.Error()
		return prop, metrics
	}
	prop.Passed = true
	prop.Summary = fmt.Sprintf("raw_sr=%s ex_sr=%s cagr=%s vol=%s mdd=%s rejected=%d",
		metrics.RawAnnualSharpe, metrics.ExcessAnnualSharpe, metrics.CAGR, metrics.AnnualVol, metrics.MaxDrawdown, metrics.RejectedCount)
	return prop, metrics
}

func computeBaseAuditValues(req TrialRequest, baseRes runtime.RunResult, initRep fixed.Int128, cal spec.Calendar) betaAuditMetricValues {
	var vals betaAuditMetricValues
	if len(baseRes.EquityCurve) > 0 && initRep.Sign() > 0 {
		finalF := int128ToFloat(baseRes.EquityCurve[len(baseRes.EquityCurve)-1].Equity)
		initF := int128ToFloat(initRep)
		vals.totalRet = finalF/initF - 1
	}
	vals.cagr = computeAuditCAGR(baseRes.EquityCurve, initRep)
	eqF := make([]float64, len(baseRes.EquityCurve))
	for i, pt := range baseRes.EquityCurve {
		eqF[i] = int128ToFloat(pt.Equity)
	}
	if mdd, err := eval.MaxDrawdown(eqF); err == nil {
		vals.mdd = mdd
	}
	ret, err := eval.ReturnsFromCurve(baseRes.EquityCurve, req.EvalReturnInterval, cal)
	if err == nil && ret.EffectivePeriods >= 2 {
		vals.rawSR = eval.AnnualizedSharpe(ret.RawValues, ret.PeriodsPerYear)
		vals.exSR = eval.AnnualizedSharpe(ret.ExcessValues, ret.PeriodsPerYear)
		vals.annVol = eval.SampleStd(ret.RawValues) * math.Sqrt(ret.PeriodsPerYear)
		if avgEq := eval.Mean(eqF); avgEq > 0 && ret.EffectivePeriods > 0 {
			halfNotional := int128ToFloat(baseRes.TotalFillNotionalReporting) / 2.0
			vals.turnover = (halfNotional / avgEq) * (ret.PeriodsPerYear / float64(ret.EffectivePeriods))
		}
	}
	return vals
}

type benchmarkAuditReq struct {
	req     TrialRequest
	devMeta forward.ManifestMeta
	baseRes runtime.RunResult
	cal     spec.Calendar
}

func computeBenchmarkAuditValues(in benchmarkAuditReq, vals *betaAuditMetricValues) error {
	benchPts, err := extractBenchmarkSeries(in.req, in.devMeta)
	if err != nil {
		return err
	}
	if len(benchPts) == 0 {
		return fmt.Errorf("benchmark %q not found in development stream", in.req.BenchmarkID.String())
	}
	aligned := alignCurves(in.baseRes.EquityCurve, benchPts, in.req.EvalReturnInterval, in.cal)
	if len(aligned) < minBenchmarkSessions {
		return fmt.Errorf("benchmark %q has %d aligned sessions (< %d required)", in.req.BenchmarkID.String(), len(aligned), minBenchmarkSessions)
	}
	stratCurve := make([]timeline.EquityPoint, len(aligned))
	benchCurve := make([]timeline.EquityPoint, len(aligned))
	for i, a := range aligned {
		stratCurve[i] = timeline.EquityPoint{AvailUs: a.availUs, Equity: a.strat, RFBenchmark: fixed.ScaleInt128}
		benchCurve[i] = timeline.EquityPoint{AvailUs: a.availUs, Equity: a.bench, RFBenchmark: fixed.ScaleInt128}
	}
	sRet, err := eval.ReturnsFromCurve(stratCurve, in.req.EvalReturnInterval, in.cal)
	if err != nil {
		return err
	}
	bRet, err := eval.ReturnsFromCurve(benchCurve, in.req.EvalReturnInterval, in.cal)
	if err != nil {
		return err
	}
	if len(sRet.RawValues) != len(bRet.RawValues) || len(sRet.RawValues) < 2 {
		return fmt.Errorf("insufficient aligned benchmark returns")
	}
	vals.benchCAGR = computeAuditCAGR(benchCurve, aligned[0].bench)
	vals.benchSR = eval.AnnualizedSharpe(bRet.RawValues, bRet.PeriodsPerYear)
	diff := make([]float64, len(sRet.RawValues))
	for i := range diff {
		diff[i] = sRet.RawValues[i] - bRet.RawValues[i]
	}
	vals.te = eval.SampleStd(diff) * math.Sqrt(sRet.PeriodsPerYear)
	if vals.te > 0 {
		vals.ir = eval.Mean(diff) * sRet.PeriodsPerYear / vals.te
	}
	vals.beta = computeSampleBeta(sRet.RawValues, bRet.RawValues)
	return nil
}

func alignCurves(strat, bench []timeline.EquityPoint, interval spec.ReturnInterval, cal spec.Calendar) []benchmarkAlignPoint {
	byKey := make(map[int64]fixed.Int128, len(bench))
	for _, pt := range bench {
		if pt.Equity.Sign() > 0 {
			byKey[curveBucketKey(pt.AvailUs, interval, cal)] = pt.Equity
		}
	}
	out := make([]benchmarkAlignPoint, 0, len(strat))
	for _, pt := range strat {
		if pt.Equity.Sign() <= 0 {
			continue
		}
		if bPx, ok := byKey[curveBucketKey(pt.AvailUs, interval, cal)]; ok {
			out = append(out, benchmarkAlignPoint{availUs: pt.AvailUs, strat: pt.Equity, bench: bPx})
		}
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
	if math.IsNaN(beta) || math.IsInf(beta, 0) {
		return 0
	}
	return beta
}

func formatBetaAuditMetrics(vals betaAuditMetricValues, benchSym string, baseRes runtime.RunResult) (*forward.BetaAuditMetrics, error) {
	strs := make([]string, 12)
	inputs := [12]float64{
		vals.rawSR, vals.exSR, vals.totalRet, vals.cagr, vals.annVol,
		vals.benchCAGR, vals.benchSR, vals.te, vals.ir, vals.beta, vals.mdd, vals.turnover,
	}
	for i, f := range inputs {
		s, err := eval.FormatStatFloat(f)
		if err != nil {
			return nil, err
		}
		strs[i] = s
	}
	zeroReason := ""
	if baseRes.FillCount == 0 {
		zeroReason = explainZeroFills(baseRes)
	}
	return &forward.BetaAuditMetrics{
		RawAnnualSharpe:    strs[0],
		ExcessAnnualSharpe: strs[1],
		TotalReturn:        strs[2],
		CAGR:               strs[3],
		AnnualVol:          strs[4],
		BenchmarkSymbol:    benchSym,
		BenchmarkCAGR:      strs[5],
		BenchmarkSharpe:    strs[6],
		TrackingError:      strs[7],
		InformationRatio:   strs[8],
		Beta:               strs[9],
		MaxDrawdown:        strs[10],
		Turnover:           strs[11],
		RejectedCount:      baseRes.RejectedCount,
		ZeroFillReason:     zeroReason,
	}, nil
}
