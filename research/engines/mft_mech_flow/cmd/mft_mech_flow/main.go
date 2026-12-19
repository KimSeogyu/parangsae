package main

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	mf "mft_mech_flow"
)

func computeSourceHashes(moduleRoot string) (map[string]string, string, error) {
	files := make([]string, 0)
	err := filepath.WalkDir(moduleRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), ".go") {
			rel, relErr := filepath.Rel(moduleRoot, path)
			if relErr != nil {
				return relErr
			}
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	sort.Strings(files)

	perFile := make(map[string]string, len(files))
	comb := sha256.New()
	for _, rel := range files {
		raw, rErr := os.ReadFile(filepath.Join(moduleRoot, rel))
		if rErr != nil {
			return nil, "", rErr
		}
		sum := sha256.Sum256(raw)
		hexSum := hex.EncodeToString(sum[:])
		perFile[rel] = hexSum
		comb.Write([]byte(rel))
		comb.Write([]byte(":"))
		comb.Write([]byte(hexSum))
		comb.Write([]byte("\n"))
	}
	return perFile, hex.EncodeToString(comb.Sum(nil)), nil
}

func main() {
	cacheDir := flag.String("cache", "/home/agent/.gemini/antigravity/scratch/parangsae/data/mft_etf_qp/dev_cache", "dev cache dir")
	instRef := flag.String("inst-ref", "/home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward/dev_verification_2015_2024.json", "inst rp cta reference json")
	outDir := flag.String("out", "/home/agent/.gemini/antigravity/scratch/parangsae/data/mft_mech_flow", "output dir")
	modRoot := flag.String("mod-root", "/home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/mft_mech_flow", "go module root")
	flag.Parse()

	md, err := mf.LoadMarketData(*cacheDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load market data: %v\n", err)
		os.Exit(1)
	}
	instYearly, err := mf.LoadInstRPCTAYearly(*instRef)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load inst ref: %v\n", err)
		os.Exit(1)
	}

	plan := mf.BuildCombinerPlans(md)

	spySim0 := mf.SimulateWeights(md, "SPY_BENCHMARK", 0.0, mf.BuildSPYBenchmarkSignal(md))
	bench6040Sim0 := mf.SimulateWeights(md, "BENCH_60_40", 0.0, mf.Build6040BenchmarkSignal(md))
	spyEx := mf.DevExcessReturns(md, spySim0)
	bench6040Ex := mf.DevExcessReturns(md, bench6040Sim0)

	kCount := len(mf.SleeveNames)
	tierResults := make(map[string]map[string]mf.StrategyMetrics, len(mf.DefaultCostTiers))
	sleeveEx20 := make([][]float64, kCount)

	for _, tier := range mf.DefaultCostTiers {
		mMap := make(map[string]mf.StrategyMetrics, kCount+len(mf.CombinerNames)+2)

		for k, sName := range mf.SleeveNames {
			sig := plan.SleeveSignals[k]
			sim := mf.SimulateWeights(md, sName, tier.CostBpsRT, func(t int) []float64 {
				return sig[t]
			})
			if tier.Name == "STRESS_20BP" {
				sleeveEx20[k] = mf.DevExcessReturns(md, sim)
			}
			mMap[sName] = mf.ComputeStrategyMetrics(md, sim, "SLEEVE", tier.Name, 0.0, spyEx, bench6040Ex, instYearly)
		}

		eqCrossSim := mf.SimulateWeights(md, "FLOW_EQ_CROSS", tier.CostBpsRT, func(t int) []float64 {
			return plan.EqCrossWeights[t]
		})
		eqSepSim := mf.SimulateSeparateNoCross(md, "FLOW_EQ_NO_CROSS_REF", tier.CostBpsRT, kCount, func(t int) [][]float64 {
			return plan.EqSubWeights[t]
		})
		mMap["FLOW_EQ_CROSS"] = mf.ComputeStrategyMetrics(
			md, eqCrossSim, "COMBINER", tier.Name, mf.ComputeTurnoverPerYr(md, eqSepSim), spyEx, bench6040Ex, instYearly,
		)

		ivpCrossSim := mf.SimulateWeights(md, "FLOW_IVP_VOLTARGET_CROSS", tier.CostBpsRT, func(t int) []float64 {
			return plan.IVPCrossWeights[t]
		})
		ivpSepSim := mf.SimulateSeparateNoCross(md, "FLOW_IVP_NO_CROSS_REF", tier.CostBpsRT, kCount, func(t int) [][]float64 {
			return plan.IVPSubWeights[t]
		})
		mMap["FLOW_IVP_VOLTARGET_CROSS"] = mf.ComputeStrategyMetrics(
			md, ivpCrossSim, "COMBINER", tier.Name, mf.ComputeTurnoverPerYr(md, ivpSepSim), spyEx, bench6040Ex, instYearly,
		)

		qpCrossSim := mf.SimulateWeights(md, "FLOW_NONNEG_QP_CROSS", tier.CostBpsRT, func(t int) []float64 {
			return plan.QPCrossWeights[t]
		})
		qpSepSim := mf.SimulateSeparateNoCross(md, "FLOW_SEPARATE_NO_CROSS", tier.CostBpsRT, kCount, func(t int) [][]float64 {
			return plan.QPSubWeights[t]
		})
		mMap["FLOW_NONNEG_QP_CROSS"] = mf.ComputeStrategyMetrics(
			md, qpCrossSim, "COMBINER", tier.Name, mf.ComputeTurnoverPerYr(md, qpSepSim), spyEx, bench6040Ex, instYearly,
		)
		mMap["FLOW_SEPARATE_NO_CROSS"] = mf.ComputeStrategyMetrics(
			md, qpSepSim, "COMBINER", tier.Name, 0.0, spyEx, bench6040Ex, instYearly,
		)

		spyTier := mf.SimulateWeights(md, "SPY_BENCHMARK", tier.CostBpsRT, mf.BuildSPYBenchmarkSignal(md))
		b6040Tier := mf.SimulateWeights(md, "BENCH_60_40", tier.CostBpsRT, mf.Build6040BenchmarkSignal(md))
		mMap["SPY_BENCHMARK"] = mf.ComputeStrategyMetrics(md, spyTier, "BENCHMARK", tier.Name, 0.0, spyEx, bench6040Ex, instYearly)
		mMap["BENCH_60_40"] = mf.ComputeStrategyMetrics(md, b6040Tier, "BENCHMARK", tier.Name, 0.0, spyEx, bench6040Ex, instYearly)

		tierResults[tier.Name] = mMap
	}

	corr6x6 := mf.ComputeSleeveCorrMatrix(mf.SleeveNames, sleeveEx20)
	srcHashes, combHash, err := computeSourceHashes(*modRoot)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hash sources: %v\n", err)
		os.Exit(1)
	}

	report := mf.FullReport{
		GeneratedAtUTC:       time.Now().UTC().Format(time.RFC3339),
		DevRange:             md.Dates[md.DevStartIdx] + ".." + md.Dates[md.DevEndIdx],
		WarmupRange:          md.Dates[0] + ".." + md.Dates[md.DevStartIdx-1],
		FenceAudit:           md.Fence,
		EngineSourceSHA256:   srcHashes,
		CombinedSourceSHA256: combHash,
		CostTiers:            tierResults,
		SleeveCorr6x6:        corr6x6,
		InstRPCTAYearly:      instYearly,
		QPMaxKKTResidual:     plan.QPMaxKKTResidual,
	}

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "mkdir out: %v\n", err)
		os.Exit(1)
	}

	jsonPath := filepath.Join(*outDir, "mft_flow_results.json")
	jsonBytes, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "marshal json: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(jsonPath, jsonBytes, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "write json: %v\n", err)
		os.Exit(1)
	}

	csvPath := filepath.Join(*outDir, "mft_flow_summary.csv")
	if err := writeSummaryCSV(csvPath, report); err != nil {
		fmt.Fprintf(os.Stderr, "write csv: %v\n", err)
		os.Exit(1)
	}

	printConsoleSummary(report)
}

func writeSummaryCSV(path string, report mf.FullReport) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}

	w := csv.NewWriter(f)
	header := []string{
		"cost_tier", "cost_bps_rt", "kind", "strategy",
		"cagr", "rf_cagr", "ex_rf", "ann_vol", "sharpe_rf",
		"mdd", "boot_mdd_50", "boot_mdd_90", "ex_top3_cagr",
		"margin_bps", "margin_bps_rt", "turnover_per_yr", "active_days_pct",
		"crossing_savings_bps_yr", "t_nw", "p_7d",
		"avg_gross", "max_single_etf_gross", "max_conserve_err",
		"corr_vs_spy", "corr_vs_60_40", "yearly_corr_vs_inst_rp_cta",
	}
	if err := w.Write(header); err != nil {
		return err
	}

	orderedNames := make([]string, 0, len(mf.SleeveNames)+len(mf.CombinerNames)+2)
	orderedNames = append(orderedNames, mf.SleeveNames...)
	orderedNames = append(orderedNames, mf.CombinerNames...)
	orderedNames = append(orderedNames, "SPY_BENCHMARK", "BENCH_60_40")

	for _, tier := range mf.DefaultCostTiers {
		mMap := report.CostTiers[tier.Name]
		for _, name := range orderedNames {
			m := mMap[name]
			rec := []string{
				tier.Name,
				fmt.Sprintf("%.1f", m.CostBpsRT),
				m.Kind,
				m.Name,
				fmt.Sprintf("%.6f", m.CAGR),
				fmt.Sprintf("%.6f", m.RfCAGR),
				fmt.Sprintf("%.6f", m.ExRf),
				fmt.Sprintf("%.6f", m.AnnVol),
				fmt.Sprintf("%.4f", m.SharpeRf),
				fmt.Sprintf("%.6f", m.MDD),
				fmt.Sprintf("%.6f", m.BootMDD50),
				fmt.Sprintf("%.6f", m.BootMDD90),
				fmt.Sprintf("%.6f", m.ExTop3DaysCAGR),
				fmt.Sprintf("%.3f", m.MarginBps),
				fmt.Sprintf("%.3f", m.MarginBpsRT),
				fmt.Sprintf("%.4f", m.TurnoverPerYr),
				fmt.Sprintf("%.2f", m.ActiveDaysPct),
				fmt.Sprintf("%.3f", m.CrossingSavingsBps),
				fmt.Sprintf("%.4f", m.TNW),
				fmt.Sprintf("%.4f", m.P7D),
				fmt.Sprintf("%.4f", m.AvgGross),
				fmt.Sprintf("%.4f", m.MaxSingleETFGross),
				fmt.Sprintf("%.3e", m.MaxConserveErr),
				fmt.Sprintf("%.4f", m.CorrVsSPY),
				fmt.Sprintf("%.4f", m.CorrVs6040),
				fmt.Sprintf("%.4f", m.YearlyCorrInstRPCTA),
			}
			if err := w.Write(rec); err != nil {
				return err
			}
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func printConsoleSummary(report mf.FullReport) {
	fmt.Printf("FenceAudit: files=%d rows=%d holdout_rows=%d max_date=%s\n",
		report.FenceAudit.FilesChecked, report.FenceAudit.TotalRows, report.FenceAudit.HoldoutRows, report.FenceAudit.MaxDateFound)
	fmt.Printf("CombinedSourceSHA256: %s\n", report.CombinedSourceSHA256)
	fmt.Printf("QPMaxKKTResidual: %.3e\n", report.QPMaxKKTResidual)

	orderedNames := make([]string, 0, len(mf.SleeveNames)+len(mf.CombinerNames)+2)
	orderedNames = append(orderedNames, mf.SleeveNames...)
	orderedNames = append(orderedNames, mf.CombinerNames...)
	orderedNames = append(orderedNames, "SPY_BENCHMARK", "BENCH_60_40")

	for _, tier := range mf.DefaultCostTiers {
		fmt.Printf("\n=== %s (%.0f bps RT) ===\n", tier.Name, tier.CostBpsRT)
		fmt.Printf("%-34s %7s %7s %7s %6s %7s %7s %7s %7s %6s %6s %6s %6s %6s\n",
			"Strategy", "CAGR", "ExRf", "Vol", "Shrp", "MDD", "Boot90", "ExT3", "MgnBp", "TO/yr", "Act%", "Cross", "t_NW", "p_7d")
		mMap := report.CostTiers[tier.Name]
		for _, name := range orderedNames {
			m := mMap[name]
			fmt.Printf("%-34s %6.2f%% %6.2f%% %6.2f%% %6.2f %6.2f%% %6.2f%% %6.2f%% %7.2f %6.2f %5.1f%% %6.1f %6.2f %6.3f\n",
				m.Name, m.CAGR*100, m.ExRf*100, m.AnnVol*100, m.SharpeRf,
				m.MDD*100, m.BootMDD90*100, m.ExTop3DaysCAGR*100,
				m.MarginBps, m.TurnoverPerYr, m.ActiveDaysPct, m.CrossingSavingsBps,
				m.TNW, m.P7D)
		}
	}
}
