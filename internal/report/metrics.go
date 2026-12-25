package report

import (
	"fmt"
	"html/template"
	"math"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type verdictMeta struct {
	strategyName string
	hypothesisID string
	track        string
	trialsM      int
	preregFull   string
	codeFull     string
	initCash     float64
	interval     spec.ReturnInterval
	cal          spec.Calendar
}

type tearsheetAuditView struct {
	BenchmarkSymbol  string
	BenchmarkCAGR    string
	BenchmarkSharpe  string
	TrackingError    string
	InformationRatio string
	Beta             string
}

type tearsheetView struct {
	StrategyName   string
	HypothesisID   string
	Status         string
	StatusClass    string
	TrackLabel     string
	DateRange      string
	TrialsM        int
	PreregShort    string
	PreregFull     string
	CodeShort      string
	CodeFull       string
	Metrics        tearsheetMetrics
	HasAudit       bool
	Audit          *tearsheetAuditView
	Top1           top1Attribution
	HasTrades      bool
	MonthlyRows    []monthlyReturnRow
	HasMonthly     bool
	EquityChartSVG template.HTML
	DrawdownSVG    template.HTML
	Propositions   []propositionView
}

type tearsheetMetrics struct {
	InitialCash   string
	FinalEquity   string
	NetReturnPct  string
	NetExcess     string
	CAGR          string
	AnnualVol     string
	RawSharpe     string
	ExcessSharpe  string
	DSR           string
	MaxDrawdown   string
	TotalTrades   int
	WinningTrades int
	WinRate       string
	PnLHHI        string
	RejectedCount int
}

type benchAlignSpec struct {
	initCash float64
	interval spec.ReturnInterval
	cal      spec.Calendar
}

func buildTearsheetView(v court.Verdict, devCurve, benchCurve []timeline.EquityPoint) tearsheetView {
	meta := extractVerdictMeta(v)
	closes := sessionClosePoints(devCurve, meta.interval, meta.cal)
	rfSeries := buildRiskFreeCurve(closes, meta.initCash)
	benchSeries := alignBenchmarkToStart(closes, benchCurve, benchAlignSpec{
		initCash: meta.initCash,
		interval: meta.interval,
		cal:      meta.cal,
	})
	ddSeries := computeDrawdownPctSeries(closes)
	metrics := computeTearsheetMetrics(v, devCurve, closes, meta)
	top1, hasTrades := computeTop1Attribution(v.UnderlyingPnL)
	monthly := computeMonthlyHeatmap(closes)
	auditView := buildAuditView(v.AuditMetrics)
	return tearsheetView{
		StrategyName:   meta.strategyName,
		HypothesisID:   meta.hypothesisID,
		Status:         v.Status,
		StatusClass:    statusCSSClass(v.Status),
		TrackLabel:     trackDisplayLabel(meta.track),
		DateRange:      formatDateRange(closes),
		TrialsM:        meta.trialsM,
		PreregShort:    shortDigest(meta.preregFull),
		PreregFull:     meta.preregFull,
		CodeShort:      shortDigest(meta.codeFull),
		CodeFull:       meta.codeFull,
		Metrics:        metrics,
		HasAudit:       auditView != nil,
		Audit:          auditView,
		Top1:           top1,
		HasTrades:      hasTrades,
		MonthlyRows:    monthly,
		HasMonthly:     len(monthly) > 0,
		EquityChartSVG: buildEquityChartSVG(closes, rfSeries, benchSeries, v.AuditMetrics),
		DrawdownSVG:    buildDrawdownChartSVG(closes, ddSeries),
		Propositions:   buildPropositionViews(v.Propositions),
	}
}

func extractVerdictMeta(v court.Verdict) verdictMeta {
	cal, _ := spec.CalendarByName("24x7")
	meta := verdictMeta{
		track:    court.TrackAlpha,
		interval: spec.ReturnInterval1D,
		cal:      cal,
	}
	if v.AuditMetrics != nil {
		meta.track = court.TrackBetaAudit
	}
	if v.Receipt == nil {
		return meta
	}
	p := v.Receipt.Payload
	meta.strategyName = p.StrategyID
	meta.hypothesisID = p.HypothesisID
	if p.Track != "" {
		meta.track = p.Track
	}
	meta.trialsM = p.CumulativeTrialsM
	meta.preregFull = p.PreregSHA256
	meta.codeFull = p.CourtCodeVersion
	meta.initCash = parseInt128Float(p.InitialCapitalReporting)
	if p.EvalReturnInterval != "" {
		meta.interval = p.EvalReturnInterval
	}
	if c, err := assetClassCalendar(p.AssetClass); err == nil {
		meta.cal = c
	}
	return meta
}

func statusCSSClass(s string) string {
	switch s {
	case court.StatusProvenValid, court.StatusAuditPass:
		return "badge-pass"
	case court.StatusDevPass, court.StatusUncountedPass:
		return "badge-warn"
	default:
		return "badge-fail"
	}
}

func trackDisplayLabel(t string) string {
	if t == court.TrackBetaAudit {
		return "Portfolio / Beta Audit"
	}
	return "4-Proposition Alpha Court"
}

func formatDateRange(closes []curvePoint) string {
	if len(closes) == 0 {
		return "N/A"
	}
	return closes[0].date.ISO() + " to " + closes[len(closes)-1].date.ISO()
}

func alignBenchmarkToStart(closes []curvePoint, bench []timeline.EquityPoint, as benchAlignSpec) []float64 {
	if len(closes) < 2 || len(bench) < 2 {
		return nil
	}
	byKey := make(map[int64]float64, len(bench))
	for _, pt := range bench {
		if pt.Equity.Sign() > 0 {
			byKey[curveBucketKey(pt.AvailUs, as.interval, as.cal)] = int128ToFloat(pt.Equity)
		}
	}
	baseEq := as.initCash
	if baseEq <= 0 {
		baseEq = closes[0].equity
	}
	out := make([]float64, len(closes))
	firstBench, lastScaled := 0.0, 0.0
	for i, pt := range closes {
		if v := byKey[pt.key]; v > 0 {
			if firstBench == 0 {
				firstBench = v
			}
			lastScaled = baseEq * (v / firstBench)
			out[i] = lastScaled
			continue
		}
		if lastScaled > 0 {
			out[i] = lastScaled
			continue
		}
		out[i] = math.NaN()
	}
	if firstBench == 0 {
		return nil
	}
	return out
}

func computeTearsheetMetrics(v court.Verdict, devCurve []timeline.EquityPoint, closes []curvePoint, meta verdictMeta) tearsheetMetrics {
	initF, finalF, netExF := resolveCashFigures(v, closes, meta.initCash)
	cs := computeCurveStats(devCurve, initF, meta.interval, meta.cal)
	rawSR, exSR, cagr, vol, mdd := cs.rawSharpe, cs.exSharpe, cs.cagr, cs.annualVol, cs.maxDD
	dsrVal := parseStatFloat(v.Metrics.DSR)
	winRate := parseStatFloat(v.Metrics.WinRate)
	pnlHHI := parseStatFloat(v.Metrics.PnLHHI)
	if v.Metrics.Sharpe != "" {
		exSR = parseStatFloat(v.Metrics.Sharpe)
	}
	if v.Metrics.MaxDrawdown != "" {
		mdd = parseStatFloat(v.Metrics.MaxDrawdown)
	}
	if v.AuditMetrics != nil {
		rawSR = parseStatFloat(v.AuditMetrics.RawAnnualSharpe)
		exSR = parseStatFloat(v.AuditMetrics.ExcessAnnualSharpe)
		cagr = parseStatFloat(v.AuditMetrics.CAGR)
		vol = parseStatFloat(v.AuditMetrics.AnnualVol)
		mdd = parseStatFloat(v.AuditMetrics.MaxDrawdown)
	}
	retPct := 0.0
	if initF > 0 {
		retPct = ((finalF - initF) / initF) * 100.0
	}
	winningTrades := int(math.Round(winRate * float64(v.Metrics.TradeCount)))
	return tearsheetMetrics{
		InitialCash:   formatCurrencyFloat(initF),
		FinalEquity:   formatCurrencyFloat(finalF),
		NetReturnPct:  fmt.Sprintf("%+.2f%%", retPct),
		NetExcess:     formatSignedFloat(netExF),
		CAGR:          fmt.Sprintf("%+.2f%%", cagr*100.0),
		AnnualVol:     fmt.Sprintf("%.2f%%", vol*100.0),
		RawSharpe:     fmt.Sprintf("%.3f", rawSR),
		ExcessSharpe:  fmt.Sprintf("%.3f", exSR),
		DSR:           fmt.Sprintf("%.4f", dsrVal),
		MaxDrawdown:   fmt.Sprintf("%.2f%%", mdd*100.0),
		TotalTrades:   v.Metrics.TradeCount,
		WinningTrades: winningTrades,
		WinRate:       fmt.Sprintf("%.1f%%", winRate*100.0),
		PnLHHI:        fmt.Sprintf("%.4f", pnlHHI),
		RejectedCount: v.RejectedCount,
	}
}

func resolveCashFigures(v court.Verdict, closes []curvePoint, initCash float64) (float64, float64, float64) {
	initF := initCash
	if initF == 0 && len(closes) > 0 {
		initF = closes[0].equity
	}
	finalF := parseInt128Float(v.Metrics.FinalEquity)
	if finalF == 0 && len(closes) > 0 {
		finalF = closes[len(closes)-1].equity
	}
	netExF := parseInt128Float(v.Metrics.NetExcess)
	return initF, finalF, netExF
}

func buildAuditView(am *forward.BetaAuditMetrics) *tearsheetAuditView {
	if am == nil {
		return nil
	}
	return &tearsheetAuditView{
		BenchmarkSymbol:  am.BenchmarkSymbol,
		BenchmarkCAGR:    fmt.Sprintf("%+.2f%%", parseStatFloat(am.BenchmarkCAGR)*100.0),
		BenchmarkSharpe:  fmt.Sprintf("%.3f", parseStatFloat(am.BenchmarkSharpe)),
		TrackingError:    fmt.Sprintf("%.2f%%", parseStatFloat(am.TrackingError)*100.0),
		InformationRatio: fmt.Sprintf("%.3f", parseStatFloat(am.InformationRatio)),
		Beta:             fmt.Sprintf("%.3f", parseStatFloat(am.Beta)),
	}
}
