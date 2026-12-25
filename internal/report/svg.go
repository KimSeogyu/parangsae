package report

import (
	"fmt"
	"html/template"
	"math"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/forward"
)

const (
	svgWidth = 880.0
	svgPadL  = 74.0
	svgPadR  = 20.0
	svgPadT  = 22.0
	svgPadB  = 32.0
	eqHeight = 290.0
	ddHeight = 185.0
)

var comparePalette = []string{
	"#2563eb",
	"#dc2626",
	"#059669",
	"#d97706",
	"#7c3aed",
	"#0891b2",
	"#db2777",
	"#4f46e5",
}

type chartSeries struct {
	label  string
	color  string
	dashed bool
	values []float64
}

type yAxisSpec struct {
	h      float64
	yMin   float64
	yMax   float64
	ticks  int
	format string
}

type polyBounds struct {
	yMin  float64
	yMax  float64
	plotW float64
	plotH float64
}

func buildEquityChartSVG(closes []curvePoint, rf, bench []float64, audit *forward.BetaAuditMetrics) template.HTML {
	if len(closes) < 2 {
		return template.HTML(emptyChartSVG(eqHeight, "No equity curve data available"))
	}
	strat := make([]float64, len(closes))
	dates := make([]string, len(closes))
	for i, pt := range closes {
		strat[i] = pt.equity
		dates[i] = pt.date.ISO()
	}
	series := []chartSeries{
		{label: "Strategy", color: "#2563eb", values: strat},
		{label: "Risk-Free Cash", color: "#64748b", dashed: true, values: rf},
	}
	if len(bench) == len(closes) {
		bLabel := "Benchmark"
		if audit != nil && audit.BenchmarkSymbol != "" {
			bLabel = "Benchmark (" + audit.BenchmarkSymbol + ")"
		}
		series = append(series, chartSeries{label: bLabel, color: "#d97706", values: bench})
	}
	return template.HTML(renderMultiLineSVG(eqHeight, dates, series))
}

func buildDrawdownChartSVG(closes []curvePoint, dd []float64) template.HTML {
	if len(closes) < 2 || len(dd) != len(closes) {
		return template.HTML(emptyChartSVG(ddHeight, "No drawdown data available"))
	}
	dates := make([]string, len(closes))
	minDD := 0.0
	for i, pt := range closes {
		dates[i] = pt.date.ISO()
		if dd[i] < minDD {
			minDD = dd[i]
		}
	}
	yMin := math.Min(-1.0, math.Floor(minDD*1.15))
	var sb strings.Builder
	fmt.Fprintf(&sb, `<svg viewBox="0 0 %.0f %.0f" width="100%%" role="img" aria-label="Underwater Drawdown">`, svgWidth, ddHeight)
	sb.WriteString(`<rect width="100%" height="100%" fill="#ffffff" rx="6"/>`)
	writeYGrid(&sb, yAxisSpec{h: ddHeight, yMin: yMin, yMax: 0.0, ticks: 3, format: "%.1f%%"})
	writeXAxisDates(&sb, ddHeight, dates)
	plotW := svgWidth - svgPadL - svgPadR
	plotH := ddHeight - svgPadT - svgPadB
	pts := buildPolylinePoints(dd, polyBounds{yMin: yMin, yMax: 0.0, plotW: plotW, plotH: plotH})
	if len(pts) > 0 {
		baseY := svgPadT
		area := fmt.Sprintf("%.1f,%.1f %s %.1f,%.1f", svgPadL, baseY, pts, svgPadL+plotW, baseY)
		fmt.Fprintf(&sb, `<polygon points="%s" fill="rgba(220,38,38,0.16)"/>`, area)
		fmt.Fprintf(&sb, `<polyline fill="none" stroke="#dc2626" stroke-width="1.8" points="%s"/>`, pts)
	}
	sb.WriteString(`</svg>`)
	return template.HTML(sb.String())
}

func renderMultiLineSVG(h float64, dates []string, series []chartSeries) string {
	yMin, yMax := seriesMinMax(series)
	if yMax <= yMin {
		yMax = yMin + 1
	}
	pad := (yMax - yMin) * 0.06
	yMin -= pad
	yMax += pad

	var sb strings.Builder
	fmt.Fprintf(&sb, `<svg viewBox="0 0 %.0f %.0f" width="100%%" role="img" aria-label="Equity Curve">`, svgWidth, h)
	sb.WriteString(`<rect width="100%" height="100%" fill="#ffffff" rx="6"/>`)
	writeYGrid(&sb, yAxisSpec{h: h, yMin: yMin, yMax: yMax, ticks: 4, format: "%.0f"})
	writeXAxisDates(&sb, h, dates)
	plotW := svgWidth - svgPadL - svgPadR
	plotH := h - svgPadT - svgPadB
	bounds := polyBounds{yMin: yMin, yMax: yMax, plotW: plotW, plotH: plotH}
	for _, s := range series {
		pts := buildPolylinePoints(s.values, bounds)
		if pts == "" {
			continue
		}
		dash := ""
		if s.dashed {
			dash = ` stroke-dasharray="5,4"`
		}
		fmt.Fprintf(&sb, `<polyline fill="none" stroke="%s" stroke-width="2"%s points="%s"/>`, s.color, dash, pts)
	}
	writeLegend(&sb, series)
	sb.WriteString(`</svg>`)
	return sb.String()
}

func seriesMinMax(series []chartSeries) (float64, float64) {
	yMin := math.Inf(1)
	yMax := math.Inf(-1)
	for _, s := range series {
		for _, v := range s.values {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			yMin = min(yMin, v)
			yMax = max(yMax, v)
		}
	}
	if math.IsInf(yMin, 1) {
		return 0, 1
	}
	return yMin, yMax
}

func writeYGrid(sb *strings.Builder, ys yAxisSpec) {
	plotH := ys.h - svgPadT - svgPadB
	for i := 0; i <= ys.ticks; i++ {
		frac := float64(i) / float64(ys.ticks)
		y := svgPadT + plotH*(1.0-frac)
		val := ys.yMin + (ys.yMax-ys.yMin)*frac
		fmt.Fprintf(sb, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="#e2e8f0" stroke-width="1"/>`, svgPadL, y, svgWidth-svgPadR, y)
		label := formatAxisNumber(val, ys.format)
		fmt.Fprintf(sb, `<text x="%.1f" y="%.1f" text-anchor="end" font-size="11" fill="#64748b">%s</text>`, svgPadL-8, y+4, template.HTMLEscapeString(label))
	}
}

func formatAxisNumber(val float64, format string) string {
	if format == "%.0f" && math.Abs(val) >= 1_000_000 {
		return fmt.Sprintf("%.1fM", val/1_000_000)
	}
	if format == "%.0f" && math.Abs(val) >= 10_000 {
		return fmt.Sprintf("%.0fK", val/1_000)
	}
	return fmt.Sprintf(format, val)
}

func writeXAxisDates(sb *strings.Builder, h float64, dates []string) {
	if len(dates) == 0 {
		return
	}
	plotW := svgWidth - svgPadL - svgPadR
	y := h - 10
	indices := []int{0, len(dates) / 2, len(dates) - 1}
	for k, idx := range indices {
		x := svgPadL + plotW*float64(idx)/float64(max(1, len(dates)-1))
		anchor := "middle"
		switch k {
		case 0:
			anchor = "start"
		case 2:
			anchor = "end"
		}
		fmt.Fprintf(sb, `<text x="%.1f" y="%.1f" text-anchor="%s" font-size="11" fill="#64748b">%s</text>`, x, y, anchor, template.HTMLEscapeString(dates[idx]))
	}
}

func buildPolylinePoints(vals []float64, b polyBounds) string {
	n := len(vals)
	if n < 2 || b.yMax <= b.yMin {
		return ""
	}
	var pts []string
	for i, v := range vals {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		x := svgPadL + b.plotW*float64(i)/float64(n-1)
		norm := (v - b.yMin) / (b.yMax - b.yMin)
		y := svgPadT + b.plotH*(1.0-norm)
		pts = append(pts, fmt.Sprintf("%.1f,%.1f", x, y))
	}
	return strings.Join(pts, " ")
}

func writeLegend(sb *strings.Builder, series []chartSeries) {
	x := svgPadL + 8
	for _, s := range series {
		dash := ""
		if s.dashed {
			dash = ` stroke-dasharray="4,3"`
		}
		fmt.Fprintf(sb, `<line x1="%.1f" y1="12" x2="%.1f" y2="12" stroke="%s" stroke-width="2.5"%s/>`, x, x+16, s.color, dash)
		fmt.Fprintf(sb, `<text x="%.1f" y="16" font-size="11" fill="#334155">%s</text>`, x+20, template.HTMLEscapeString(s.label))
		x += 28 + float64(len(s.label))*6.8
		if x > svgWidth-120 {
			break
		}
	}
}

func emptyChartSVG(h float64, msg string) string {
	return fmt.Sprintf(`<svg viewBox="0 0 %.0f %.0f" width="100%%"><rect width="100%%" height="100%%" fill="#f8fafc" rx="6"/><text x="%.0f" y="%.0f" text-anchor="middle" font-size="13" fill="#64748b">%s</text></svg>`,
		svgWidth, h, svgWidth/2, h/2, template.HTMLEscapeString(msg))
}

func buildRiskFreeCurve(closes []curvePoint, initCash float64) []float64 {
	if len(closes) == 0 {
		return nil
	}
	hasRF := false
	for _, pt := range closes {
		if pt.rf > 0 {
			hasRF = true
			break
		}
	}
	fallback := initCash
	if fallback <= 0 {
		fallback = closes[0].equity
	}
	out := make([]float64, len(closes))
	for i, pt := range closes {
		if hasRF {
			out[i] = pt.rf
		} else {
			out[i] = fallback
		}
	}
	return out
}

func computeDrawdownPctSeries(closes []curvePoint) []float64 {
	if len(closes) == 0 {
		return nil
	}
	out := make([]float64, len(closes))
	peak := 0.0
	for i, pt := range closes {
		if pt.equity > peak {
			peak = pt.equity
		}
		if peak > 0 {
			out[i] = max(-100.0, ((pt.equity-peak)/peak)*100.0)
		}
	}
	return out
}
