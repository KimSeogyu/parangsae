package court

import (
	"context"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/eval"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func judgeBetaAudit(ctx context.Context, ec *evalContext, baseRes runtime.RunResult) (Verdict, error) {
	p1, _ := judgeCausality(ctx, causalityRunSpec{req: ec.req, cfg: ec.devCfg}, baseRes)
	p2 := judgeRealFillsAndFreshMarks(TrackBetaAudit, ec.devCfg, baseRes)
	p3, _ := judgeBetaAuditP3(ctx, ec, baseRes)
	p4, auditMetrics := computeBetaAuditP4(ec.req, ec.devMeta, baseRes, ec.devInitReporting)

	props := []forward.PropositionSummary{p1, p2, p3, p4}
	status := StatusAuditFail
	if p1.Passed && p2.Passed && p3.Passed && p4.Passed {
		status = StatusAuditPass
	}

	ret, retErr := eval.ReturnsFromCurve(baseRes.EquityCurve, ec.req.EvalReturnInterval, ec.cal)
	ec.devPeriodsPerYear = ret.PeriodsPerYear
	var dsr eval.DSRResult
	if retErr == nil {
		dsr, _ = eval.ComputeHACDSR(ret, max(1, ec.effectiveM), ec.annualSRVar, ec.srSampleN)
	}
	metrics, err := formatReceiptMetrics(baseRes, dsr, ec.devInitReporting)
	if err != nil {
		return Verdict{}, err
	}

	var anchor *forward.TrialLogAnchor
	if !ec.req.TrialLog.IsZero() {
		a, err := recordTrialRow1(ec, status, formatBetaAuditSRString(baseRes, ret, dsr), false)
		if err != nil {
			return Verdict{}, err
		}
		anchor = &a
		if updatedLog, err := forward.ReadTrialLog(ec.req.TrialLog.path); err == nil {
			ec.effectiveM = max(1, forward.CountByAssetClass(updatedLog, ec.req.AssetClass, a.TrialSeq))
		}
	}

	payload := buildReceiptPayload(receiptPayloadInput{
		ec: ec, status: status, props: props, metrics: metrics,
		auditMetrics: auditMetrics, anchor: anchor,
	})
	receipt := unsignedReceipt(payload)

	return Verdict{
		Status: status, Propositions: props, Metrics: metrics,
		AuditMetrics: auditMetrics, Receipt: receipt,
		DevEquityCurve: baseRes.EquityCurve, UnderlyingPnL: baseRes.UnderlyingPnL,
		FirstFillUs: baseRes.FirstFillUs, RejectedCount: baseRes.RejectedCount,
		PeriodsPerYear: ret.PeriodsPerYear, AssetClassAnnualSRVar: ec.annualSRVar,
		AssetClassSRSampleCount: ec.srSampleN, QuarantinedDisclosures: payload.QuarantinedDisclosures,
	}, nil
}

func formatBetaAuditSRString(res runtime.RunResult, ret eval.ReturnsSeries, dsr eval.DSRResult) string {
	if res.FillCount == 0 || len(ret.ExcessValues) < 2 || eval.SampleStd(ret.ExcessValues) <= 0 {
		return ""
	}
	s, err := eval.FormatStatFloat(dsr.AnnualSharpe)
	if err != nil {
		return ""
	}
	return s
}

func judgeBetaAuditP3(ctx context.Context, ec *evalContext, baseRes runtime.RunResult) (forward.PropositionSummary, edgeMetrics) {
	prop := forward.PropositionSummary{ID: "P3"}
	finalEq, rfEnd, netExcess := equitySummaryFromResult(baseRes, ec.devInitReporting)
	em := edgeMetrics{netExcess: netExcess, rfEnd: rfEnd, finalEq: finalEq}
	if baseRes.FillCount == 0 {
		prop.Summary = "zero fills executed"
		prop.Counterexample = "nothing traded, so there is no portfolio to audit: " + explainZeroFills(baseRes)
		return prop, em
	}
	if finalEq.Sign() <= 0 {
		prop.Summary = "non-positive final equity"
		prop.Counterexample = fmt.Sprintf("final=%s <= 0", finalEq.String())
		return prop, em
	}
	runSpec := edgeRunSpec{req: ec.req, cfg: ec.devCfg, initReporting: ec.devInitReporting}
	pair := runStressPair(ctx, runSpec)
	delayEq, fail := checkBetaStressOutcome("+1 bar entry delay", pair.delayCfg, pair.delayOut)
	if fail.summary != "" {
		prop.Summary = fail.summary
		prop.Counterexample = fail.counterexample
		return prop, em
	}
	costEq, fail := checkBetaStressOutcome("2x friction stress", pair.costCfg, pair.costOut)
	if fail.summary != "" {
		prop.Summary = fail.summary
		prop.Counterexample = fail.counterexample
		return prop, em
	}
	prop.Passed = true
	prop.Summary = fmt.Sprintf("final=%s > 0; survives +1bar(%s), 2x_cost(%s)",
		finalEq.String(), delayEq.String(), costEq.String())
	return prop, em
}

func checkBetaStressOutcome(label string, cfg runtime.RunConfig, out stressOutcome) (fixed.Int128, holdoutPrecheck) {
	if out.err != nil {
		return fixed.Int128{}, holdoutPrecheck{
			summary:        fmt.Sprintf("%s run failed", label),
			counterexample: fmt.Sprintf("%s error: %v", label, out.err),
		}
	}
	p2 := judgeRealFillsAndFreshMarks(TrackBetaAudit, cfg, out.res)
	if !p2.Passed {
		return fixed.Int128{}, holdoutPrecheck{
			summary:        fmt.Sprintf("%s run failed accounting/mark check", label),
			counterexample: fmt.Sprintf("%s P2 failed: %s (%s)", label, p2.Summary, p2.Counterexample),
		}
	}
	if out.res.FillCount == 0 {
		return fixed.Int128{}, holdoutPrecheck{
			summary:        fmt.Sprintf("%s run executed zero fills", label),
			counterexample: fmt.Sprintf("%s: %s", label, explainZeroFills(out.res)),
		}
	}
	finalEq, _, _ := equitySummaryFromResult(out.res, fixed.Int128{})
	if finalEq.Sign() <= 0 {
		return fixed.Int128{}, holdoutPrecheck{
			summary:        fmt.Sprintf("equity collapses under %s", label),
			counterexample: fmt.Sprintf("%s final=%s <= 0", label, finalEq.String()),
		}
	}
	return finalEq, holdoutPrecheck{}
}

func curveBucketKey(availUs int64, interval spec.ReturnInterval, cal spec.Calendar) int64 {
	if interval == spec.ReturnInterval1H && cal.Is24x7() {
		return availUs / 3_600_000_000
	}
	return int64(cal.TradingDateAt(availUs).Int())
}

func extractBenchmarkSeries(req TrialRequest, meta forward.ManifestMeta) ([]timeline.EquityPoint, error) {
	cal, err := assetClassCalendar(req.AssetClass)
	if err != nil {
		return nil, err
	}
	filter := forward.RangeFilter{Kinds: []timeline.FactKind{timeline.FactBar, timeline.FactSeries}}
	var benchKey uint32
	if meta.Interner != nil {
		if k, ok := meta.Interner.KeyFor(req.BenchmarkID); ok {
			benchKey = k
			filter.InstrumentKeys = []uint32{k}
		}
	}
	if benchKey == 0 {
		filter.Kinds = []timeline.FactKind{timeline.FactSeries}
	}
	it, _, err := req.FactFactory.Open(req.DevManifestPath, filter)
	if err != nil {
		return nil, err
	}
	defer func() { _ = it.Close() }()
	return collectBenchmarkPoints(it, req, benchKey, cal)
}

func collectBenchmarkPoints(it forward.FactIterator, req TrialRequest, benchKey uint32, cal spec.Calendar) ([]timeline.EquityPoint, error) {
	var out []timeline.EquityPoint
	buckets := make(map[int64]int)
	for {
		f, ok := it.Next()
		if !ok {
			break
		}
		px, match := benchmarkPriceFromFact(f, req, benchKey)
		if !match || px.Sign() <= 0 {
			continue
		}
		key := curveBucketKey(f.TS.SourceAvailable, req.EvalReturnInterval, cal)
		pt := timeline.EquityPoint{AvailUs: f.TS.SourceAvailable, Equity: px, RFBenchmark: fixed.ScaleInt128}
		if idx, seen := buckets[key]; seen {
			out[idx] = pt
		} else {
			buckets[key] = len(out)
			out = append(out, pt)
		}
	}
	if err := it.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func benchmarkPriceFromFact(f timeline.Fact, req TrialRequest, benchKey uint32) (fixed.Int128, bool) {
	switch f.Kind {
	case timeline.FactBar:
		if benchKey == 0 || f.InstrumentKey != benchKey {
			return fixed.Int128{}, false
		}
		b, ok := f.Bar()
		if !ok || b.Flags&timeline.FactFlagBarDelisted != 0 {
			return fixed.Int128{}, false
		}
		return b.Close, true
	case timeline.FactSeries:
		return benchmarkSeriesPrice(f, req, benchKey)
	default:
		return fixed.Int128{}, false
	}
}

func benchmarkSeriesPrice(f timeline.Fact, req TrialRequest, benchKey uint32) (fixed.Int128, bool) {
	sm, ok := f.SeriesMeta()
	if !ok {
		return fixed.Int128{}, false
	}
	if benchKey != 0 && f.InstrumentKey == benchKey {
		return sm.Value, true
	}
	if sm.Series == req.BenchmarkID.NativeSymbol || sm.Symbol == req.BenchmarkID.NativeSymbol || sm.Symbol == req.BenchmarkID.String() {
		return sm.Value, true
	}
	return fixed.Int128{}, false
}
