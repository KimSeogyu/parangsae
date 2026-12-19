package mft_mech_flow

import (
	"go/parser"
	"go/token"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const defaultDevCacheDir = "/home/agent/.gemini/antigravity/scratch/parangsae/data/mft_etf_qp/dev_cache"

func TestZeroComments(t *testing.T) {
	fset := token.NewFileSet()
	checked := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		parsed, pErr := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if pErr != nil {
			return pErr
		}
		checked++
		if len(parsed.Comments) > 0 {
			t.Errorf("%s contains %d comment groups (zero comments required)", path, len(parsed.Comments))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk module: %v", err)
	}
	if checked != 10 {
		t.Fatalf("expected 10 go files checked, got %d", checked)
	}
}

func TestFOMCScheduledDatesCount(t *testing.T) {
	md, err := LoadMarketData(defaultDevCacheDir)
	if err != nil {
		t.Fatalf("LoadMarketData: %v", err)
	}
	if len(ScheduledFOMCDates) != 88 {
		t.Fatalf("expected 88 scheduled FOMC dates (2014..2024), got %d", len(ScheduledFOMCDates))
	}

	perYear := make(map[string]int)
	seen := make(map[string]bool)
	forbidden := map[string]bool{
		"2020-03-03": true,
		"2020-03-15": true,
	}
	dateSet := make(map[string]bool, len(md.Dates))
	for _, d := range md.Dates {
		dateSet[d] = true
	}

	for i, d := range ScheduledFOMCDates {
		if seen[d] {
			t.Fatalf("duplicate FOMC date %s", d)
		}
		seen[d] = true
		if i > 0 && d <= ScheduledFOMCDates[i-1] {
			t.Fatalf("FOMC dates not strictly sorted at %d: %s <= %s", i, d, ScheduledFOMCDates[i-1])
		}
		if forbidden[d] {
			t.Fatalf("unscheduled emergency FOMC date found: %s", d)
		}
		if !dateSet[d] {
			t.Fatalf("FOMC date %s is not a valid NYSE trading day", d)
		}
		perYear[d[:4]]++
	}

	for yr := 2014; yr <= 2024; yr++ {
		key := strconv.Itoa(yr)
		if perYear[key] != 8 {
			t.Errorf("year %s: expected 8 scheduled FOMC dates, got %d", key, perYear[key])
		}
	}
	fomcCount := 0
	for _, flag := range md.Calendar.IsFOMC {
		if flag {
			fomcCount++
		}
	}
	if fomcCount != 88 {
		t.Fatalf("calendar IsFOMC count expected 88, got %d", fomcCount)
	}
}

func TestNoLookahead_FutureMutation(t *testing.T) {
	md, err := LoadMarketData(defaultDevCacheDir)
	if err != nil {
		t.Fatalf("LoadMarketData: %v", err)
	}
	mdMut := CloneMarketData(md)

	cutoff := "2021-12-31"
	cutoffIdx := -1
	for i, d := range mdMut.Dates {
		if d <= cutoff {
			cutoffIdx = i
			continue
		}
		mult := 1.0 + 0.45*math.Sin(float64(i)*0.17)
		for s := range mdMut.Symbols {
			mdMut.AdjOpen[s][i] *= mult
			mdMut.AdjClose[s][i] *= mult * (1.0 + 0.08*math.Cos(float64(i+s)))
		}
		mdMut.VIXClose[i] *= 1.65
		mdMut.VIX3MClose[i] *= 0.72
	}
	if cutoffIdx < 0 {
		t.Fatalf("cutoff %s not found", cutoff)
	}

	planBase := BuildCombinerPlans(md)
	planMut := BuildCombinerPlans(mdMut)

	for k, name := range SleeveNames {
		simBase := SimulateWeights(md, name, 20.0, func(i int) []float64 { return planBase.SleeveSignals[k][i] })
		simMut := SimulateWeights(mdMut, name, 20.0, func(i int) []float64 { return planMut.SleeveSignals[k][i] })
		for i := 0; i <= cutoffIdx; i++ {
			if simBase.DailyRet[i] != simMut.DailyRet[i] {
				t.Fatalf("%s lookahead detected at %s: base=%.16f mut=%.16f", name, md.Dates[i], simBase.DailyRet[i], simMut.DailyRet[i])
			}
			if simBase.DailyTurnover[i] != simMut.DailyTurnover[i] {
				t.Fatalf("%s turnover lookahead at %s: base=%.16f mut=%.16f", name, md.Dates[i], simBase.DailyTurnover[i], simMut.DailyTurnover[i])
			}
		}
	}

	kCount := len(SleeveNames)
	checkSim := func(label string, a SimResult, b SimResult) {
		for i := 0; i <= cutoffIdx; i++ {
			if a.DailyRet[i] != b.DailyRet[i] {
				t.Fatalf("%s lookahead detected at %s: base=%.16f mut=%.16f", label, md.Dates[i], a.DailyRet[i], b.DailyRet[i])
			}
			if a.DailyTurnover[i] != b.DailyTurnover[i] {
				t.Fatalf("%s turnover lookahead at %s: base=%.16f mut=%.16f", label, md.Dates[i], a.DailyTurnover[i], b.DailyTurnover[i])
			}
		}
	}

	checkSim("FLOW_EQ_CROSS",
		SimulateWeights(md, "FLOW_EQ_CROSS", 20.0, func(i int) []float64 { return planBase.EqCrossWeights[i] }),
		SimulateWeights(mdMut, "FLOW_EQ_CROSS", 20.0, func(i int) []float64 { return planMut.EqCrossWeights[i] }),
	)
	checkSim("FLOW_IVP_VOLTARGET_CROSS",
		SimulateWeights(md, "FLOW_IVP_VOLTARGET_CROSS", 20.0, func(i int) []float64 { return planBase.IVPCrossWeights[i] }),
		SimulateWeights(mdMut, "FLOW_IVP_VOLTARGET_CROSS", 20.0, func(i int) []float64 { return planMut.IVPCrossWeights[i] }),
	)
	checkSim("FLOW_NONNEG_QP_CROSS",
		SimulateWeights(md, "FLOW_NONNEG_QP_CROSS", 20.0, func(i int) []float64 { return planBase.QPCrossWeights[i] }),
		SimulateWeights(mdMut, "FLOW_NONNEG_QP_CROSS", 20.0, func(i int) []float64 { return planMut.QPCrossWeights[i] }),
	)
	checkSim("FLOW_SEPARATE_NO_CROSS",
		SimulateSeparateNoCross(md, "FLOW_SEPARATE_NO_CROSS", 20.0, kCount, func(i int) [][]float64 { return planBase.QPSubWeights[i] }),
		SimulateSeparateNoCross(mdMut, "FLOW_SEPARATE_NO_CROSS", 20.0, kCount, func(i int) [][]float64 { return planMut.QPSubWeights[i] }),
	)
}

func TestNoSameDayIntradayLeak(t *testing.T) {
	md, err := LoadMarketData(defaultDevCacheDir)
	if err != nil {
		t.Fatalf("LoadMarketData: %v", err)
	}
	nSym := len(md.Symbols)
	spyIdx := md.SymIndex["SPY"]
	triggerIdx := md.DevStartIdx + 50

	sig := func(i int) []float64 {
		w := make([]float64, nSym)
		if i == triggerIdx {
			w[spyIdx] = 1.0
		}
		return w
	}

	simBase := SimulateWeights(md, "PROBE", 20.0, sig)
	if math.Abs(simBase.DailyRet[triggerIdx]-md.RfDaily[triggerIdx]) > 1e-15 {
		t.Fatalf("same-day leak on trigger day: ret=%.16f expected_rf=%.16f", simBase.DailyRet[triggerIdx], md.RfDaily[triggerIdx])
	}
	if simBase.DailyGross[triggerIdx] != 0.0 {
		t.Fatalf("expected zero gross on trigger day, got %.16f", simBase.DailyGross[triggerIdx])
	}
	expectedPostOpenGross := 1.0 / (1.0 - 0.001)
	if math.Abs(simBase.DailyGross[triggerIdx+1]-expectedPostOpenGross) > 1e-12 {
		t.Fatalf("expected %.12f gross at t+1 open fill, got %.12f", expectedPostOpenGross, simBase.DailyGross[triggerIdx+1])
	}

	mdShock := CloneMarketData(md)
	mdShock.AdjClose[spyIdx][triggerIdx] *= 1.50
	simShock := SimulateWeights(mdShock, "PROBE", 20.0, sig)
	if simShock.DailyRet[triggerIdx] != simBase.DailyRet[triggerIdx] {
		t.Fatalf("trigger day return depended on same-day close shock: base=%.16f shock=%.16f", simBase.DailyRet[triggerIdx], simShock.DailyRet[triggerIdx])
	}
	for s := 0; s < nSym; s++ {
		if simShock.HeldWeights[triggerIdx][s] != simBase.HeldWeights[triggerIdx][s] {
			t.Fatalf("trigger day held weight depended on same-day close")
		}
	}
}

func TestNonNegQPConvergence(t *testing.T) {
	sigma := [][]float64{
		{0.04, 0.01, -0.005, 0.002},
		{0.01, 0.09, 0.015, 0.003},
		{-0.005, 0.015, 0.06, -0.004},
		{0.002, 0.003, -0.004, 0.05},
	}

	cases := [][]float64{
		{0.08, -0.02, 0.05, 0.01},
		{-0.05, -0.01, -0.03, -0.02},
		{0.10, 0.12, 0.04, 0.09},
	}
	for ci, mu := range cases {
		w, kkt := SolveNonNegQP(mu, sigma)
		if kkt > 1e-10 {
			t.Fatalf("case %d KKT residual too large: %.3e", ci, kkt)
		}
		for j, wj := range w {
			if wj < 0.0 {
				t.Fatalf("case %d negative weight w[%d]=%.6f", ci, j, wj)
			}
		}
		if ci == 1 {
			for j, wj := range w {
				if wj != 0.0 {
					t.Fatalf("all-negative mu must yield zero weight, got w[%d]=%.6f", j, wj)
				}
			}
		}
	}

	md, err := LoadMarketData(defaultDevCacheDir)
	if err != nil {
		t.Fatalf("LoadMarketData: %v", err)
	}
	plan := BuildCombinerPlans(md)
	if plan.QPMaxKKTResidual > 1e-8 {
		t.Fatalf("Dev rolling QP max KKT residual %.3e > 1e-8", plan.QPMaxKKTResidual)
	}
}

func TestInternalCrossingReducesTurnover(t *testing.T) {
	md, err := LoadMarketData(defaultDevCacheDir)
	if err != nil {
		t.Fatalf("LoadMarketData: %v", err)
	}
	plan := BuildCombinerPlans(md)
	kCount := len(SleeveNames)

	eqCross := SimulateWeights(md, "FLOW_EQ_CROSS", 20.0, func(i int) []float64 { return plan.EqCrossWeights[i] })
	eqSep := SimulateSeparateNoCross(md, "FLOW_EQ_SEP", 20.0, kCount, func(i int) [][]float64 { return plan.EqSubWeights[i] })
	toEqCross := ComputeTurnoverPerYr(md, eqCross)
	toEqSep := ComputeTurnoverPerYr(md, eqSep)
	if !(toEqCross < toEqSep) {
		t.Fatalf("expected EQ crossing turnover %.4f < separate %.4f", toEqCross, toEqSep)
	}

	qpCross := SimulateWeights(md, "FLOW_NONNEG_QP_CROSS", 20.0, func(i int) []float64 { return plan.QPCrossWeights[i] })
	qpSep := SimulateSeparateNoCross(md, "FLOW_SEPARATE_NO_CROSS", 20.0, kCount, func(i int) [][]float64 { return plan.QPSubWeights[i] })
	toQPCross := ComputeTurnoverPerYr(md, qpCross)
	toQPSep := ComputeTurnoverPerYr(md, qpSep)
	if !(toQPCross < toQPSep) {
		t.Fatalf("expected QP crossing turnover %.4f < separate %.4f", toQPCross, toQPSep)
	}

	spyEx := DevExcessReturns(md, SimulateWeights(md, "SPY", 0.0, BuildSPYBenchmarkSignal(md)))
	b6040Ex := DevExcessReturns(md, SimulateWeights(md, "60_40", 0.0, Build6040BenchmarkSignal(md)))
	mCross := ComputeStrategyMetrics(md, qpCross, "COMBINER", "STRESS_20BP", toQPSep, spyEx, b6040Ex, map[string]float64{})
	mSep := ComputeStrategyMetrics(md, qpSep, "COMBINER", "STRESS_20BP", 0.0, spyEx, b6040Ex, map[string]float64{})
	if !(mCross.CrossingSavingsBps > 0.0) {
		t.Fatalf("expected positive crossing savings, got %.4f", mCross.CrossingSavingsBps)
	}
	if !(mCross.CAGR > mSep.CAGR) {
		t.Fatalf("expected crossed CAGR %.6f > separate CAGR %.6f", mCross.CAGR, mSep.CAGR)
	}
}

func TestAccountingConservation(t *testing.T) {
	md, err := LoadMarketData(defaultDevCacheDir)
	if err != nil {
		t.Fatalf("LoadMarketData: %v", err)
	}
	if md.Fence.HoldoutRows != 0 {
		t.Fatalf("holdout_rows=%d != 0", md.Fence.HoldoutRows)
	}
	if md.Fence.MaxDateFound > MaxDevDate {
		t.Fatalf("max_date_found=%s > %s", md.Fence.MaxDateFound, MaxDevDate)
	}
	devDays := md.DevEndIdx - md.DevStartIdx + 1
	if devDays != 2516 {
		t.Fatalf("expected 2516 Dev trading days, got %d", devDays)
	}

	plan := BuildCombinerPlans(md)
	kCount := len(SleeveNames)

	for _, tier := range DefaultCostTiers {
		for k, name := range SleeveNames {
			sig := plan.SleeveSignals[k]
			sim := SimulateWeights(md, name, tier.CostBpsRT, func(i int) []float64 { return sig[i] })
			if sim.MaxConserveErr > 1e-12 {
				t.Fatalf("%s @ %.0fbps conserve err %.3e > 1e-12", name, tier.CostBpsRT, sim.MaxConserveErr)
			}
		}
		for _, pair := range []struct {
			name string
			w    [][]float64
		}{
			{"FLOW_EQ_CROSS", plan.EqCrossWeights},
			{"FLOW_IVP_VOLTARGET_CROSS", plan.IVPCrossWeights},
			{"FLOW_NONNEG_QP_CROSS", plan.QPCrossWeights},
		} {
			weights := pair.w
			sim := SimulateWeights(md, pair.name, tier.CostBpsRT, func(i int) []float64 { return weights[i] })
			if sim.MaxConserveErr > 1e-12 {
				t.Fatalf("%s @ %.0fbps conserve err %.3e > 1e-12", pair.name, tier.CostBpsRT, sim.MaxConserveErr)
			}
		}
		sep := SimulateSeparateNoCross(md, "FLOW_SEPARATE_NO_CROSS", tier.CostBpsRT, kCount, func(i int) [][]float64 { return plan.QPSubWeights[i] })
		if sep.MaxConserveErr > 1e-12 {
			t.Fatalf("FLOW_SEPARATE_NO_CROSS @ %.0fbps conserve err %.3e > 1e-12", tier.CostBpsRT, sep.MaxConserveErr)
		}
	}

	tmpDir := t.TempDir()
	badCSV := filepath.Join(tmpDir, "BAD.csv")
	content := "date,open,high,low,close,adj_close,adj_open,volume\n2025-01-02,100,101,99,100,100,100,1000\n"
	if err := os.WriteFile(badCSV, []byte(content), 0o644); err != nil {
		t.Fatalf("write bad csv: %v", err)
	}
	var fence FenceAudit
	if _, err := readOHLCCSV(badCSV, &fence); err != nil {
		t.Fatalf("readOHLCCSV: %v", err)
	}
	if fence.HoldoutRows != 1 {
		t.Fatalf("expected holdout fence to detect 1 holdout row, got %d", fence.HoldoutRows)
	}
}
