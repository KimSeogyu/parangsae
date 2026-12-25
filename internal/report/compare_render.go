package report

import (
	"bytes"
	"fmt"
	"html/template"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/spec"
)

type compareRowView struct {
	Rank          int
	StrategyID    string
	VerdictStatus string
	StatusClass   string
	FinalEquity   float64
	NetExcess     float64
	CAGRPercent   float64
	RawSharpe     float64
	ExcessSharpe  float64
	DSR           float64
	MaxDDPercent  float64
	TradeCount    int
	FillCount     int
	WinRatePct    float64
	RejectedCount int
}

type compareView struct {
	TrackLabel      string
	DateRange       string
	BenchmarkSymbol string
	Rows            []compareRowView
	EquitySVG       template.HTML
}

func RenderCompareHTML(rep CompareReport) ([]byte, error) {
	if len(rep.Rows) == 0 {
		return nil, fmt.Errorf("%w: empty CompareReport", ErrInvalidReportInput)
	}
	vm := buildCompareView(rep)
	var buf bytes.Buffer
	if err := compareTmpl.Execute(&buf, vm); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func WriteCompareHTMLFile(path string, rep CompareReport) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("%w: empty output path", ErrInvalidReportInput)
	}
	b, err := RenderCompareHTML(rep)
	if err != nil {
		return err
	}
	return WriteArtifactFile(path, b)
}

func FormatCompareTable(rep CompareReport) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%-4s %-24s %-15s %14s %14s %9s %9s %9s %8s %7s %7s %8s\n",
		"RANK", "STRATEGY", "STATUS", "FINAL_EQ", "NET_EXCESS", "CAGR", "RAW_SR", "EX_SR", "MAX_DD", "TRADES", "FILLS", "REJECTED")
	for _, r := range rep.Rows {
		fmt.Fprintf(&sb, "%-4d %-24s %-15s %14.2f %+14.2f %+8.2f%% %9.3f %9.3f %7.2f%% %7d %7d %8d\n",
			r.Rank, r.StrategyID, r.VerdictStatus, parseInt128Float(r.FinalEquity), parseInt128Float(r.NetExcess),
			parseStatFloat(r.CAGR)*100.0, parseStatFloat(r.RawSharpe), parseStatFloat(r.Sharpe),
			parseStatFloat(r.MaxDrawdown)*100.0, r.TradeCount, r.FillCount, r.RejectedCount)
	}
	return sb.String()
}

func buildCompareView(rep CompareReport) compareView {
	cal, err := assetClassCalendar(rep.AssetClass)
	if err != nil {
		cal, _ = spec.CalendarByName("24x7")
	}
	rowViews := make([]compareRowView, len(rep.Rows))
	var firstCloses []curvePoint
	for i, r := range rep.Rows {
		if len(firstCloses) < 2 && len(r.EquityCurve) >= 2 {
			firstCloses = sessionClosePoints(r.EquityCurve, spec.ReturnInterval1D, cal)
		}
		rowViews[i] = compareRowView{
			Rank:          r.Rank,
			StrategyID:    r.StrategyID,
			VerdictStatus: r.VerdictStatus,
			StatusClass:   statusCSSClass(r.VerdictStatus),
			FinalEquity:   parseInt128Float(r.FinalEquity),
			NetExcess:     parseInt128Float(r.NetExcess),
			CAGRPercent:   parseStatFloat(r.CAGR) * 100.0,
			RawSharpe:     parseStatFloat(r.RawSharpe),
			ExcessSharpe:  parseStatFloat(r.Sharpe),
			DSR:           parseStatFloat(r.DSR),
			MaxDDPercent:  parseStatFloat(r.MaxDrawdown) * 100.0,
			TradeCount:    r.TradeCount,
			FillCount:     r.FillCount,
			WinRatePct:    parseStatFloat(r.WinRate) * 100.0,
			RejectedCount: r.RejectedCount,
		}
	}
	return compareView{
		TrackLabel:      trackDisplayLabel(rep.Track),
		DateRange:       formatDateRange(firstCloses),
		BenchmarkSymbol: rep.BenchmarkID.String(),
		Rows:            rowViews,
		EquitySVG:       buildCompareEquitySVG(rep, cal, firstCloses),
	}
}

func buildCompareEquitySVG(rep CompareReport, cal spec.Calendar, baseCloses []curvePoint) template.HTML {
	if len(baseCloses) < 2 {
		return template.HTML(emptyChartSVG(eqHeight, "No comparative equity curve points available"))
	}
	dates := make([]string, len(baseCloses))
	for i, pt := range baseCloses {
		dates[i] = pt.date.ISO()
	}
	series := make([]chartSeries, 0, len(rep.Rows)+2)
	for i, r := range rep.Rows {
		closes := sessionClosePoints(r.EquityCurve, spec.ReturnInterval1D, cal)
		if len(closes) < 2 {
			continue
		}
		vals := make([]float64, len(closes))
		for k, pt := range closes {
			vals[k] = pt.equity
		}
		series = append(series, chartSeries{
			label:  r.StrategyID,
			color:  comparePalette[i%len(comparePalette)],
			values: vals,
		})
	}
	initCash := baseCloses[0].equity
	rf := buildRiskFreeCurve(baseCloses, initCash)
	series = append(series, chartSeries{label: "Risk-Free", color: "#64748b", dashed: true, values: rf})
	bench := alignBenchmarkToStart(baseCloses, rep.BenchmarkCurve, benchAlignSpec{
		initCash: initCash,
		interval: spec.ReturnInterval1D,
		cal:      cal,
	})
	if len(bench) == len(baseCloses) {
		series = append(series, chartSeries{label: "Bench (" + rep.BenchmarkID.String() + ")", color: "#0f172a", dashed: true, values: bench})
	}
	return template.HTML(renderMultiLineSVG(eqHeight, dates, series))
}
