package report

import (
	"fmt"
	"html/template"
	"math"

	"github.com/KimSeogyu/parangsae/court"
	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/fixed"
	intengine "github.com/KimSeogyu/parangsae/internal/engine"
	inteval "github.com/KimSeogyu/parangsae/internal/eval"
	intledger "github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/timeline"
)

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
	CodeVersion    string
	Metrics        tearsheetMetrics
	HasAudit       bool
	Audit          *court.BetaAuditMetrics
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

func buildTearsheetView(v court.Verdict, res *intengine.RunResult, benchmark []engine.EquityPoint) tearsheetView {
	closes := sessionClosePoints(res)
	rfSeries := buildRiskFreeCurve(v.Provenance.Config.InitialCashTicks, v.Provenance.Config.IdleCashRateBps, closes)
	benchSeries := alignBenchmarkToStart(closes, benchmark, v.Provenance.Config.InitialCashTicks)
	ddSeries := computeDrawdownPctSeries(closes)
	metrics := computeTearsheetMetrics(v, res, closes)
	top1, hasTrades := computeTop1Attribution(res)
	monthly := computeMonthlyHeatmap(closes)
	return tearsheetView{
		StrategyName:   v.StrategyName,
		HypothesisID:   v.HypothesisID,
		Status:         string(v.Status),
		StatusClass:    statusCSSClass(v.Status),
		TrackLabel:     trackDisplayLabel(v.Track),
		DateRange:      formatDateRange(closes),
		TrialsM:        v.CumulativeTrialsM,
		PreregShort:    shortDigest(v.PreregSHA256),
		PreregFull:     v.PreregSHA256,
		CodeVersion:    shortDigest(v.Provenance.CodeVersion),
		Metrics:        metrics,
		HasAudit:       v.AuditMetrics != nil,
		Audit:          v.AuditMetrics,
		Top1:           top1,
		HasTrades:      hasTrades,
		MonthlyRows:    monthly,
		HasMonthly:     len(monthly) > 0,
		EquityChartSVG: buildEquityChartSVG(closes, rfSeries, benchSeries, v.AuditMetrics),
		DrawdownSVG:    buildDrawdownChartSVG(closes, ddSeries),
		Propositions:   buildPropositionViews(v.Propositions),
	}
}

func statusCSSClass(s court.Status) string {
	switch s {
	case court.StatusProvenValid, court.StatusAuditPass:
		return "badge-pass"
	case court.StatusDevPass, court.StatusUncountedPass:
		return "badge-warn"
	default:
		return "badge-fail"
	}
}

func trackDisplayLabel(t court.Track) string {
	if t == court.TrackBetaAudit {
		return "Portfolio / Beta Audit"
	}
	return "4-Proposition Alpha Court"
}

func shortDigest(s string) string {
	if len(s) <= 16 {
		return s
	}
	return s[:16] + "..."
}

func formatDateRange(closes []engine.EquityPoint) string {
	if len(closes) == 0 {
		return "N/A"
	}
	return closes[0].Date.ISO() + " to " + closes[len(closes)-1].Date.ISO()
}

func sessionClosePoints(res *intengine.RunResult) []engine.EquityPoint {
	if res == nil || len(res.EquityCurve) == 0 {
		return nil
	}
	out := make([]engine.EquityPoint, 0, len(res.EquityCurve))
	for _, pt := range res.EquityCurve {
		if n := len(out); n > 0 && out[n-1].Date == pt.Date {
			out[n-1] = pt
			continue
		}
		out = append(out, pt)
	}
	return out
}

func buildRiskFreeCurve(initCashTicks, idleRateBps int64, closes []engine.EquityPoint) []float64 {
	if len(closes) == 0 {
		return nil
	}
	if initCashTicks <= 0 {
		initCashTicks = closes[0].Equity.Ticks()
	}
	out := make([]float64, len(closes))
	rfLed := intledger.New(fixed.NewCash(initCashTicks), intledger.AccountingFIFO)
	rate := fixed.NewBps(idleRateBps)
	out[0] = ticksToFloat(rfLed.Cash.Ticks())
	for i := 1; i < len(closes); i++ {
		days := closes[i].Date.DaysSince(closes[i-1].Date)
		if days > 0 {
			_ = rfLed.AccrueIdleCashInterest(rate, days)
		}
		out[i] = ticksToFloat(rfLed.Cash.Ticks())
	}
	return out
}

func benchMapByDate(bench []engine.EquityPoint) map[timeline.Date]float64 {
	byDate := make(map[timeline.Date]float64, len(bench))
	for _, pt := range bench {
		if pt.Equity.Ticks() > 0 {
			byDate[pt.Date] = ticksToFloat(pt.Equity.Ticks())
		}
	}
	return byDate
}

func alignBenchmarkToStart(closes, bench []engine.EquityPoint, initCashTicks int64) []float64 {
	if len(closes) < 2 || len(bench) < 2 {
		return nil
	}
	byDate := benchMapByDate(bench)
	baseEq := ticksToFloat(initCashTicks)
	if baseEq <= 0 {
		baseEq = ticksToFloat(closes[0].Equity.Ticks())
	}
	out := make([]float64, len(closes))
	firstBench, lastScaled := 0.0, 0.0
	for i, pt := range closes {
		v := byDate[pt.Date]
		if v > 0 {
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

func computeDrawdownPctSeries(closes []engine.EquityPoint) []float64 {
	if len(closes) == 0 {
		return nil
	}
	out := make([]float64, len(closes))
	peak := 0.0
	for i, pt := range closes {
		eq := ticksToFloat(pt.Equity.Ticks())
		if eq > peak {
			peak = eq
		}
		if peak > 0 {
			dd := max(-100.0, ((eq-peak)/peak)*100.0)
			out[i] = dd
		}
	}
	return out
}

type curveStats struct {
	cagr       float64
	annualVol  float64
	rawSharpe  float64
	exSharpe   float64
	maxDD      float64
	hasCurve   bool
	finalTicks int64
}

func computeCurveStats(closes []engine.EquityPoint, initCashTicks, idleRateBps int64) curveStats {
	if len(closes) < 2 {
		return curveStats{}
	}
	n := len(closes)
	dates := make([]timeline.Date, n)
	ticks := make([]int64, n)
	eq := make([]float64, n)
	for i, pt := range closes {
		dates[i] = pt.Date
		ticks[i] = pt.Equity.Ticks()
		eq[i] = ticksToFloat(pt.Equity.Ticks())
	}
	st := curveStats{hasCurve: true, finalTicks: ticks[n-1]}
	if mdd, err := inteval.MaxDrawdown(eq); err == nil {
		st.maxDD = mdd
	}
	if initCashTicks > 0 && ticks[n-1] > 0 {
		if days := float64(closes[n-1].Date.DaysSince(closes[0].Date)); days > 0 {
			st.cagr = math.Pow(ticksToFloat(ticks[n-1])/ticksToFloat(initCashTicks), 365.25/days) - 1
		}
	}
	rawRet, rawP := inteval.DailyExcessReturns(dates, ticks, fixed.NewBps(0))
	if len(rawRet) >= 2 && rawP > 0 {
		st.rawSharpe = inteval.AnnualizedSharpe(rawRet, rawP)
		st.annualVol = inteval.SampleStd(rawRet) * math.Sqrt(rawP)
	}
	exRet, exP := inteval.DailyExcessReturns(dates, ticks, fixed.NewBps(idleRateBps))
	if len(exRet) >= 2 && exP > 0 {
		st.exSharpe = inteval.AnnualizedSharpe(exRet, exP)
	}
	return st
}

func computeTearsheetMetrics(v court.Verdict, res *intengine.RunResult, closes []engine.EquityPoint) tearsheetMetrics {
	initTicks := v.Provenance.Config.InitialCashTicks
	finalTicks := v.FinalEquityTicks
	if finalTicks == 0 && len(closes) > 0 {
		finalTicks = closes[len(closes)-1].Equity.Ticks()
	}
	if initTicks == 0 && len(closes) > 0 {
		initTicks = closes[0].Equity.Ticks()
	}
	cs := computeCurveStats(closes, initTicks, v.Provenance.Config.IdleCashRateBps)
	rawSR, exSR, cagr, vol := cs.rawSharpe, cs.exSharpe, cs.cagr, cs.annualVol
	mdd := v.Appendix.MaxDrawdown
	if cs.hasCurve && mdd == 0 {
		mdd = cs.maxDD
	}
	if v.AuditMetrics != nil {
		rawSR = v.AuditMetrics.RawAnnualSharpe
		exSR = v.AuditMetrics.ExcessAnnualSharpe
		cagr = v.AuditMetrics.CAGR
		vol = v.AuditMetrics.AnnualVol
		mdd = v.AuditMetrics.MaxDrawdown
	} else if !cs.hasCurve {
		exSR = v.Appendix.AnnualSharpe
	}
	retPct := 0.0
	if initTicks > 0 {
		retPct = (ticksToFloat(finalTicks-initTicks) / ticksToFloat(initTicks)) * 100.0
	}
	rejected := v.Appendix.RejectedCount
	if res != nil && rejected == 0 {
		rejected = len(res.RejectedOrders)
	}
	return tearsheetMetrics{
		InitialCash:   formatCurrency(initTicks),
		FinalEquity:   formatCurrency(finalTicks),
		NetReturnPct:  fmt.Sprintf("%+.2f%%", retPct),
		NetExcess:     formatSignedCurrency(v.NetExcessTicks),
		CAGR:          fmt.Sprintf("%+.2f%%", cagr*100.0),
		AnnualVol:     fmt.Sprintf("%.2f%%", vol*100.0),
		RawSharpe:     fmt.Sprintf("%.3f", rawSR),
		ExcessSharpe:  fmt.Sprintf("%.3f", exSR),
		DSR:           fmt.Sprintf("%.4f", v.Appendix.DSR),
		MaxDrawdown:   fmt.Sprintf("%.2f%%", mdd*100.0),
		TotalTrades:   v.Appendix.TotalTrades,
		WinningTrades: v.Appendix.WinningTrades,
		WinRate:       fmt.Sprintf("%.1f%%", v.Appendix.WinRate*100.0),
		PnLHHI:        fmt.Sprintf("%.4f", v.Appendix.PnLHHI),
		RejectedCount: rejected,
	}
}
