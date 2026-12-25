package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/report"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
)

type compareFlags struct {
	strategiesRaw      string
	devManifest        string
	assetClass         string
	specDir            string
	specDirSet         bool
	trackName          string
	preregPath         string
	scratchLogPath     string
	scratchLogSet      bool
	evalReturnInterval string
	liquidityPolicy    string
	maxPartBps         int64
	benchmarkSymbol    string
	initialCapitals    stringSliceFlag
	realmMaps          stringSliceFlag
	reportingCurrency  string
	reportHTMLOut      string
	reportHTMLSet      bool
}

func parseCompareFlags(args []string) (compareFlags, error) {
	fs := flag.NewFlagSet("compare", flag.ContinueOnError)
	var f compareFlags
	fs.StringVar(&f.strategiesRaw, "strategies", "", "comma-separated strategy keys to compare in UNCOUNTED mode")
	fs.StringVar(&f.devManifest, "dev-manifest", "", "path to dev dataset manifest.json")
	fs.StringVar(&f.assetClass, "asset-class", "", "required asset class")
	fs.StringVar(&f.specDir, "spec-dir", "spec/markets", "market specification directory")
	fs.StringVar(&f.trackName, "track", "beta_audit", "evaluation track: beta_audit | alpha")
	fs.StringVar(&f.preregPath, "prereg", "", "optional preregistration markdown path")
	fs.StringVar(&f.scratchLogPath, "scratch-trial-log", "", "optional non-canonical scratch trial log path")
	fs.StringVar(&f.evalReturnInterval, "eval-return-interval", "1d", "evaluation return interval: 1d | 1h")
	fs.StringVar(&f.liquidityPolicy, "liquidity-policy", "auto", "liquidity policy: auto | volume_cap | etf_lp")
	fs.Int64Var(&f.maxPartBps, "max-participation-bps", 1000, "per-bar volume participation cap in bps [0..10000]")
	fs.StringVar(&f.benchmarkSymbol, "benchmark", "", "optional benchmark instrument id")
	fs.Var(&f.initialCapitals, "initial-capital", "repeatable <venue>:<account>:<asset>:<amount> or single-venue shorthand <asset>:<amount>")
	fs.Var(&f.realmMaps, "realm-map", "repeatable <instrument_id>=<venue>:<account>")
	fs.StringVar(&f.reportingCurrency, "reporting-currency", "", "required reporting currency asset ID")
	fs.StringVar(&f.reportHTMLOut, "report-html", "", "optional output path for offline HTML comparison tearsheet")
	if err := parseFlagsOnly(fs, args); err != nil {
		return compareFlags{}, err
	}
	fs.Visit(func(set *flag.Flag) {
		switch set.Name {
		case "scratch-trial-log":
			f.scratchLogSet = true
		case "report-html":
			f.reportHTMLSet = true
		case "spec-dir":
			f.specDirSet = true
		}
	})
	f.reportHTMLOut = strings.TrimSpace(f.reportHTMLOut)
	return f, nil
}

func splitStrategyNames(raw string) []string {
	parts := strings.Split(raw, ",")
	seen := make(map[string]bool, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if name := strings.TrimSpace(p); name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

func validateCompareFlags(f compareFlags, logger *slog.Logger) ([]string, bool) {
	strats := splitStrategyNames(f.strategiesRaw)
	if len(strats) == 0 || strings.TrimSpace(f.devManifest) == "" || len(f.initialCapitals) == 0 || strings.TrimSpace(f.reportingCurrency) == "" {
		logger.Error("required flags: --strategies, --dev-manifest, --initial-capital, --reporting-currency")
		return nil, false
	}
	if !spec.AssetClass(strings.TrimSpace(f.assetClass)).Valid() {
		logger.Error("invalid or missing --asset-class", "asset_class", f.assetClass)
		return nil, false
	}
	if f.maxPartBps < 0 || f.maxPartBps > fixed.BpsDenom {
		logger.Error("invalid --max-participation-bps", "value", f.maxPartBps)
		return nil, false
	}
	if _, err := parseCourtTrack(f.trackName); err != nil {
		logger.Error("invalid --track", "err", err)
		return nil, false
	}
	if lp := strings.TrimSpace(f.liquidityPolicy); lp != "" && lp != "auto" {
		if _, err := parseCourtLiquidityPolicyStr(lp); err != nil {
			logger.Error("invalid --liquidity-policy", "err", err)
			return nil, false
		}
	}
	iv := spec.ReturnInterval(strings.TrimSpace(f.evalReturnInterval))
	if iv != spec.ReturnInterval1D && iv != spec.ReturnInterval1H {
		logger.Error("invalid --eval-return-interval", "value", f.evalReturnInterval)
		return nil, false
	}
	return strats, true
}

func buildCompareCandidates(strats []string, devMeta forward.ManifestMeta) ([]report.CompareCandidate, error) {
	cands := make([]report.CompareCandidate, 0, len(strats))
	for _, name := range strats {
		desc, ok := lookupStrategyByCLIKey(name)
		if !ok {
			return nil, fmt.Errorf("unknown strategy %q", name)
		}
		if err := refuseUnsuitableManifest(desc, devMeta, nil); err != nil {
			return nil, err
		}
		var prov spec.AssetSpecProvider
		if desc.AssetSpecProvider != nil {
			var err error
			if prov, err = desc.AssetSpecProvider(); err != nil {
				return nil, err
			}
		}
		codeSHA, _ := strategyCodeSHA256(desc.StrategyID)
		cands = append(cands, report.CompareCandidate{
			CLIKey: desc.CLIKey, StrategyID: desc.StrategyID, SelectsByFilings: desc.SelectsByFilings,
			StrategyFactory: desc.Factory, ValidateManifest: desc.ValidateManifest,
			ValidateDevStream: desc.ValidateDevStream, AssetSpecProvider: prov, StrategyCodeSHA256: codeSHA,
		})
	}
	return cands, nil
}

func runCompare(args []string) int {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	cf, err := parseCompareFlags(args)
	if err != nil {
		return flagExitCode(err)
	}
	strats, ok := validateCompareFlags(cf, logger)
	if !ok {
		return 2
	}
	fac := parquet.NewFactIteratorFactory()
	defer func() { _ = fac.Close() }()
	req, code := buildCompareRequest(cf, strats, fac, logger)
	if code != 0 {
		return code
	}
	rep, err := report.RunCompare(context.Background(), req)
	if err != nil {
		logger.Error("compare failed", "err", err)
		if !isCourtRuntimeErr(err) {
			return 2
		}
		return 1
	}
	fmt.Print(report.FormatCompareTable(rep))
	if cf.reportHTMLOut != "" {
		if err := report.WriteCompareHTMLFile(cf.reportHTMLOut, rep); err != nil {
			logger.Error("write compare report html failed", "err", err)
			return 1
		}
	}
	return 0
}

func validateComparePaths(cf compareFlags, logger *slog.Logger) (court.TrialLog, bool) {
	var scratch court.TrialLog
	if cf.scratchLogSet {
		var err error
		scratch, err = court.ScratchTrialLog(cf.scratchLogPath)
		if err != nil {
			logger.Error("invalid --scratch-trial-log", "err", err)
			return court.TrialLog{}, false
		}
	}
	if cf.reportHTMLSet && cf.reportHTMLOut == "" {
		logger.Error("--report-html path must be non-empty")
		return court.TrialLog{}, false
	}
	outputs := []court.FlagPath{{Flag: "--report-html", Path: cf.reportHTMLOut}}
	inputs := []court.FlagPath{{Flag: "--dev-manifest", Path: cf.devManifest}, {Flag: "--prereg", Path: cf.preregPath}}
	if err := court.VerifyOutputPaths(scratch, outputs, inputs); err != nil {
		logger.Error("output path refused; nothing was read or recorded", "err", err)
		return court.TrialLog{}, false
	}
	if cf.reportHTMLOut != "" {
		if err := report.VerifyWritablePath(cf.reportHTMLOut); err != nil {
			logger.Error("--report-html cannot be written", "err", err)
			return court.TrialLog{}, false
		}
	}
	return scratch, true
}

func buildCompareRequest(cf compareFlags, strats []string, fac forward.FactIteratorFactory, logger *slog.Logger) (report.CompareRequest, int) {
	scratch, ok := validateComparePaths(cf, logger)
	if !ok {
		return report.CompareRequest{}, 2
	}
	reg, err := loadCLIRegistry(cf.specDir, cf.specDirSet)
	if err != nil {
		logger.Error("load --spec-dir failed", "err", err)
		return report.CompareRequest{}, 2
	}
	devMeta, err := fac.InspectManifest(cf.devManifest)
	if err != nil {
		logger.Error("inspect --dev-manifest failed", "err", err)
		return report.CompareRequest{}, 1
	}
	parsedRealms, err := parseCapitalAndRealms(cf.initialCapitals, cf.realmMaps, devMeta)
	if err != nil {
		logger.Error("invalid capital/realm flags", "err", err)
		return report.CompareRequest{}, 2
	}
	var benchID spec.InstrumentID
	if strings.TrimSpace(cf.benchmarkSymbol) != "" {
		if benchID, err = spec.ParseInstrumentID(cf.benchmarkSymbol); err != nil {
			logger.Error("invalid --benchmark", "err", err)
			return report.CompareRequest{}, 2
		}
	}
	cands, err := buildCompareCandidates(strats, devMeta)
	if err != nil {
		logger.Error("invalid comparison strategy", "err", err)
		return report.CompareRequest{}, 2
	}
	track, _ := parseCourtTrack(cf.trackName)
	lp, _ := parseCourtLiquidityPolicyStr(cf.liquidityPolicy)
	return report.CompareRequest{
		Track: track, AssetClass: spec.AssetClass(strings.TrimSpace(cf.assetClass)), Registry: reg, FactFactory: fac,
		DevManifestPath: cf.devManifest, DefaultRealm: parsedRealms.defaultRealm, InstrumentRealms: parsedRealms.instrumentRealms, InitialCapital: parsedRealms.initialCapital,
		ReportingCurrency: spec.AssetID(strings.TrimSpace(cf.reportingCurrency)), EvalReturnInterval: spec.ReturnInterval(strings.TrimSpace(cf.evalReturnInterval)),
		LiquidityPolicy: lp, MaxParticipationBps: fixed.MustBps(cf.maxPartBps), BenchmarkID: benchID,
		PreregPath: cf.preregPath, TrialLog: scratch, Candidates: cands,
	}, 0
}
