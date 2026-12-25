package main

import (
	"maps"
	"math"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const w2etfSignalMonth = 2023*12 + 11

func w2etfMonthEnds(n int) []timeline.Date {
	out := make([]timeline.Date, n)
	for i := range n {
		out[i] = timeline.MakeDate(2023, time.December-time.Month(n-1-i), 28)
	}
	return out
}

func w2etfHistory() totalReturnHistory {
	return totalReturnHistory{Series: make(map[string][]datedClose)}
}

func w2etfAddMonthEnds(h totalReturnHistory, sym string, closes ...int64) {
	for i, d := range w2etfMonthEnds(len(closes)) {
		h.add(sym, d, wp9Px(closes[i]))
	}
}

func w2etfRamp(first, beforeSkip, last int64) []int64 {
	out := make([]int64, 13)
	for i := range out {
		out[i] = first
	}
	out[11], out[12] = beforeSkip, last
	return out
}

func w2etfAssertWeights(t *testing.T, key string, h totalReturnHistory, want map[string]int64) {
	t.Helper()
	strat, ok := w2etfStrategy(t, key).(*monthlyETFStrat)
	if !ok {
		t.Fatalf("%s is not a monthly ETF strategy", key)
	}
	got, err := strat.rule.weightsBps(h, strat.universe, w2etfSignalMonth)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, want) {
		t.Fatalf("%s weights = %v, want %v", key, got, want)
	}
}

func TestW2ETFTimeSeriesMomentumHoldsAssetsAheadOfCashAndSkipsTheLatestMonth(t *testing.T) {
	t.Parallel()
	h := w2etfHistory()
	w2etfAddMonthEnds(h, w2etfCash, w2etfRamp(100_000, 103_000, 103_000)...)
	for _, sym := range w2etfMultiAsset {
		w2etfAddMonthEnds(h, sym, w2etfRamp(10_000, 9_000, 20_000)...)
	}
	h.Series["069500"], h.Series["133690"] = nil, nil
	w2etfAddMonthEnds(h, "069500", w2etfRamp(10_000, 11_000, 5_000)...)
	w2etfAddMonthEnds(h, "133690", w2etfRamp(10_000, 10_300, 20_000)...)
	w2etfAssertWeights(t, "etf_tsmom_12_1", h, map[string]int64{"069500": 833, w2etfCash: 833 * 11})
}

func TestW2ETFTrendHoldsOnlyClosesStrictlyAboveTheTenMonthAverage(t *testing.T) {
	t.Parallel()
	h := w2etfHistory()
	w2etfAddMonthEnds(h, w2etfCash, 100_000)
	w2etfAddMonthEnds(h, "069500", 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_010)
	w2etfAddMonthEnds(h, "133690", 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000)
	w2etfAddMonthEnds(h, "132030", 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 9_990)
	w2etfAddMonthEnds(h, "148070", 1_000, 1_000, 1_000, 1_000, 1_000, 1_000, 1_000, 1_000, 9_000)
	w2etfAddMonthEnds(h, "114260", 90_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_010)
	w2etfAssertWeights(t, "etf_trend_10m", h, map[string]int64{"069500": 833, "114260": 833, w2etfCash: 833 * 10})
}

func TestW2ETFRelativeStrengthFillsLosingSlotsWithCash(t *testing.T) {
	t.Parallel()
	h := w2etfHistory()
	w2etfAddMonthEnds(h, w2etfCash, w2etfRamp(100_000, 110_000, 110_000)...)
	for i, sym := range w2etfMultiAsset {
		w2etfAddMonthEnds(h, sym, w2etfRamp(10_000, 10_000-int64(i)*10, 90_000)...)
	}
	for sym, end := range map[string]int64{"130680": 13_000, "143850": 12_000, "195930": 10_500} {
		h.Series[sym] = nil
		w2etfAddMonthEnds(h, sym, w2etfRamp(10_000, end, 1_000)...)
	}
	w2etfAssertWeights(t, "etf_relative_strength", h, map[string]int64{"130680": 3333, "143850": 3333, w2etfCash: 3333})
}

func TestW2ETFSectorMomentumBreaksTiesBySymbol(t *testing.T) {
	t.Parallel()
	h := w2etfHistory()
	w2etfAddMonthEnds(h, w2etfCash, w2etfRamp(100_000, 101_000, 101_000)...)
	for _, sym := range w2etfSectors {
		w2etfAddMonthEnds(h, sym, w2etfRamp(10_000, 12_000, 12_000)...)
	}
	w2etfAssertWeights(t, "etf_sector_mom_12_1", h, map[string]int64{"091160": 3333, "091170": 3333, "091180": 3333})
}

func TestW2ETFMomentumWithoutACashBenchmarkMakesNoPlan(t *testing.T) {
	t.Parallel()
	h := w2etfHistory()
	w2etfAddMonthEnds(h, w2etfCash, 100_000, 100_100)
	for _, sym := range w2etfSectors {
		w2etfAddMonthEnds(h, sym, w2etfRamp(10_000, 12_000, 12_000)...)
	}
	w2etfAssertWeights(t, "etf_sector_mom_12_1", h, nil)
}

func TestW2ETFSectorReversalBuysTheThreeWorstMonths(t *testing.T) {
	t.Parallel()
	h := w2etfHistory()
	w2etfAddMonthEnds(h, w2etfCash, 100_000, 100_000)
	for i, sym := range w2etfSectors {
		w2etfAddMonthEnds(h, sym, 10_000, 10_000+int64(i-6)*100)
	}
	w2etfAssertWeights(t, "etf_sector_reversal_1m", h, map[string]int64{"091160": 3333, "091170": 3333, "091180": 3333})
	h.Series["091160"] = h.Series["091160"][1:]
	w2etfAssertWeights(t, "etf_sector_reversal_1m", h, map[string]int64{"091170": 3333, "091180": 3333, "102960": 3333})
}

func TestW2ETFEqualWeightDividesByListedAssets(t *testing.T) {
	t.Parallel()
	h := w2etfHistory()
	want := make(map[string]int64)
	for _, sym := range w2etfMultiAsset[:10] {
		w2etfAddMonthEnds(h, sym, 10_000)
		want[sym] = 1000
	}
	w2etfAssertWeights(t, "etf_equal_weight", h, want)
	h.add("192090", timeline.MakeDate(2023, time.November, 30), wp9Px(10_000))
	w2etfAssertWeights(t, "etf_equal_weight", h, want)
}

func w2etfAddDailyWave(h totalReturnHistory, sym string, sessions int, amplitudeWon int64) []float64 {
	days := w2etfSessionsEndingAt(timeline.MakeDate(2023, time.December, 28), sessions+1)
	rets := make([]float64, 0, sessions)
	prev := int64(0)
	for i, d := range days {
		cur := int64(1_000_000) + amplitudeWon*int64(i%4)
		h.add(sym, d, wp9Px(cur))
		if i > 0 {
			rets = append(rets, float64(cur)/float64(prev)-1)
		}
		prev = cur
	}
	return rets
}

func w2etfSampleStd(rets []float64) float64 {
	var mean, ss float64
	for _, r := range rets {
		mean += r / float64(len(rets))
	}
	for _, r := range rets {
		ss += (r - mean) * (r - mean)
	}
	return math.Sqrt(ss / float64(len(rets)-1))
}

func TestW2ETFDailyVolMatchesTheSampleStandardDeviationAtSubBasisPointScale(t *testing.T) {
	t.Parallel()
	h := w2etfHistory()
	for _, amplitude := range []int64{20, 300, 25_000} {
		sym := w2etfSectors[0]
		h.Series[sym] = nil
		want := w2etfSampleStd(w2etfAddDailyWave(h, sym, 252, amplitude))
		got, ok, err := h.dailyVol(sym, w2etfSignalMonth, 252)
		if err != nil || !ok {
			t.Fatalf("amplitude %d: vol unavailable ok=%v err=%v", amplitude, ok, err)
		}
		if diff := math.Abs(float64(got)/float64(fixed.Scale) - want); diff > 2e-8 {
			t.Fatalf("amplitude %d: vol %d ticks, want %.10f (diff %.2e)", amplitude, got, want, diff)
		}
	}
	if _, ok, err := h.dailyVol(w2etfSectors[0], w2etfSignalMonth, 253); ok || err != nil {
		t.Fatalf("a 253-session window must be unavailable on 252 returns, ok=%v err=%v", ok, err)
	}
	if _, ok, err := h.dailyVol(w2etfSectors[0], w2etfSignalMonth+1, 252); ok || err != nil {
		t.Fatalf("a month without a close must have no volatility, ok=%v err=%v", ok, err)
	}
}

func TestW2ETFRiskParityWeightsAreInverseToVolatility(t *testing.T) {
	t.Parallel()
	h := w2etfHistory()
	invSum := 0.0
	inv := make(map[string]float64)
	for i, sym := range w2etfMultiAsset {
		if sym == "138230" {
			w2etfAddDailyWave(h, sym, 60, 0)
			continue
		}
		inv[sym] = 1 / w2etfSampleStd(w2etfAddDailyWave(h, sym, 60, 100*int64(i+1)))
		invSum += inv[sym]
	}
	strat := w2etfStrategy(t, "etf_risk_parity_v2").(*monthlyETFStrat)
	got, err := strat.rule.weightsBps(h, strat.universe, w2etfSignalMonth)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(inv) {
		t.Fatalf("weights cover %d assets, want %d without the zero-volatility 138230: %v", len(got), len(inv), got)
	}
	for sym, v := range inv {
		if want := v / invSum * 10_000; math.Abs(float64(got[sym])-want) > 2 {
			t.Fatalf("%s weight %d bps, want %.2f", sym, got[sym], want)
		}
	}
}

func TestW2ETFLowVolPicksTheThreeQuietestSectors(t *testing.T) {
	t.Parallel()
	h := w2etfHistory()
	for i, sym := range w2etfSectors {
		w2etfAddDailyWave(h, sym, 252, 5_000-int64(i)*100)
	}
	w2etfAssertWeights(t, "etf_sector_lowvol", h, map[string]int64{"117700": 3333, "140700": 3333, "140710": 3333})
	h.Series["140710"] = h.Series["140710"][1:]
	w2etfAssertWeights(t, "etf_sector_lowvol", h, map[string]int64{"117680": 3333, "117700": 3333, "140700": 3333})
	for _, sym := range w2etfSectors[1:] {
		h.Series[sym] = nil
	}
	w2etfAssertWeights(t, "etf_sector_lowvol", h, map[string]int64{"091160": 3333, w2etfCash: 6666})
	h.Series["091160"] = nil
	w2etfAssertWeights(t, "etf_sector_lowvol", h, nil)
}

func TestW2ETFHistoryTurnsDistributionsAndSplitsIntoTotalReturn(t *testing.T) {
	t.Parallel()
	h := w2etfHistory()
	sym := "069500"
	w2etfAddMonthEnds(h, sym, 10_000, 10_000)
	if err := h.applyDistribution(sym, wp9Px(500)); err != nil {
		t.Fatal(err)
	}
	h.Series[sym] = h.Series[sym][:1]
	h.add(sym, timeline.MakeDate(2023, time.December, 28), wp9Px(9_500))
	if ret, ok, err := h.windowReturn(sym, w2etfSignalMonth, returnWindow{months: 1}); err != nil || !ok || ret != 0 {
		t.Fatalf("an ex-distribution drop equal to the payout must be a zero return, got %d ok=%v err=%v", ret, ok, err)
	}
	if err := h.rescale(sym, 1, 5); err != nil {
		t.Fatal(err)
	}
	h.add(sym, timeline.MakeDate(2023, time.December, 29), wp9Px(2_090))
	if ret, ok, err := h.windowReturn(sym, w2etfSignalMonth, returnWindow{months: 1}); err != nil || !ok || ret != fixed.Scale/10 {
		t.Fatalf("a 5:1 split must not appear in the return, got %d ok=%v err=%v", ret, ok, err)
	}
	if err := h.applyDistribution(sym, wp9Px(2_090)); err == nil {
		t.Fatal("a distribution as large as the prior close must be refused")
	}
}
