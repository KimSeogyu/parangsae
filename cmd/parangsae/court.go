package main

import (
	"errors"
	"fmt"
	"log/slog"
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

func resolveCourtLiquidityPolicy(raw string, track court.Track, mkt instrument.Market) (instrument.LiquidityPolicy, error) {
	if s := strings.TrimSpace(raw); s == "" || s == "auto" {
		if track == court.TrackBetaAudit && mkt == instrument.MarketKRXETF {
			return instrument.LiquidityETFLP, nil
		}
		return instrument.DefaultLiquidityPolicy(mkt), nil
	}
	policy, err := instrument.ParseLiquidityPolicy(raw)
	if err != nil {
		return policy, err
	}
	return policy, court.CheckLiquidityPolicy(track, policy)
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

type courtParsedInputs struct {
	factory   func() engine.Strategy
	mkt       instrument.Market
	track     court.Track
	liqPolicy instrument.LiquidityPolicy
	initCash  fixed.Cash
}

func courtHoldoutStart() timeline.Date {
	return timeline.MakeDate(2025, time.January, 1)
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
	liqPolicy, err := resolveCourtLiquidityPolicy(cf.liquidityPolicy, track, mkt)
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
	if err := refuseUnsuitableStreams(cf.strategyName, streams); err != nil {
		logger.Error("strategy refused for these streams; no trial recorded", "strategy", cf.strategyName, "err", err)
		return court.TrialRequest{}, 2
	}
	hyp := strings.TrimSpace(cf.hypothesisID)
	if hyp == "" && in.track == court.TrackBetaAudit {
		hyp = cf.strategyName
	}
	req := court.TrialRequest{
		HypothesisID: hyp, PreregSHA256: preregHash,
		DataSHA256: streams.devSHA, HoldoutSHA256: streams.holdoutSHA,
		TrialLog: trialLog, Stream: streams.dev, StrategyFactory: in.factory,
		UnlockHoldout: cf.unlockHoldout, HoldoutStream: streams.holdout,
		Track: in.track, BenchmarkSymbol: strings.TrimSpace(cf.benchmarkSymbol),
		SelectsByFilings: courtStrategyOf(cf.strategyName).selectsByFilings,
		Config: engine.RunConfig{
			Mode: execution.ModeBacktest, InitialCash: in.initCash,
			Costs: defaultCostScheduleForMarket(in.mkt), IdleCashRateBps: fixed.NewBps(cf.idleRateBps),
			LiquidityPolicy: in.liqPolicy, FillDelayBars: 1,
			MaxParticipationBps: fixed.NewBps(cf.maxPartBps), HoldoutStart: courtHoldoutStart(),
		},
	}
	if err := court.CheckSharedSymbol(req); err != nil {
		logger.Error("--holdout-stream refused; no trial recorded", "strategy", cf.strategyName, "err", err)
		return court.TrialRequest{}, 2
	}
	return req, 0
}

type judgedCourtRun struct {
	flags   courtFlags
	request court.TrialRequest
	verdict court.Verdict
}

func runCourt(args []string, logger *slog.Logger) (*judgedCourtRun, int) {
	cf, err := parseCourtFlags(args)
	if err != nil {
		return nil, flagExitCode(err)
	}
	if !validateCourtFlags(cf, logger) {
		return nil, 2
	}
	trialLog, ok := resolveCourtTrialLog(cf, logger)
	if !ok {
		return nil, 2
	}
	if err := verifyCourtOutputPaths(cf, trialLog); err != nil {
		logger.Error("output path refused; nothing was read or recorded", "err", err)
		return nil, 2
	}
	req, code := buildCourtRequest(cf, trialLog, logger)
	if code != 0 {
		return nil, code
	}
	verdict, err := court.Judge(req)
	if errors.Is(err, court.ErrRefusedBeforeTrial) {
		logger.Error("court refused the request", "err", err)
		return nil, 2
	}
	if err != nil {
		logger.Error("court judge failed", "err", err)
		return nil, 1
	}
	fmt.Print(court.FormatVerdict(verdict))
	if err := writeCourtOutputs(cf, verdict); err != nil {
		logger.Error("write court outputs failed", "err", err)
		return nil, 1
	}
	return &judgedCourtRun{flags: cf, request: req, verdict: verdict}, courtExitCode(verdict.Status)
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
