package main

import (
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"parangsae/internal/court"
	"parangsae/internal/engine"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/forward"
	"parangsae/internal/instrument"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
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
	strategyName  string
	marketName    string
	maxPartBps    int64
	hypothesisID  string
	preregPath    string
	streamPath    string
	holdoutPath   string
	unlockHoldout bool
	trialLogPath  string
	trialLogSet   bool
	receiptOut    string
	devReportOut  string
	familyTrials  int
	initialKRW    int64
	idleRateBps   int64
}

func parseCourtFlags(args []string) (courtFlags, error) {
	fs := flag.NewFlagSet("court", flag.ContinueOnError)
	var cf courtFlags
	fs.StringVar(&cf.strategyName, "strategy", "tender", courtStrategyUsage())
	fs.StringVar(&cf.marketName, "market", "KRX_KOSPI", "default cost market: KRX_KOSPI | KRX_KOSDAQ | KRX_ETF | US")
	fs.Int64Var(&cf.maxPartBps, "max-participation-bps", 1000, "per-bar volume participation cap in bps [0..10000]; recorded in the receipt config")
	fs.StringVar(&cf.hypothesisID, "hypothesis", "", "unique hypothesis id")
	fs.StringVar(&cf.preregPath, "prereg", "", "path to frozen preregistration markdown")
	fs.StringVar(&cf.streamPath, "stream", "", "path to dev bitemporal fact stream JSONL")
	fs.StringVar(&cf.holdoutPath, "holdout-stream", "", "optional sealed holdout stream JSONL")
	fs.BoolVar(&cf.unlockHoldout, "unlock-holdout", false, "single-shot holdout unlock")
	fs.StringVar(&cf.trialLogPath, "trial-log", "", "hash-chained trial log; must resolve to the canonical trials.jsonl beside --prereg, any other path exits 2 (M and the holdout seal are counted per canonical log)")
	fs.StringVar(&cf.receiptOut, "receipt-out", "", "optional path to save verdict JSON receipt")
	fs.StringVar(&cf.devReportOut, "dev-report-out", "", "optional path to save the dev run's daily equity, realized volatility and drawdown, and DSR at --family-trials; requires --family-trials")
	fs.IntVar(&cf.familyTrials, "family-trials", 0, "preregistered trial count of the whole strategy family (>= 1), used only for the --dev-report-out DSR; the verdict keeps the trial log's M")
	fs.Int64Var(&cf.initialKRW, "initial-krw", 100_000_000, "initial cash in KRW")
	fs.Int64Var(&cf.idleRateBps, "idle-rate-bps", 300, "risk-free idle cash parking rate in bps")
	if err := fs.Parse(args); err != nil {
		return courtFlags{}, err
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "trial-log" {
			cf.trialLogSet = true
		}
	})
	return cf, nil
}

func validateCourtFlags(cf courtFlags, logger *slog.Logger) bool {
	if strings.TrimSpace(cf.hypothesisID) == "" || strings.TrimSpace(cf.preregPath) == "" || strings.TrimSpace(cf.streamPath) == "" {
		logger.Error("required flags: --hypothesis, --prereg, --stream")
		return false
	}
	if cf.trialLogSet && strings.TrimSpace(cf.trialLogPath) == "" {
		logger.Error("--trial-log must be non-empty")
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

func buildCourtRequest(cf courtFlags, canonicalLog string, logger *slog.Logger) (court.TrialRequest, int) {
	factory, err := resolveStrategyFactory(cf.strategyName)
	if err != nil {
		logger.Error("unknown strategy", "strategy", cf.strategyName, "err", err)
		return court.TrialRequest{}, 2
	}
	mkt, err := ParseMarket(cf.marketName)
	if err != nil {
		logger.Error("invalid market", "market", cf.marketName, "err", err)
		return court.TrialRequest{}, 2
	}
	initCash, err := fixed.CashFromInt(cf.initialKRW)
	if err != nil {
		logger.Error("invalid initial-krw", "err", err)
		return court.TrialRequest{}, 2
	}
	preregHash, err := forward.SHA256File(cf.preregPath)
	if err != nil {
		logger.Error("hash prereg failed", "err", err)
		return court.TrialRequest{}, 1
	}
	devStream, dataHash, err := LoadStreamJSONL(cf.streamPath)
	if err != nil {
		logger.Error("load stream failed", "err", err)
		return court.TrialRequest{}, 1
	}
	var hs *timeline.Stream
	var holdoutHash string
	if strings.TrimSpace(cf.holdoutPath) != "" {
		hs, holdoutHash, err = LoadStreamJSONL(cf.holdoutPath)
		if err != nil {
			logger.Error("load holdout stream failed", "err", err)
			return court.TrialRequest{}, 1
		}
	}
	return court.TrialRequest{
		HypothesisID:      cf.hypothesisID,
		PreregSHA256:      preregHash,
		DataSHA256:        dataHash,
		HoldoutSHA256:     holdoutHash,
		TrialLogPath:      canonicalLog,
		TrialLogCanonical: true,
		Stream:            devStream,
		StrategyFactory:   factory,
		UnlockHoldout:     cf.unlockHoldout,
		HoldoutStream:     hs,
		Config: engine.RunConfig{
			Mode:                execution.ModeBacktest,
			InitialCash:         initCash,
			Costs:               instrument.DefaultKRXSchedule(mkt),
			IdleCashRateBps:     fixed.NewBps(cf.idleRateBps),
			FillDelayBars:       1,
			MaxParticipationBps: fixed.NewBps(cf.maxPartBps),
			HoldoutStart:        timeline.MakeDate(2025, time.January, 1),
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
	canonicalLog, ok := resolveCourtTrialLog(cf, logger)
	if !ok {
		return 2
	}
	req, code := buildCourtRequest(cf, canonicalLog, logger)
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
	case court.StatusProvenValid:
		return 0
	case court.StatusDevPass:
		return 3
	default:
		return 1
	}
}
