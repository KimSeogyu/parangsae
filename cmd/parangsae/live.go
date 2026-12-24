package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/sim"
	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/secrets"
)

type liveStrategyConfig struct {
	name           string
	parser         event.Parser
	detailTypes    []string
	adapterFactory func() engine.Strategy
	universe       []liveUniverseMember
}

type validatedLiveConfig struct {
	cashTol  fixed.Cash
	flags    execution.LiveSafetyFlags
	strategy liveStrategyConfig
}

func resolveLiveStrategyConfig(opt liveCLIOptions, logger *slog.Logger) (liveStrategyConfig, bool) {
	stratName, parser, err := resolveLiveStrategy(opt.strategyFlag)
	if err == nil {
		return resolveDisclosureStrategyConfig(opt, logger, stratName, parser)
	}
	name, factory, adapterErr := resolveLiveAdapterStrategy(opt.strategyFlag)
	if adapterErr != nil {
		logger.Error("invalid --strategy", "strategy", opt.strategyFlag, "err", adapterErr)
		return liveStrategyConfig{}, false
	}
	if opt.detailTySet {
		logger.Error("--detail-ty applies only to disclosure strategies", "strategy", name)
		return liveStrategyConfig{}, false
	}
	universe, err := parseLiveUniverse(opt.universe)
	if err != nil {
		logger.Error("invalid --universe", "err", err)
		return liveStrategyConfig{}, false
	}
	if err := requirePinnedLiveUniverse(factory(), universe); err != nil {
		logger.Error("invalid --universe", "strategy", name, "err", err)
		return liveStrategyConfig{}, false
	}
	return liveStrategyConfig{name: name, adapterFactory: factory, universe: universe}, true
}

func resolveDisclosureStrategyConfig(opt liveCLIOptions, logger *slog.Logger, stratName string, parser event.Parser) (liveStrategyConfig, bool) {
	if opt.universeSet {
		logger.Error("--universe applies only to bar strategies", "strategy", stratName)
		return liveStrategyConfig{}, false
	}
	detailTypes, ok := liveStrategyDetailTypes(stratName)
	if !ok {
		logger.Error("no default OpenDART detail type for --strategy", "strategy", stratName)
		return liveStrategyConfig{}, false
	}
	if opt.detailTySet {
		detailTypes = parseDetailTypes(opt.detailTy)
	}
	return liveStrategyConfig{name: stratName, parser: parser, detailTypes: detailTypes}, true
}

func validateLiveCLIOptions(opt liveCLIOptions, logger *slog.Logger) (validatedLiveConfig, bool) {
	if err := validateSimOptions(opt); err != nil {
		logger.Error("invalid flags for --mode", "mode", opt.mode.String(), "err", err)
		return validatedLiveConfig{}, false
	}
	cashTol, ok := validateLiveTimingAndPaths(opt, logger)
	if !ok {
		return validatedLiveConfig{}, false
	}
	strat, ok := resolveLiveStrategyConfig(opt, logger)
	if !ok {
		return validatedLiveConfig{}, false
	}
	receiptPtr, ok := verifyLiveReceipt(opt, strat, logger)
	if !ok {
		return validatedLiveConfig{}, false
	}
	maxOrd, err := fixed.NotionalFromInt(opt.maxOrderKRW)
	if err != nil {
		logger.Error("invalid --max-order-krw", "err", err)
		return validatedLiveConfig{}, false
	}
	maxLoss, err := fixed.NotionalFromInt(opt.maxDailyLossKRW)
	if err != nil {
		logger.Error("invalid --max-daily-loss-krw", "err", err)
		return validatedLiveConfig{}, false
	}
	flags := execution.LiveSafetyFlags{
		Mode: opt.mode.exec, ConfirmLive: opt.confirmLive, MaxOrderKRW: maxOrd, MaxDailyLossKRW: maxLoss,
		StrategyName: strat.name, Receipt: receiptPtr, AllowUnverified: opt.allowUnverified,
	}
	if err := flags.Validate(); err != nil {
		logger.Error("live safety flags rejected", "err", err)
		return validatedLiveConfig{}, false
	}
	return validatedLiveConfig{cashTol: cashTol, flags: flags, strategy: strat}, true
}

func liveRunOf(strategyFlag string, strat liveStrategyConfig) (execution.LiveRun, error) {
	factory, err := resolveStrategyFactory(strings.TrimSpace(strategyFlag))
	if err != nil {
		return execution.LiveRun{}, err
	}
	symbols := make([]string, len(strat.universe))
	for i, m := range strat.universe {
		symbols[i] = instrument.SymbolOfKind(m.symbol, m.market)
	}
	return execution.LiveRun{
		StrategyParams:   court.StrategyParams(factory()),
		BarSymbols:       forward.CanonicalSymbols(symbols),
		SelectsByFilings: strat.adapterFactory == nil,
	}, nil
}

func verifyLiveReceipt(opt liveCLIOptions, strat liveStrategyConfig, logger *slog.Logger) (*execution.VerifiedReceipt, bool) {
	if opt.provenReceipt == "" {
		if opt.trialLog != "" {
			logger.Error("--trial-log applies only with --proven-receipt")
			return nil, false
		}
		return nil, true
	}
	if strings.TrimSpace(opt.trialLog) == "" {
		logger.Error("--proven-receipt requires --trial-log naming the canonical <repo root>/research/prereg/trials.jsonl")
		return nil, false
	}
	rec, err := court.VerifyProvenReceipt(opt.provenReceipt, opt.trialLog, strat.name)
	if err != nil {
		logger.Error("verify --proven-receipt failed", "err", err)
		return nil, false
	}
	liveRun, err := liveRunOf(opt.strategyFlag, strat)
	if err != nil {
		logger.Error("invalid --strategy", "strategy", opt.strategyFlag, "err", err)
		return nil, false
	}
	if err := rec.VerifyLiveRun(liveRun); err != nil {
		logger.Error("--proven-receipt does not cover this live run", "strategy", strat.name, "err", err)
		return nil, false
	}
	return &rec, true
}

func runLiveLoop(ctx context.Context, s *liveSession, runner *liveRunner) int {
	firstErr := runner.pollOnce(ctx, s.now())
	if s.opt.once {
		resBytes, _ := json.Marshal(runner.guard.Residuals())
		runner.logger.Info("single cycle complete", "residuals", string(resBytes), "halted", runner.guard.IsHalted())
		if firstErr != nil || runner.guard.IsHalted() {
			return 1
		}
		return 0
	}
	if ctx.Err() != nil {
		runner.logger.Info("graceful shutdown complete", "mode", s.opt.mode.String())
		return 0
	}
	ticker := time.NewTicker(s.opt.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			runner.logger.Info("graceful shutdown complete", "mode", s.opt.mode.String())
			return 0
		case <-ticker.C:
			if err := runner.pollOnce(ctx, s.now()); errors.Is(err, sim.ErrCorporateAction) {
				return 1
			}
		}
	}
}

type liveEnv struct {
	loadSecrets func() *secrets.Store
	stdout      io.Writer
	now         func() time.Time
	windows     func(time.Time) liveSessionWindows
}

func commandLiveEnv() liveEnv {
	return liveEnv{loadSecrets: secrets.Load, stdout: os.Stdout, now: time.Now, windows: krxRegularSessionWindows}
}

func runLive(args []string) int {
	return runLiveWithEnv(args, commandLiveEnv())
}

func runLiveWithEnv(args []string, env liveEnv) int {
	logger := slog.New(slog.NewJSONHandler(env.stdout, nil))
	opt, err := parseLiveFlags(args)
	if err != nil {
		return flagExitCode(err)
	}
	cfg, ok := validateLiveCLIOptions(opt, logger)
	if !ok {
		return 2
	}
	if opt.mode.venue == liveVenueSim {
		logger = logger.With("simulated", true)
	}
	if code := preflightLiveState(opt, logger); code != 0 {
		return code
	}
	wal, code := openLiveWAL(opt, logger)
	if code != 0 {
		return code
	}
	defer func() { _ = wal.Close() }()
	sess := &liveSession{opt: opt, cfg: cfg, wal: wal, logger: logger, liveEnv: env}
	defer sess.releaseVenue()
	if code := sess.initExecutor(); code != 0 {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	startupCtx, cancel := context.WithTimeout(ctx, opt.pollTimeout)
	defer cancel()
	runner, code := sess.startRunner(startupCtx)
	if code != 0 {
		return code
	}
	return runLiveLoop(ctx, sess, runner)
}
