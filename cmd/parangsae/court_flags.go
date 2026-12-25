package main

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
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

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }

func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

type courtFlags struct {
	strategyName       string
	assetClass         string
	specDir            string
	specDirSet         bool
	trackName          string
	liquidityPolicy    string
	benchmarkSymbol    string
	maxPartBps         int64
	hypothesisID       string
	preregPath         string
	preregSHA256       string
	devManifest        string
	holdoutManifest    string
	holdoutStart       string
	holdoutEnd         string
	unlockHoldout      bool
	scratchLogPath     string
	scratchLogSet      bool
	receiptOut         string
	devReportOut       string
	reportHTMLOut      string
	reportHTMLSet      bool
	familyTrials       int
	initialCapitals    stringSliceFlag
	realmMaps          stringSliceFlag
	reportingCurrency  string
	evalReturnInterval string
}

func parseCourtFlags(args []string) (courtFlags, error) {
	fs := flag.NewFlagSet("court", flag.ContinueOnError)
	var cf courtFlags
	fs.StringVar(&cf.strategyName, "strategy", "tender", courtStrategyUsage())
	fs.StringVar(&cf.assetClass, "asset-class", "", "required asset class: KRX_EQUITY | CRYPTO_SPOT_PERP | TOKENIZED_EQUITY | US_EQUITY")
	fs.StringVar(&cf.specDir, "spec-dir", "spec/markets", "market specification directory")
	fs.StringVar(&cf.trackName, "track", "alpha", "evaluation track: alpha | beta_audit")
	fs.StringVar(&cf.liquidityPolicy, "liquidity-policy", "auto", "liquidity policy: auto | volume_cap | etf_lp")
	fs.StringVar(&cf.benchmarkSymbol, "benchmark", "", "optional benchmark instrument id (<venue>:<market_type>:<native_symbol>)")
	fs.Int64Var(&cf.maxPartBps, "max-participation-bps", 1000, "per-bar volume participation cap in bps [0..10000]")
	fs.StringVar(&cf.hypothesisID, "hypothesis", "", "unique hypothesis id")
	fs.StringVar(&cf.preregPath, "prereg", "", "path to frozen preregistration markdown")
	fs.StringVar(&cf.preregSHA256, "prereg-sha256", "", "optional expected SHA-256 hex digest of --prereg")
	fs.StringVar(&cf.devManifest, "dev-manifest", "", "path to dev dataset manifest.json")
	fs.StringVar(&cf.holdoutManifest, "holdout-manifest", "", "optional sealed holdout manifest.json")
	fs.StringVar(&cf.holdoutStart, "holdout-start", "", "inclusive holdout start date YYYY-MM-DD")
	fs.StringVar(&cf.holdoutEnd, "holdout-end", "", "inclusive holdout end date YYYY-MM-DD")
	fs.BoolVar(&cf.unlockHoldout, "unlock-holdout", false, "run the sealed --holdout-manifest")
	fs.StringVar(&cf.scratchLogPath, "scratch-trial-log", "", "record the run in this scratch trial log")
	fs.StringVar(&cf.receiptOut, "receipt-out", "", "path to save the verdict JSON receipt")
	fs.StringVar(&cf.devReportOut, "dev-report-out", "", "optional path to save the dev run report JSON")
	fs.StringVar(&cf.reportHTMLOut, "report-html", "", "optional path to save an offline HTML tearsheet")
	fs.IntVar(&cf.familyTrials, "family-trials", 0, "preregistered trial count of the whole strategy family (>= 1)")
	fs.Var(&cf.initialCapitals, "initial-capital", "repeatable <venue>:<account>:<asset>:<amount> or single-venue shorthand <asset>:<amount>")
	fs.Var(&cf.realmMaps, "realm-map", "repeatable <instrument_id>=<venue>:<account>")
	fs.StringVar(&cf.reportingCurrency, "reporting-currency", "", "required reporting currency asset ID")
	fs.StringVar(&cf.evalReturnInterval, "eval-return-interval", "1d", "evaluation return interval: 1d | 1h")
	if err := parseFlagsOnly(fs, args); err != nil {
		return courtFlags{}, err
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "scratch-trial-log":
			cf.scratchLogSet = true
		case "report-html":
			cf.reportHTMLSet = true
		case "spec-dir":
			cf.specDirSet = true
		}
	})
	cf.reportHTMLOut = strings.TrimSpace(cf.reportHTMLOut)
	return cf, nil
}

func validateCourtFlags(cf courtFlags, logger *slog.Logger) bool {
	if _, err := parseCourtTrack(cf.trackName); err != nil {
		logger.Error("invalid --track", "track", cf.trackName, "err", err)
		return false
	}
	if !spec.AssetClass(strings.TrimSpace(cf.assetClass)).Valid() {
		logger.Error("invalid or missing --asset-class", "asset_class", cf.assetClass)
		return false
	}
	if lp := strings.TrimSpace(cf.liquidityPolicy); lp != "" && lp != "auto" {
		if _, err := parseCourtLiquidityPolicyStr(lp); err != nil {
			logger.Error("invalid --liquidity-policy", "liquidity_policy", cf.liquidityPolicy, "err", err)
			return false
		}
	}
	return validateCourtRequiredFlags(cf, logger) && validateCourtExtras(cf, logger)
}

func parseCourtLiquidityPolicyStr(raw string) (spec.LiquidityPolicy, error) {
	switch spec.LiquidityPolicy(strings.TrimSpace(raw)) {
	case spec.LiquidityAuto, spec.LiquidityVolumeCap, spec.LiquidityETFLP:
		return spec.LiquidityPolicy(strings.TrimSpace(raw)), nil
	default:
		return "", fmt.Errorf("invalid liquidity policy %q", raw)
	}
}

func validateCourtRequiredFlags(cf courtFlags, logger *slog.Logger) bool {
	track, _ := parseCourtTrack(cf.trackName)
	if len(cf.initialCapitals) == 0 || strings.TrimSpace(cf.reportingCurrency) == "" {
		logger.Error("required flags: --initial-capital, --reporting-currency")
		return false
	}
	if strings.TrimSpace(cf.devManifest) == "" {
		logger.Error("required flag: --dev-manifest")
		return false
	}
	if track == court.TrackBetaAudit {
		if cf.unlockHoldout {
			logger.Error("--unlock-holdout is forbidden on --track=beta_audit")
			return false
		}
		if cf.scratchLogSet && strings.TrimSpace(cf.hypothesisID) == "" {
			logger.Error("required flag when recording a scratch trial: --hypothesis")
			return false
		}
		return true
	}
	hasPrereg := strings.TrimSpace(cf.preregPath) != ""
	hasPreregSHA := strings.TrimSpace(cf.preregSHA256) != ""
	if strings.TrimSpace(cf.hypothesisID) == "" || (!hasPrereg && (!cf.scratchLogSet || !hasPreregSHA)) {
		logger.Error("required flags for alpha: --hypothesis, --prereg (or --prereg-sha256 with --scratch-trial-log)")
		return false
	}
	return true
}

func validateCourtExtras(cf courtFlags, logger *slog.Logger) bool {
	if cf.scratchLogSet && cf.unlockHoldout {
		logger.Error("--unlock-holdout cannot run with --scratch-trial-log")
		return false
	}
	if cf.unlockHoldout && strings.TrimSpace(cf.holdoutManifest) == "" {
		logger.Error("--holdout-manifest is required when --unlock-holdout is set")
		return false
	}
	if strings.TrimSpace(cf.holdoutManifest) == "" && (strings.TrimSpace(cf.holdoutStart) != "" || strings.TrimSpace(cf.holdoutEnd) != "") {
		logger.Error("--holdout-start and --holdout-end require --holdout-manifest")
		return false
	}
	if !validDevReportFlags(cf) {
		logger.Error("--dev-report-out and --family-trials (>= 1) must be set together")
		return false
	}
	if cf.reportHTMLSet && cf.reportHTMLOut == "" {
		logger.Error("--report-html path must be non-empty")
		return false
	}
	if cf.maxPartBps < 0 || cf.maxPartBps > fixed.BpsDenom {
		logger.Error("invalid --max-participation-bps", "value", cf.maxPartBps)
		return false
	}
	iv := spec.ReturnInterval(strings.TrimSpace(cf.evalReturnInterval))
	if iv != spec.ReturnInterval1D && iv != spec.ReturnInterval1H {
		logger.Error("invalid --eval-return-interval", "value", cf.evalReturnInterval)
		return false
	}
	return true
}
