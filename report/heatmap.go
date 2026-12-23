package report

import (
	"fmt"
	"html/template"
	"sort"

	"github.com/KimSeogyu/parangsae/engine"
)

type monthlyCell struct {
	Label string
	Style template.CSS
}

type monthlyReturnRow struct {
	Year   int
	Months [12]monthlyCell
	YTD    monthlyCell
}

type yearMonth struct {
	year  int
	month int
}

type monthlyGrid struct {
	start map[yearMonth]float64
	end   map[yearMonth]float64
}

func computeMonthlyHeatmap(closes []engine.EquityPoint) []monthlyReturnRow {
	if len(closes) < 2 {
		return nil
	}
	grid := monthlyGrid{
		start: make(map[yearMonth]float64),
		end:   make(map[yearMonth]float64),
	}
	yearStart := make(map[int]float64)
	yearEnd := make(map[int]float64)
	yearsSet := make(map[int]bool)

	prevEq := ticksToFloat(closes[0].Equity.Ticks())
	for _, pt := range closes {
		eq := ticksToFloat(pt.Equity.Ticks())
		y, m := pt.Date.Year(), int(pt.Date.Month())
		yearsSet[y] = true
		k := yearMonth{year: y, month: m}
		if _, ok := grid.start[k]; !ok {
			grid.start[k] = prevEq
		}
		grid.end[k] = eq
		if _, ok := yearStart[y]; !ok {
			yearStart[y] = prevEq
		}
		yearEnd[y] = eq
		prevEq = eq
	}
	years := sortedYears(yearsSet)
	rows := make([]monthlyReturnRow, len(years))
	for i, y := range years {
		rows[i] = buildMonthlyRow(y, grid, yearStart[y], yearEnd[y])
	}
	return rows
}

func sortedYears(yearsSet map[int]bool) []int {
	years := make([]int, 0, len(yearsSet))
	for y := range yearsSet {
		years = append(years, y)
	}
	sort.Ints(years)
	return years
}

func buildMonthlyRow(year int, grid monthlyGrid, yStart, yEnd float64) monthlyReturnRow {
	row := monthlyReturnRow{Year: year}
	for m := 1; m <= 12; m++ {
		k := yearMonth{year: year, month: m}
		s, okS := grid.start[k]
		e, okE := grid.end[k]
		if !okS || !okE || s <= 0 {
			row.Months[m-1] = monthlyCell{Label: "-", Style: "background:#f8fafc;color:#94a3b8"}
			continue
		}
		row.Months[m-1] = makeMonthlyCell(((e - s) / s) * 100.0)
	}
	if yStart > 0 {
		row.YTD = makeMonthlyCell(((yEnd - yStart) / yStart) * 100.0)
	} else {
		row.YTD = monthlyCell{Label: "-", Style: "background:#f8fafc;color:#94a3b8"}
	}
	return row
}

func makeMonthlyCell(pct float64) monthlyCell {
	label := fmt.Sprintf("%+.1f%%", pct)
	switch {
	case pct >= 5.0:
		return monthlyCell{Label: label, Style: "background:#065f46;color:#ffffff;font-weight:600"}
	case pct >= 1.5:
		return monthlyCell{Label: label, Style: "background:#a7f3d0;color:#064e3b"}
	case pct > 0:
		return monthlyCell{Label: label, Style: "background:#ecfdf5;color:#065f46"}
	case pct <= -5.0:
		return monthlyCell{Label: label, Style: "background:#991b1b;color:#ffffff;font-weight:600"}
	case pct <= -1.5:
		return monthlyCell{Label: label, Style: "background:#fecaca;color:#7f1d1d"}
	case pct < 0:
		return monthlyCell{Label: label, Style: "background:#fef2f2;color:#991b1b"}
	default:
		return monthlyCell{Label: "0.0%", Style: "background:#f1f5f9;color:#334155"}
	}
}
