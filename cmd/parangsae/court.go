package main

import (
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const buyReserveHeadroomBps int64 = 100

func resolveBarMarket(bar pit.MarketBar) instrument.Market {
	if bar.Market != 0 {
		return bar.Market
	}
	return instrument.MarketKRXKOSPI
}

func sizeFiveSlotEntry(remCashTicks int64, rawClose fixed.Price) (fixed.Qty, int64, bool) {
	if remCashTicks <= 0 || rawClose.IsZero() {
		return fixed.Qty{}, 0, false
	}
	unitCostTicks, err := fixed.MulDivCeil(rawClose.Ticks(), fixed.BpsDenom+buyReserveHeadroomBps, fixed.BpsDenom)
	if err != nil || unitCostTicks <= 0 {
		return fixed.Qty{}, 0, false
	}
	shares := (remCashTicks / 5) / unitCostTicks
	if shares <= 0 {
		return fixed.Qty{}, 0, false
	}
	qty, err := fixed.QtyFromInt(shares)
	if err != nil {
		return fixed.Qty{}, 0, false
	}
	reservedTicks, err := fixed.CheckedMul(shares, unitCostTicks)
	if err != nil || reservedTicks <= 0 || reservedTicks > remCashTicks {
		return fixed.Qty{}, 0, false
	}
	return qty, reservedTicks, true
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
	familyTrials    int
	initialKRW      int64
	idleRateBps     int64
}

func parseCourtTrack(raw string) (court.Track, error) {
	switch strings.TrimSpace(raw) {
	case "", "alpha":
		return court.TrackAlpha, nil
	case "beta_audit":
		return court.TrackBetaAudit, nil
	default:
		return "", fmt.Errorf("%w: %q", court.ErrInvalidTrack, raw)
	}
}

func resolveCourtLiquidityPolicy(raw string, mkt instrument.Market) (instrument.LiquidityPolicy, error) {
	if s := strings.TrimSpace(raw); s == "" || s == "auto" {
		return instrument.DefaultLiquidityPolicy(mkt), nil
	}
	return instrument.ParseLiquidityPolicy(raw)
}

func defaultCostScheduleForMarket(mkt instrument.Market) instrument.CostSchedule {
	switch mkt {
	case instrument.MarketUS:
		return instrument.CostSchedule{Explicit: true, Market: instrument.MarketUS, BuyFeeBps: fixed.NewBps(1), SellFeeBps: fixed.NewBps(1), SlippageBps: fixed.NewBps(5)}
	case instrument.MarketCryptoSpot:
		return instrument.DefaultCryptoSpotSchedule()
	case instrument.MarketCryptoPerp:
		return instrument.DefaultCryptoPerpSchedule()
	default:
		return instrument.DefaultKRXSchedule(mkt)
	}
}

func parseCourtFlags(args []string) (courtFlags, error) {
	fs := flag.NewFlagSet("court", flag.ContinueOnError)
	var cf courtFlags
	fs.StringVar(&cf.strategyName, "strategy", "tender", courtStrategyUsage())
	fs.StringVar(&cf.marketName, "market", "KRX_KOSPI", "default cost market: KRX_KOSPI | KRX_KOSDAQ | KRX_ETF | US | CRYPTO_SPOT | CRYPTO_PERP")
	fs.StringVar(&cf.trackName, "track", "alpha", "evaluation track: alpha | beta_audit")
	fs.StringVar(&cf.liquidityPolicy, "liquidity-policy", "auto", "liquidity policy: auto | volume_cap | etf_lp")
	fs.StringVar(&cf.benchmarkSymbol, "benchmark", "", "optional benchmark symbol in --stream for beta_audit")
	fs.Int64Var(&cf.maxPartBps, "max-participation-bps", 1000, "per-bar volume participation cap in bps [0..10000]; recorded in the receipt config")
	fs.StringVar(&cf.hypothesisID, "hypothesis", "", "unique hypothesis id")
	fs.StringVar(&cf.preregPath, "prereg", "", "path to frozen preregistration markdown; must live in <repo root>/research/prereg, whose trials.jsonl counts the run, unless --scratch-trial-log is set (exit 2)")
	fs.StringVar(&cf.streamPath, "stream", "", "path to dev bitemporal fact stream JSONL")
	fs.StringVar(&cf.holdoutPath, "holdout-stream", "", "optional sealed holdout stream JSONL")
	fs.BoolVar(&cf.unlockHoldout, "unlock-holdout", false, "single-shot holdout unlock")
	fs.StringVar(&cf.scratchLogPath, "scratch-trial-log", "", "record the run in this scratch log instead of the canonical <repo root>/research/prereg/trials.jsonl, for reproduction and benchmarks: --prereg may live anywhere, a pass is UNCOUNTED_PASS (exit 4), the receipt says canonical=false and never supports live; exits 2 with --unlock-holdout, or when the path is blank, padded with whitespace, inside a research/prereg directory or a hard link")
	fs.StringVar(&cf.receiptOut, "receipt-out", "", "optional path to save verdict JSON receipt")
	fs.StringVar(&cf.devReportOut, "dev-report-out", "", "optional path to save the dev run's daily equity, realized volatility and drawdown, and DSR at --family-trials; requires --family-trials")
	fs.IntVar(&cf.familyTrials, "family-trials", 0, "preregistered trial count of the whole strategy family (>= 1), used only for the --dev-report-out DSR; the verdict keeps the trial log's M")
	fs.Int64Var(&cf.initialKRW, "initial-krw", 100_000_000, "initial cash in KRW")
	fs.Int64Var(&cf.idleRateBps, "idle-rate-bps", 300, "risk-free idle cash parking rate in bps")
	if err := fs.Parse(args); err != nil {
		return courtFlags{}, err
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "scratch-trial-log" {
			cf.scratchLogSet = true
		}
	})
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

type courtParsedInputs struct {
	factory   func() engine.Strategy
	mkt       instrument.Market
	track     court.Track
	liqPolicy instrument.LiquidityPolicy
	initCash  fixed.Cash
}

func resolveCourtInputs(cf courtFlags, logger *slog.Logger) (courtParsedInputs, bool) {
	factory, err := resolveStrategyFactory(cf.strategyName)
	if err != nil {
		logger.Error("unknown strategy", "strategy", cf.strategyName, "err", err)
		return courtParsedInputs{}, false
	}
	mkt, err := ParseMarket(cf.marketName)
	if err != nil {
		logger.Error("invalid market", "market", cf.marketName, "err", err)
		return courtParsedInputs{}, false
	}
	track, err := parseCourtTrack(cf.trackName)
	if err != nil {
		logger.Error("invalid track", "track", cf.trackName, "err", err)
		return courtParsedInputs{}, false
	}
	liqPolicy, err := resolveCourtLiquidityPolicy(cf.liquidityPolicy, mkt)
	if err != nil {
		logger.Error("invalid liquidity-policy", "liquidity_policy", cf.liquidityPolicy, "err", err)
		return courtParsedInputs{}, false
	}
	initCash, err := fixed.CashFromInt(cf.initialKRW)
	if err != nil {
		logger.Error("invalid initial-krw", "err", err)
		return courtParsedInputs{}, false
	}
	return courtParsedInputs{
		factory: factory, mkt: mkt, track: track, liqPolicy: liqPolicy, initCash: initCash,
	}, true
}

func buildCourtRequest(cf courtFlags, trialLog court.TrialLog, logger *slog.Logger) (court.TrialRequest, int) {
	in, ok := resolveCourtInputs(cf, logger)
	if !ok {
		return court.TrialRequest{}, 2
	}
	preregHash := ""
	if strings.TrimSpace(cf.preregPath) != "" {
		var err error
		preregHash, err = forward.SHA256File(cf.preregPath)
		if err != nil {
			logger.Error("hash prereg failed", "err", err)
			return court.TrialRequest{}, 1
		}
	}
	streams, err := loadCourtStreams(cf, logger)
	if err != nil {
		logger.Error("load stream failed", "err", err)
		return court.TrialRequest{}, 1
	}
	if err := refuseEventSelectedUniverse(cf.strategyName, streams); err != nil {
		logger.Error("strategy refused for these streams; no trial recorded", "strategy", cf.strategyName, "err", err)
		return court.TrialRequest{}, 2
	}
	hyp := strings.TrimSpace(cf.hypothesisID)
	if hyp == "" && in.track == court.TrackBetaAudit {
		hyp = cf.strategyName
	}
	return court.TrialRequest{
		HypothesisID: hyp, PreregSHA256: preregHash,
		DataSHA256: streams.devSHA, HoldoutSHA256: streams.holdoutSHA,
		TrialLog: trialLog, Stream: streams.dev, StrategyFactory: in.factory,
		UnlockHoldout: cf.unlockHoldout, HoldoutStream: streams.holdout,
		Track: in.track, BenchmarkSymbol: strings.TrimSpace(cf.benchmarkSymbol),
		Config: engine.RunConfig{
			Mode: execution.ModeBacktest, InitialCash: in.initCash,
			Costs: defaultCostScheduleForMarket(in.mkt), IdleCashRateBps: fixed.NewBps(cf.idleRateBps),
			LiquidityPolicy: in.liqPolicy, FillDelayBars: 1,
			MaxParticipationBps: fixed.NewBps(cf.maxPartBps), HoldoutStart: timeline.MakeDate(2025, time.January, 1),
		},
	}, 0
}

func runCourt(args []string) int {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	cf, err := parseCourtFlags(args)
	if err != nil {
		return 2
	}
	if !validateCourtFlags(cf, logger) {
		return 2
	}
	trialLog, ok := resolveCourtTrialLog(cf, logger)
	if !ok {
		return 2
	}
	req, code := buildCourtRequest(cf, trialLog, logger)
	if code != 0 {
		return code
	}
	verdict, err := court.Judge(req)
	if err != nil {
		logger.Error("court judge failed", "err", err)
		return 1
	}
	fmt.Print(court.FormatVerdict(verdict))
	if err := writeCourtOutputs(cf, verdict); err != nil {
		logger.Error("write court outputs failed", "err", err)
		return 1
	}
	return courtExitCode(verdict.Status)
}

func courtExitCode(s court.Status) int {
	switch s {
	case court.StatusProvenValid, court.StatusAuditPass:
		return 0
	case court.StatusDevPass:
		return 3
	case court.StatusUncountedPass:
		return 4
	default:
		return 1
	}
}
