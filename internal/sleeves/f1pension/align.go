package f1pension

import (
	"fmt"
	"math"
	"sort"
)

func AlignMarketSeries(rawBars map[string][]Bar, irxBars []Bar) (*MarketSeries, error) {
	syms := append([]string(nil), TradeSymbols...)
	sort.Strings(syms)
	symIndex := make(map[string]int, len(syms))
	for i, s := range syms {
		symIndex[s] = i
		if len(rawBars[s]) == 0 {
			return nil, fmt.Errorf("missing bars for required symbol %s", s)
		}
	}
	barMaps := buildBarMaps(rawBars, syms)
	commonDates, err := intersectCommonDates(barMaps, symIndex["SPY"])
	if err != nil {
		return nil, err
	}
	adjOpen, adjClose, err := buildAdjustedMatrices(barMaps, syms, commonDates)
	if err != nil {
		return nil, err
	}
	irxOut, rfOut := alignIRXSeries(irxBars, commonDates)
	return &MarketSeries{
		Dates:    commonDates,
		Symbols:  syms,
		SymIndex: symIndex,
		AdjOpen:  adjOpen,
		AdjClose: adjClose,
		IRXPct:   irxOut,
		RfDaily:  rfOut,
	}, nil
}

func buildBarMaps(rawBars map[string][]Bar, syms []string) []map[string]Bar {
	barMaps := make([]map[string]Bar, len(syms))
	for i, s := range syms {
		sorted := dedupSortBars(rawBars[s])
		m := make(map[string]Bar, len(sorted))
		for _, b := range sorted {
			m[b.Date] = b
		}
		barMaps[i] = m
	}
	return barMaps
}

func intersectCommonDates(barMaps []map[string]Bar, anchorIdx int) ([]string, error) {
	commonDates := make([]string, 0, len(barMaps[anchorIdx]))
	for d := range barMaps[anchorIdx] {
		if allMapsHaveDate(barMaps, d) {
			commonDates = append(commonDates, d)
		}
	}
	sort.Strings(commonDates)
	if len(commonDates) < 25 {
		return nil, fmt.Errorf("insufficient common trading dates: %d < 25", len(commonDates))
	}
	return commonDates, nil
}

func allMapsHaveDate(barMaps []map[string]Bar, d string) bool {
	for i := range barMaps {
		if _, ok := barMaps[i][d]; !ok {
			return false
		}
	}
	return true
}

func buildAdjustedMatrices(barMaps []map[string]Bar, syms, dates []string) ([][]float64, [][]float64, error) {
	n := len(dates)
	adjOpen := make([][]float64, len(syms))
	adjClose := make([][]float64, len(syms))
	for i := range syms {
		adjOpen[i] = make([]float64, n)
		adjClose[i] = make([]float64, n)
		for t, d := range dates {
			b := barMaps[i][d]
			if !isFinitePos(b.AdjOpen) || !isFinitePos(b.AdjClose) {
				return nil, nil, fmt.Errorf("non-positive adjusted price for %s on %s", syms[i], d)
			}
			adjOpen[i][t] = b.AdjOpen
			adjClose[i][t] = b.AdjClose
		}
	}
	return adjOpen, adjClose, nil
}

func alignIRXSeries(irxBars []Bar, dates []string) ([]float64, []float64) {
	irxSorted := dedupSortBars(irxBars)
	n := len(dates)
	irxOut := make([]float64, n)
	rfOut := make([]float64, n)
	j := 0
	lastIRX := 0.0
	hasIRX := false
	for t, d := range dates {
		for j < len(irxSorted) && irxSorted[j].Date <= d {
			c := irxSorted[j].Close
			if !math.IsNaN(c) && !math.IsInf(c, 0) && c >= 0.0 {
				lastIRX = c
				hasIRX = true
			}
			j++
		}
		if hasIRX {
			irxOut[t] = lastIRX
			rfOut[t] = IRXPctToDailyRf(lastIRX)
		}
	}
	return irxOut, rfOut
}
