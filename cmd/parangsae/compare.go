package main

import (
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	pubcourt "github.com/KimSeogyu/parangsae/court"
	pubengine "github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/report"
)

type compareFlags struct {
	strategiesRaw   string
	marketName      string
	streamPath      string
	trackName       string
	liquidityPolicy string
	benchmarkSymbol string
	preregPath      string
	scratchLogPath  string
	scratchLogSet   bool
	reportHTMLOut   string
	reportHTMLSet   bool
	maxPartBps      int64
	initialKRW      int64
	idleRateBps     int64
}

func parseCompareFlags(args []string) (compareFlags, error) {
	fs := flag.NewFlagSet("compare", flag.ContinueOnError)
	var f compareFlags
	fs.StringVar(&f.strategiesRaw, "strategies", "", "comma-separated strategy keys to compare in UNCOUNTED mode")
	fs.StringVar(&f.marketName, "market", "KRX_KOSPI", "cost market: KRX_KOSPI | KRX_KOSDAQ | KRX_ETF | US | CRYPTO_SPOT | CRYPTO_PERP")
	fs.StringVar(&f.streamPath, "stream", "", "path to bitemporal fact stream JSONL")
	fs.StringVar(&f.trackName, "track", "beta_audit", "evaluation track: alpha | beta_audit")
	fs.StringVar(&f.liquidityPolicy, "liquidity-policy", "auto", "liquidity policy: auto | volume_cap | etf_lp; etf_lp has no fill size limit and is for beta_audit only; auto is etf_lp for KRX_ETF under beta_audit and volume_cap otherwise")
	fs.StringVar(&f.benchmarkSymbol, "benchmark", "", "optional benchmark symbol in --stream")
	fs.StringVar(&f.preregPath, "prereg", "", "optional preregistration markdown path for alpha metadata")
	fs.StringVar(&f.scratchLogPath, "scratch-trial-log", "", "optional non-canonical scratch trial log path")
	fs.StringVar(&f.reportHTMLOut, "report-html", "", "optional output path for offline HTML comparison tearsheet")
	fs.Int64Var(&f.maxPartBps, "max-participation-bps", 1000, "per-bar volume participation cap in bps [0..10000]")
	fs.Int64Var(&f.initialKRW, "initial-krw", 100_000_000, "initial cash in KRW")
	fs.Int64Var(&f.idleRateBps, "idle-rate-bps", 300, "risk-free idle cash rate in bps")
	if err := parseFlagsOnly(fs, args); err != nil {
		return compareFlags{}, err
	}
	fs.Visit(func(set *flag.Flag) {
		switch set.Name {
		case "scratch-trial-log":
			f.scratchLogSet = true
		case "report-html":
			f.reportHTMLSet = true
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
		name := strings.TrimSpace(p)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

func validateCompareFlags(f compareFlags, logger *slog.Logger) ([]string, bool) {
	strats := splitStrategyNames(f.strategiesRaw)
	if len(strats) == 0 || strings.TrimSpace(f.streamPath) == "" {
		logger.Error("required flags: --strategies, --stream")
		return nil, false
	}
	if f.maxPartBps < 0 || f.maxPartBps > fixed.BpsDenom {
		logger.Error("invalid --max-participation-bps", "value", f.maxPartBps)
		return nil, false
	}
	if _, err := parseCourtTrack(f.trackName); err != nil {
		logger.Error("invalid --track", "track", f.trackName, "err", err)
		return nil, false
	}
	if lp := strings.TrimSpace(f.liquidityPolicy); lp != "" && lp != "auto" {
		if _, err := instrument.ParseLiquidityPolicy(lp); err != nil {
			logger.Error("invalid --liquidity-policy", "liquidity_policy", f.liquidityPolicy, "err", err)
			return nil, false
		}
	}
	return strats, true
}

type compareCandidateSpec struct {
	strats    []string
	stream    *timeline.Stream
	dataSHA   string
	preregSHA string
	runCfg    engine.RunConfig
}

func buildCompareCandidates(spec compareCandidateSpec) ([]report.CompareCandidate, error) {
	cands := make([]report.CompareCandidate, 0, len(spec.strats))
	for _, name := range spec.strats {
		factory, err := resolveStrategyFactory(name)
		if err != nil {
			return nil, err
		}
		if err := refuseEventSelectedUniverse(name, courtStreams{dev: spec.stream}); err != nil {
			return nil, err
		}
		cands = append(cands, makeCompareCandidate(name, factory, spec))
	}
	return cands, nil
}

func makeCompareCandidate(name string, factory func() engine.Strategy, spec compareCandidateSpec) report.CompareCandidate {
	return report.CompareCandidate{
		Name: name,
		Evaluate: func(ctx report.CompareContext) (report.CompareOutcome, error) {
			var tLog court.TrialLog
			if ctx.ScratchTrialLogPath != "" {
				var err error
				tLog, err = court.ScratchTrialLog(ctx.ScratchTrialLogPath)
				if err != nil {
					return report.CompareOutcome{}, err
				}
			}
			intReq := court.TrialRequest{
				HypothesisID:      "compare_" + name,
				PreregSHA256:      spec.preregSHA,
				DataSHA256:        spec.dataSHA,
				CumulativeTrialsM: 1,
				TrialLog:          tLog,
				Stream:            ctx.Stream,
				StrategyFactory:   factory,
				UnlockHoldout:     false,
				Track:             ctx.Track,
				BenchmarkSymbol:   ctx.BenchmarkSymbol,
				Config:            spec.runCfg,
			}
			verdict, err := court.Judge(intReq)
			if err != nil {
				return report.CompareOutcome{}, err
			}
			devRun, err := court.DevRunOf(verdict)
			if err != nil {
				return report.CompareOutcome{}, err
			}
			return report.CompareOutcome{Verdict: verdict, RawResult: devRun}, nil
		},
	}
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
	req, code := buildCompareRequest(cf, strats, logger)
	if code != 0 {
		return code
	}
	rep, err := report.Compare(req)
	if err != nil {
		logger.Error("compare failed", "err", err)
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

func validateComparePaths(cf compareFlags, logger *slog.Logger) bool {
	var scratch court.TrialLog
	if cf.scratchLogSet {
		var err error
		scratch, err = court.ScratchTrialLog(cf.scratchLogPath)
		if err != nil {
			logger.Error("invalid --scratch-trial-log", "err", err)
			return false
		}
	}
	if cf.reportHTMLSet && cf.reportHTMLOut == "" {
		logger.Error("--report-html path must be non-empty")
		return false
	}
	outputs := []court.FlagPath{{Flag: "--report-html", Path: cf.reportHTMLOut}}
	inputs := []court.FlagPath{{Flag: "--stream", Path: cf.streamPath}, {Flag: "--prereg", Path: cf.preregPath}}
	if err := court.VerifyOutputPaths(scratch, outputs, inputs); err != nil {
		logger.Error("output path refused; nothing was read or recorded", "err", err)
		return false
	}
	return true
}

func buildCompareRequest(cf compareFlags, strats []string, logger *slog.Logger) (report.CompareRequest, int) {
	mkt, err := ParseMarket(cf.marketName)
	if err != nil {
		logger.Error("invalid --market", "err", err)
		return report.CompareRequest{}, 2
	}
	track, _ := parseCourtTrack(cf.trackName)
	liqPolicy, err := resolveCourtLiquidityPolicy(cf.liquidityPolicy, track, mkt)
	if err != nil {
		logger.Error("invalid --liquidity-policy", "liquidity_policy", cf.liquidityPolicy, "err", err)
		return report.CompareRequest{}, 2
	}
	initCash, err := fixed.CashFromInt(cf.initialKRW)
	if err != nil {
		logger.Error("invalid --initial-krw", "err", err)
		return report.CompareRequest{}, 2
	}
	if !validateComparePaths(cf, logger) {
		return report.CompareRequest{}, 2
	}
	stream, dataSHA, err := loadReportedStream(cf.streamPath, logger)
	if err != nil {
		logger.Error("load stream failed", "err", err)
		return report.CompareRequest{}, 1
	}
	preregSHA := ""
	if strings.TrimSpace(cf.preregPath) != "" {
		preregSHA, err = forward.SHA256File(cf.preregPath)
		if err != nil {
			logger.Error("hash prereg failed", "err", err)
			return report.CompareRequest{}, 1
		}
	}
	holdoutStart := timeline.MakeDate(2025, time.January, 1)
	runCfg := engine.RunConfig{
		Mode: execution.ModeBacktest, InitialCash: initCash, Costs: defaultCostScheduleForMarket(mkt),
		IdleCashRateBps: fixed.NewBps(cf.idleRateBps), LiquidityPolicy: liqPolicy,
		FillDelayBars: 1, MaxParticipationBps: fixed.NewBps(cf.maxPartBps), HoldoutStart: holdoutStart,
	}
	cands, err := buildCompareCandidates(compareCandidateSpec{
		strats: strats, stream: stream, dataSHA: dataSHA, preregSHA: preregSHA, runCfg: runCfg,
	})
	if err != nil {
		logger.Error("invalid comparison strategy", "err", err)
		return report.CompareRequest{}, 2
	}
	return report.CompareRequest{
		Stream: stream, Track: pubcourt.Track(track),
		BenchmarkSymbol: strings.TrimSpace(cf.benchmarkSymbol), ScratchTrialLogPath: strings.TrimSpace(cf.scratchLogPath),
		Config: pubengine.Config{
			InitialCash: initCash, Costs: runCfg.Costs, LiquidityPolicy: liqPolicy,
			IdleCashRateBps: fixed.NewBps(cf.idleRateBps), FillDelayBars: 1,
			MaxParticipationBps: fixed.NewBps(cf.maxPartBps), HoldoutStart: holdoutStart,
		},
		Candidates: cands,
	}, 0
}
