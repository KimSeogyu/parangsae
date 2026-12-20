package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"parangsae/internal/sleeves/f1pension"
	"parangsae/internal/sleeves/instrpcta"
	"parangsae/internal/sleeves/lftqvqm"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	sleeve := flag.String("sleeve", "all", "frozen forward sleeve: f1 | inst_rp_cta | lft_qv_qm | all")
	dataRoot := flag.String("data-root", "./data", "root data directory containing frozen forward ledgers")
	repoRoot := flag.String("repo-root", ".", "parangsae repository root for source SHA-256")
	asOf := flag.String("as-of", time.Now().UTC().Format("2006-01-02"), "as-of UTC date YYYY-MM-DD")
	forceRebalance := flag.Bool("force-rebalance", false, "force rebalance on lft_qv_qm")
	flag.Parse()

	runF1 := *sleeve == "all" || *sleeve == "f1"
	runInst := *sleeve == "all" || *sleeve == "inst_rp_cta"
	runLft := *sleeve == "all" || *sleeve == "lft_qv_qm"
	if !runF1 && !runInst && !runLft {
		logger.Error("unknown --sleeve", "sleeve", *sleeve)
		os.Exit(2)
	}

	results := make(map[string]any)
	if runF1 {
		outDir := filepath.Join(*dataRoot, "f1_pension_rebal_forward")
		modDir := filepath.Join(*repoRoot, "internal", "sleeves", "f1pension")
		row, appended, err := f1pension.RunForwardLive(outDir, modDir, *asOf)
		if err != nil {
			logger.Error("f1_pension_rebal failed", "err", err)
			os.Exit(1)
		}
		results["f1_pension_rebal"] = map[string]any{
			"appended":          appended,
			"as_of_date":        row.AsOfDate,
			"forward_paper_day": row.ForwardPaperDay,
			"row":               row,
		}
	}
	if runInst {
		outDir := filepath.Join(*dataRoot, "inst_rp_cta_forward")
		modDir := filepath.Join(*repoRoot, "internal", "sleeves", "instrpcta")
		cfg := instrpcta.DefaultEngineConfig()
		snap, appended, err := instrpcta.RunForwardLive(outDir, modDir, *asOf, cfg)
		if err != nil {
			logger.Error("inst_rp_cta failed", "err", err)
			os.Exit(1)
		}
		results["inst_rp_cta"] = map[string]any{
			"appended":          appended,
			"as_of_date":        snap.AsOfDate,
			"forward_paper_day": snap.ForwardPaperDay,
			"snapshot":          snap,
		}
	}
	if runLft {
		outDir := filepath.Join(*dataRoot, "lft_qv_qm_forward")
		modDir := filepath.Join(*repoRoot, "internal", "sleeves", "lftqvqm")
		cfg := lftqvqm.DefaultEngineConfig(outDir, modDir, *asOf)
		cfg.ForceRebalance = *forceRebalance
		snap, appended, err := lftqvqm.RunForwardLive(cfg)
		if err != nil {
			logger.Error("lft_qv_qm failed", "err", err)
			os.Exit(1)
		}
		results["lft_qv_qm"] = map[string]any{
			"appended":          appended,
			"as_of_date":        snap.AsOfDate,
			"forward_paper_day": snap.ForwardPaperDay,
			"snapshot":          snap,
		}
	}

	b, _ := json.MarshalIndent(results, "", "  ")
	fmt.Println(string(b))
}
