package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	lftqvqm "lft_qv_qm_forward"
)

func main() {
	forwardLive := flag.Bool("forward-live", false, "run forward paper engine")
	outDir := flag.String("out-dir", "", "output directory")
	moduleDir := flag.String("module-dir", "", "module source directory for SHA-256")
	asOf := flag.String("as-of", time.Now().UTC().Format("2006-01-02"), "as-of UTC date YYYY-MM-DD")
	forceRebalance := flag.Bool("force-rebalance", false, "force full universe rebalance")
	flag.Parse()

	if !*forwardLive {
		fmt.Fprintln(os.Stderr, "must pass -forward-live")
		os.Exit(2)
	}
	if *outDir == "" || *moduleDir == "" {
		fmt.Fprintln(os.Stderr, "-out-dir and -module-dir are required")
		os.Exit(2)
	}

	cfg := lftqvqm.DefaultEngineConfig(*outDir, *moduleDir, *asOf)
	cfg.ForceRebalance = *forceRebalance

	snap, appended, err := lftqvqm.RunForwardLive(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	summary := map[string]any{
		"as_of_date":             snap.AsOfDate,
		"last_market_bar_date":   snap.LastMarketBarDate,
		"appended":               appended,
		"mode_executed":          snap.ModeExecuted,
		"rebalanced_today":       snap.RebalancedToday,
		"forward_paper_day":      snap.ForwardPaperDay,
		"equity_idio_10bp":       snap.EquityIdio10bp,
		"equity_idio_20bp":       snap.EquityIdio20bp,
		"equity_ew_10bp":         snap.EquityEW10bp,
		"equity_ew_20bp":         snap.EquityEW20bp,
		"equity_sma12m_20bp":     snap.EquitySMA12M20bp,
		"spy_equity":             snap.SPYEquity,
		"rf_equity":              snap.RFEquity,
		"max_conserve_err":       snap.MaxConserveErr,
		"spy_above_sma252":       snap.SPYAboveSMA252,
		"priced_ok":              snap.AuditStats.PricedOK,
		"sec_ok":                 snap.AuditStats.SECOK,
		"non_fin_re_ok":          snap.AuditStats.NonFinREOK,
		"qv_eligible":            snap.AuditStats.QVEligible,
		"qm_eligible":            snap.AuditStats.QMEligible,
		"gpa_fallback_count":     snap.AuditStats.GPAFallbackCount,
		"overlap_count":          snap.AuditStats.OverlapCount,
		"combined_source_sha256": snap.CombinedSourceSHA256,
	}
	raw, _ := json.Marshal(summary)
	fmt.Println(string(raw))
}
