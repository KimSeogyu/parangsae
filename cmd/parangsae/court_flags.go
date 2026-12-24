package main

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
)

func flagExitCode(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return 2
}

func parseFlagsOnly(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return nil
	}
	err := fmt.Errorf("%s: unexpected argument %q; a boolean flag takes its value as --flag=false", fs.Name(), fs.Arg(0))
	_, _ = fmt.Fprintln(fs.Output(), err)
	return err
}

type courtFlags struct {
	strategyName    string
	marketName      string
	trackName       string
	liquidityPolicy string
	benchmarkSymbol string
	maxPartBps      int64
	hypothesisID    string
	preregPath      string
	streamPath      string
	holdoutPath     string
	unlockHoldout   bool
	scratchLogPath  string
	scratchLogSet   bool
	receiptOut      string
	devReportOut    string
	reportHTMLOut   string
	reportHTMLSet   bool
	familyTrials    int
	initialKRW      int64
	idleRateBps     int64
}

func parseCourtFlags(args []string) (courtFlags, error) {
	fs := flag.NewFlagSet("court", flag.ContinueOnError)
	var cf courtFlags
	fs.StringVar(&cf.strategyName, "strategy", "tender", courtStrategyUsage())
	fs.StringVar(&cf.marketName, "market", "KRX_KOSPI", "default cost market: KRX_KOSPI | KRX_KOSDAQ | KRX_ETF | US | CRYPTO_SPOT | CRYPTO_PERP")
	fs.StringVar(&cf.trackName, "track", "alpha", "evaluation track: alpha | beta_audit")
	fs.StringVar(&cf.liquidityPolicy, "liquidity-policy", "auto", "liquidity policy: auto | volume_cap | etf_lp; etf_lp has no fill size limit and is for beta_audit only; auto is etf_lp for KRX_ETF under beta_audit and volume_cap otherwise")
	fs.StringVar(&cf.benchmarkSymbol, "benchmark", "", "optional benchmark symbol in --stream for beta_audit")
	fs.Int64Var(&cf.maxPartBps, "max-participation-bps", 1000, "per-bar volume participation cap in bps [0..10000]; recorded in the receipt config")
	fs.StringVar(&cf.hypothesisID, "hypothesis", "", "unique hypothesis id")
	fs.StringVar(&cf.preregPath, "prereg", "", "path to frozen preregistration markdown; must live in <repo root>/research/prereg, whose trials.jsonl counts the run, unless --scratch-trial-log is set (exit 2)")
	fs.StringVar(&cf.streamPath, "stream", "", "path to dev bitemporal fact stream JSONL; exits 2 before a trial is recorded when --market can trade nothing in it before 2025-01-01")
	fs.StringVar(&cf.holdoutPath, "holdout-stream", "", "optional sealed holdout stream JSONL; exits 2 when it shares no tradable symbol with --stream, unless the strategy chooses symbols from filings and a tradable symbol has a filing in it")
	fs.BoolVar(&cf.unlockHoldout, "unlock-holdout", false, "run the sealed --holdout-stream; the unlock is recorded before the run and cannot be repeated, so it needs a --receipt-out that can be written; exits 2 without one, with --scratch-trial-log, or on --track=beta_audit")
	fs.StringVar(&cf.scratchLogPath, "scratch-trial-log", "", "record the run in this scratch log instead of the canonical <repo root>/research/prereg/trials.jsonl, for reproduction and benchmarks: --prereg may live anywhere, a pass is UNCOUNTED_PASS (exit 4), the receipt says canonical=false and never supports live; exits 2 with --unlock-holdout, or when the path is blank, padded with whitespace, inside a research/prereg directory or a hard link")
	fs.StringVar(&cf.receiptOut, "receipt-out", "", "path to save the verdict JSON receipt; optional, but --unlock-holdout requires it; exits 2 before a trial is recorded when it cannot be written, like the other output paths")
	fs.StringVar(&cf.devReportOut, "dev-report-out", "", "optional path to save the dev run's daily equity, realized volatility and drawdown, and DSR at --family-trials; requires --family-trials")
	fs.StringVar(&cf.reportHTMLOut, "report-html", "", "optional path to save an offline HTML tearsheet of the dev run and its verdict")
	fs.IntVar(&cf.familyTrials, "family-trials", 0, "preregistered trial count of the whole strategy family (>= 1), used only for the --dev-report-out DSR; the verdict keeps the trial log's M")
	fs.Int64Var(&cf.initialKRW, "initial-krw", 100_000_000, "initial cash in KRW, above 0")
	fs.Int64Var(&cf.idleRateBps, "idle-rate-bps", 300, "risk-free idle cash parking rate in bps, 0 or more")
	if err := parseFlagsOnly(fs, args); err != nil {
		return courtFlags{}, err
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "scratch-trial-log":
			cf.scratchLogSet = true
		case "report-html":
			cf.reportHTMLSet = true
		}
	})
	cf.reportHTMLOut = strings.TrimSpace(cf.reportHTMLOut)
	return cf, nil
}

func validateCourtFlags(cf courtFlags, logger *slog.Logger) bool {
	track, err := parseCourtTrack(cf.trackName)
	if err != nil {
		logger.Error("invalid --track", "track", cf.trackName, "err", err)
		return false
	}
	if lp := strings.TrimSpace(cf.liquidityPolicy); lp != "" && lp != "auto" {
		if _, err := instrument.ParseLiquidityPolicy(lp); err != nil {
			logger.Error("invalid --liquidity-policy", "liquidity_policy", cf.liquidityPolicy, "err", err)
			return false
		}
	}
	if !validateCourtRequiredFlags(cf, track, logger) {
		return false
	}
	if cf.scratchLogSet && cf.unlockHoldout {
		logger.Error("--unlock-holdout needs the canonical trial log and cannot run with --scratch-trial-log")
		return false
	}
	if cf.unlockHoldout && strings.TrimSpace(cf.holdoutPath) == "" {
		logger.Error("--holdout-stream is required when --unlock-holdout is set")
		return false
	}
	if !validDevReportFlags(cf) {
		logger.Error("--dev-report-out and --family-trials (>= 1) must be set together", "dev_report_out", cf.devReportOut, "family_trials", cf.familyTrials)
		return false
	}
	if cf.reportHTMLSet && cf.reportHTMLOut == "" {
		logger.Error("--report-html path must be non-empty")
		return false
	}
	if cf.maxPartBps < 0 || cf.maxPartBps > fixed.BpsDenom {
		logger.Error("invalid max-participation-bps", "value", cf.maxPartBps)
		return false
	}
	return true
}

func validateCourtRequiredFlags(cf courtFlags, track court.Track, logger *slog.Logger) bool {
	if track == court.TrackBetaAudit {
		if strings.TrimSpace(cf.streamPath) == "" {
			logger.Error("required flag for beta_audit: --stream")
			return false
		}
		if cf.unlockHoldout {
			logger.Error("--unlock-holdout is forbidden on --track=beta_audit")
			return false
		}
		needsMeta := cf.scratchLogSet || strings.TrimSpace(cf.preregPath) != ""
		if needsMeta && (strings.TrimSpace(cf.hypothesisID) == "" || strings.TrimSpace(cf.preregPath) == "") {
			logger.Error("required flags when recording a trial: --hypothesis, --prereg")
			return false
		}
		return true
	}
	if strings.TrimSpace(cf.hypothesisID) == "" || strings.TrimSpace(cf.preregPath) == "" || strings.TrimSpace(cf.streamPath) == "" {
		logger.Error("required flags: --hypothesis, --prereg, --stream")
		return false
	}
	return true
}
