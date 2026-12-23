package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/KimSeogyu/parangsae/internal/sleeves/f1pension"
	"github.com/KimSeogyu/parangsae/internal/sleeves/instrpcta"
	"github.com/KimSeogyu/parangsae/internal/sleeves/lftqvqm"
)

func runForwardF1(dataRoot, repoRoot, asOf string) (map[string]any, error) {
	outDir := filepath.Join(dataRoot, "f1_pension_rebal_forward")
	modDir := filepath.Join(repoRoot, "internal", "sleeves", "f1pension")
	row, appended, err := f1pension.RunForwardLive(outDir, modDir, asOf)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"appended":          appended,
		"as_of_date":        row.AsOfDate,
		"forward_paper_day": row.ForwardPaperDay,
		"row":               row,
	}, nil
}

func runForwardInst(dataRoot, repoRoot, asOf string) (map[string]any, error) {
	outDir := filepath.Join(dataRoot, "inst_rp_cta_forward")
	modDir := filepath.Join(repoRoot, "internal", "sleeves", "instrpcta")
	snap, appended, err := instrpcta.RunForwardLive(outDir, modDir, asOf, instrpcta.DefaultEngineConfig())
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"appended":          appended,
		"as_of_date":        snap.AsOfDate,
		"forward_paper_day": snap.ForwardPaperDay,
		"snapshot":          snap,
	}, nil
}

func runForwardLft(dataRoot, repoRoot, asOf string, forceRebalance bool) (map[string]any, error) {
	outDir := filepath.Join(dataRoot, "lft_qv_qm_forward")
	modDir := filepath.Join(repoRoot, "internal", "sleeves", "lftqvqm")
	cfg := lftqvqm.DefaultEngineConfig(outDir, modDir, asOf)
	cfg.ForceRebalance = forceRebalance
	snap, appended, err := lftqvqm.RunForwardLive(cfg)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"appended":          appended,
		"as_of_date":        snap.AsOfDate,
		"forward_paper_day": snap.ForwardPaperDay,
		"snapshot":          snap,
	}, nil
}

func runForward(args []string) int {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	fs := flag.NewFlagSet("forward", flag.ContinueOnError)
	sleeve := fs.String("sleeve", "all", "frozen forward sleeve: f1 | inst_rp_cta | lft_qv_qm | all")
	dataRoot := fs.String("data-root", "./data", "root data directory containing frozen forward ledgers")
	repoRoot := fs.String("repo-root", ".", "parangsae repository root for source SHA-256")
	asOf := fs.String("as-of", time.Now().UTC().Format("2006-01-02"), "as-of UTC date YYYY-MM-DD")
	forceRebalance := fs.Bool("force-rebalance", false, "force rebalance on lft_qv_qm")
	if err := parseFlagsOnly(fs, args); err != nil {
		return flagExitCode(err)
	}

	runF1 := *sleeve == "all" || *sleeve == "f1"
	runInst := *sleeve == "all" || *sleeve == "inst_rp_cta"
	runLft := *sleeve == "all" || *sleeve == "lft_qv_qm"
	if !runF1 && !runInst && !runLft {
		logger.Error("unknown --sleeve", "sleeve", *sleeve)
		return 2
	}

	results := make(map[string]any)
	if runF1 {
		res, err := runForwardF1(*dataRoot, *repoRoot, *asOf)
		if err != nil {
			logger.Error("f1_pension_rebal failed", "err", err)
			return 1
		}
		results["f1_pension_rebal"] = res
	}
	if runInst {
		res, err := runForwardInst(*dataRoot, *repoRoot, *asOf)
		if err != nil {
			logger.Error("inst_rp_cta failed", "err", err)
			return 1
		}
		results["inst_rp_cta"] = res
	}
	if runLft {
		res, err := runForwardLft(*dataRoot, *repoRoot, *asOf, *forceRebalance)
		if err != nil {
			logger.Error("lft_qv_qm failed", "err", err)
			return 1
		}
		results["lft_qv_qm"] = res
	}

	b, _ := json.MarshalIndent(results, "", "  ")
	fmt.Println(string(b))
	return 0
}
