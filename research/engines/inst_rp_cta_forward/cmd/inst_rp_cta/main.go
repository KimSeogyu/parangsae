package main

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"time"

	instrpcta "inst_rp_cta_forward"
)

func main() {
	devVerify := flag.Bool("dev-verify", false, "run 2015..2024 dev verification strictly from dev_cache")
	forwardLive := flag.Bool("forward-live", false, "fetch live lookback and emit Day-0+ forward paper allocation")
	devCache := flag.String("dev-cache", "/home/agent/.gemini/antigravity/scratch/parangsae/data/regime_portfolio/macro_rp_portfolio/dev_cache", "read-only dev cache directory")
	outDir := flag.String("out-dir", "/home/agent/.gemini/antigravity/scratch/parangsae/data/inst_rp_cta_forward", "output directory")
	moduleDir := flag.String("module-dir", "/home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/inst_rp_cta_forward", "go module source directory for SHA-256 hashing")
	asOf := flag.String("as-of", time.Now().UTC().Format("2006-01-02"), "forward snapshot date YYYY-MM-DD")
	flag.Parse()

	if !*devVerify && !*forwardLive {
		fmt.Fprintln(os.Stderr, "specify -dev-verify and/or -forward-live")
		os.Exit(2)
	}

	cfg := instrpcta.DefaultEngineConfig()

	if *devVerify {
		report, err := instrpcta.RunDevVerification(*devCache, *outDir, *moduleDir, cfg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "dev-verify error: %v\n", err)
			os.Exit(1)
		}
		printDevReport(report)
	}

	if *forwardLive {
		snap, appended, err := instrpcta.RunForwardLive(*outDir, *moduleDir, *asOf, cfg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "forward-live error: %v\n", err)
			os.Exit(1)
		}
		printLiveSnapshot(snap, appended)
	}
}

func printDevReport(r instrpcta.DevVerificationReport) {
	fmt.Printf("DEV VERIFICATION (%s) | files=%d rows=%d holdout_rows=%d max_date=%s\n",
		r.DevRange, r.FenceAudit.FilesChecked, r.FenceAudit.TotalRows, r.FenceAudit.HoldoutRows, r.FenceAudit.MaxDateFound)
	fmt.Printf("Combined Source SHA-256: %s\n\n", r.CombinedSourceHash)

	order := []string{
		string(instrpcta.ModeInstRPCTA),
		string(instrpcta.ModeInstRPCTANoRiskLens),
		string(instrpcta.ModeEqualWeight3Sleeve),
		string(instrpcta.ModeBenchmark6040),
	}
	fmt.Println("=== Stress 20 bps RT ===")
	fmt.Printf("%-26s %7s %7s %7s %7s %7s %8s %8s %7s %6s %7s %5s\n",
		"Strategy", "CAGR", "Rf", "ExRf", "Vol", "Sharpe", "MDD", "Boot90", "ExTop3", "t_NW", "Turn/y", "SAR")
	for _, k := range order {
		m := r.Stress20Bps[k]
		fmt.Printf("%-26s %6.2f%% %6.2f%% %6.2f%% %6.2f%% %7.2f %7.2f%% %7.2f%% %6.2f%% %6.2f %6.2fx %5d\n",
			m.Name, m.CAGR*100, m.RfCAGR*100, m.ExRf*100, m.AnnVol*100, m.SharpeRf,
			m.MDD*100, m.BootstrappedMDD90*100, m.ExTop3DaysCAGR*100, m.NeweyWestT, m.TurnoverPerYr, m.SARTriggerCount)
	}

	fmt.Println("\n=== Severe 40 bps RT ===")
	for _, k := range order {
		m := r.Severe40Bps[k]
		fmt.Printf("%-26s CAGR=%6.2f%% ExRf=%6.2f%% Vol=%6.2f%% Sharpe=%5.2f MDD=%7.2f%% Boot90=%7.2f%% t_NW=%5.2f\n",
			m.Name, m.CAGR*100, m.ExRf*100, m.AnnVol*100, m.SharpeRf, m.MDD*100, m.BootstrappedMDD90*100, m.NeweyWestT)
	}

	fmt.Println("\n=== Standalone Sleeves (20 bps RT) ===")
	sleeves := []string{
		string(instrpcta.ModeStandaloneRPERC),
		string(instrpcta.ModeStandaloneCTASym),
		string(instrpcta.ModeStandaloneQMSector),
	}
	for _, k := range sleeves {
		m := r.StandaloneSleeves20[k]
		fmt.Printf("%-20s CAGR=%6.2f%% Vol=%6.2f%% Sharpe=%5.2f MDD=%7.2f%% Turn=%5.2fx ERC_err=%.2e\n",
			m.Name, m.CAGR*100, m.AnnVol*100, m.SharpeRf, m.MDD*100, m.TurnoverPerYr, m.ERCMaxRCErr)
	}

	fmt.Println("\n=== 3x3 Sleeve Correlation Matrix ===")
	for _, a := range sleeves {
		fmt.Printf("%-20s", a)
		for _, b := range sleeves {
			fmt.Printf(" %+6.3f", r.SleeveCorr3x3[a][b])
		}
		fmt.Println()
	}

	inst := r.Stress20Bps[string(instrpcta.ModeInstRPCTA)]
	fmt.Printf("\nINST_RP_CTA diagnostics: max_conserve_err=%.3e erc_max_rc_err=%.3e max_single_etf=%.4f avg_gross=%.4f avg_mdi100=%.3f max_smt=%.3f smt_days=%d sar_triggers=%d sar_restarts=%d\n",
		inst.MaxConserveErr, inst.ERCMaxRCErr, inst.MaxSingleETFGross, inst.AvgGross, inst.AvgMDI100, inst.MaxSMT, inst.SMTTriggerDays, inst.SARTriggerCount, inst.SARRestartCount)
}

func printLiveSnapshot(s instrpcta.LiveAllocationSnapshot, appended bool) {
	fmt.Printf("\nLIVE FORWARD PAPER SNAPSHOT | as_of=%s last_bar=%s ledger_appended=%v\n",
		s.AsOfDate, s.LastMarketBarDate, appended)
	fmt.Printf("Gross=%.2f%% Net=%.2f%% TBillCash(%s)=%.2f%% MaxSingleETF=%.2f%%\n",
		s.GrossExposure*100, s.NetExposure*100, s.TBillProxy, s.TBillCashWeight*100, s.MaxSingleETFGross*100)
	fmt.Printf("Regime: Vol=%s Trend=%s Corr=%s Carry=%s CrisisProb=%.3f VIX=%.2f CorrSPYTLT60=%+.3f\n",
		s.Regime.VolState, s.Regime.TrendState, s.Regime.CorrState, s.Regime.CarryState,
		s.Regime.CrisisProb, s.Regime.VIX, s.Regime.CorrSPYTLT60)
	fmt.Printf("StructuralBreak(SPY): SMT=%.3f QADF=%.3f CADF=%.3f SADF=%.3f | MDI100=%.3f | RiskLens=%.2fx VolScalar=%.3fx ExAnteVol=%.2f%%\n",
		s.StructuralBreak.SMT, s.StructuralBreak.QADF, s.StructuralBreak.CADF, s.StructuralBreak.SADF,
		s.MDI100d, s.RiskLensMultiplier, s.VolTargetScalar, s.ExAntePortfolioVol*100)
	fmt.Printf("SAR: mult=%.2fx throttled=%v live_eq=%.6f shadow_eq=%.6f live_peak=%.6f shadow_trough=%.6f triggers=%d restarts=%d\n",
		s.StopAndRestartMult, s.SARState.Throttled, s.LiveEquity, s.ShadowEquity,
		s.SARState.LivePeak, s.SARState.ShadowTrough, s.SARState.TriggerCount, s.SARState.RestartCount)
	fmt.Printf("CarryOverlay(SEPARATE): gate=%v funding7d=%.2f%% rf=%.2f%% spread=%+.2f%% basis=%+.2fbps\n",
		s.CarryOverlay.CarryOverlayGate, s.CarryOverlay.Binance7dFunding, s.CarryOverlay.RfPct,
		s.CarryOverlay.CarrySpreadAPRPct, s.CarryOverlay.LiveBasisBps)

	syms := make([]string, 0, len(s.ETFTargetWeights))
	for sym := range s.ETFTargetWeights {
		syms = append(syms, sym)
	}
	sort.Strings(syms)
	fmt.Println("ETF Target Weights:")
	for _, sym := range syms {
		fmt.Printf("  %-6s %+7.2f%%\n", sym, s.ETFTargetWeights[sym]*100)
	}
}
