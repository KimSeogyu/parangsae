package report

import (
	"bytes"
	"fmt"
	"html/template"
	"strings"

	"github.com/KimSeogyu/parangsae/engine"
	intforward "github.com/KimSeogyu/parangsae/internal/forward"
)

type compareRowView struct {
	Rank          int
	Name          string
	Status        string
	StatusClass   string
	FinalEquity   float64
	NetReturnPct  float64
	CAGRPercent   float64
	RawSharpe     float64
	ExcessSharpe  float64
	DSR           float64
	MaxDDPercent  float64
	TotalTrades   int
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

// RenderCompareHTML renders a standalone offline multi-strategy comparison HTML report.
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

// WriteCompareHTMLFile atomically writes RenderCompareHTML(rep) to path.
func WriteCompareHTMLFile(path string, rep CompareReport) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("%w: empty output path", ErrInvalidReportInput)
	}
	b, err := RenderCompareHTML(rep)
	if err != nil {
		return err
	}
	return intforward.WriteFileAtomic(path, b, 0o600)
}

// FormatCompareTable formats rep as a human-readable ranked comparison table.
func FormatCompareTable(rep CompareReport) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%-4s %-24s %-15s %14s %9s %9s %9s %9s %8s %7s %8s\n",
		"RANK", "STRATEGY", "STATUS", "FINAL_EQ", "RETURN", "CAGR", "RAW_SR", "EX_SR", "MAX_DD", "TRADES", "REJECTED")
	for _, r := range rep.Rows {
		fmt.Fprintf(&sb, "%-4d %-24s %-15s %14.2f %+8.2f%% %+8.2f%% %9.3f %9.3f %7.2f%% %7d %8d\n",
			r.Rank, r.Name, r.Status, r.FinalEquity, r.NetReturnPct, r.CAGR*100.0,
			r.RawSharpe, r.ExcessSharpe, r.MaxDrawdown*100.0, r.TotalTrades, r.RejectedCount)
	}
	return sb.String()
}

func buildCompareView(rep CompareReport) compareView {
	rowViews := make([]compareRowView, len(rep.Rows))
	for i, r := range rep.Rows {
		rowViews[i] = compareRowView{
			Rank:          r.Rank,
			Name:          r.Name,
			Status:        string(r.Status),
			StatusClass:   statusCSSClass(r.Status),
			FinalEquity:   r.FinalEquity,
			NetReturnPct:  r.NetReturnPct,
			CAGRPercent:   r.CAGR * 100.0,
			RawSharpe:     r.RawSharpe,
			ExcessSharpe:  r.ExcessSharpe,
			DSR:           r.DSR,
			MaxDDPercent:  r.MaxDrawdown * 100.0,
			TotalTrades:   r.TotalTrades,
			WinRatePct:    r.WinRate * 100.0,
			RejectedCount: r.RejectedCount,
		}
	}
	return compareView{
		TrackLabel:      trackDisplayLabel(rep.Track),
		DateRange:       formatDateRange(rep.Rows[0].Closes),
		BenchmarkSymbol: rep.BenchmarkSymbol,
		Rows:            rowViews,
		EquitySVG:       buildCompareEquitySVG(rep),
	}
}

func buildCompareEquitySVG(rep CompareReport) template.HTML {
	var baseCloses []engine.EquityPoint
	for _, r := range rep.Rows {
		if len(r.Closes) >= 2 {
			baseCloses = r.Closes
			break
		}
	}
	if len(baseCloses) < 2 {
		return template.HTML(emptyChartSVG(eqHeight, "No comparative equity curve points available"))
	}
	dates := make([]string, len(baseCloses))
	for i, pt := range baseCloses {
		dates[i] = pt.Date.ISO()
	}
	series := make([]chartSeries, 0, len(rep.Rows)+2)
	for i, r := range rep.Rows {
		if len(r.Closes) < 2 {
			continue
		}
		vals := make([]float64, len(r.Closes))
		for k, pt := range r.Closes {
			vals[k] = ticksToFloat(pt.Equity.Ticks())
		}
		series = append(series, chartSeries{
			label:  r.Name,
			color:  comparePalette[i%len(comparePalette)],
			values: vals,
		})
	}
	rf := buildRiskFreeCurve(rep.InitialCashTicks, rep.IdleCashRateBps, baseCloses)
	series = append(series, chartSeries{label: "Risk-Free", color: "#64748b", dashed: true, values: rf})
	if bench := alignBenchmarkToStart(baseCloses, rep.Benchmark, rep.InitialCashTicks); len(bench) == len(baseCloses) {
		series = append(series, chartSeries{label: "Bench (" + rep.BenchmarkSymbol + ")", color: "#0f172a", dashed: true, values: bench})
	}
	return template.HTML(renderMultiLineSVG(eqHeight, dates, series))
}
