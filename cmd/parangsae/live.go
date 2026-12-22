package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"parangsae/internal/broker/kis"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/ledger"
	"parangsae/internal/secrets"
	"parangsae/internal/timeline"
)

type validatedLiveConfig struct {
	mode    execution.Mode
	cashTol fixed.Cash
	flags   execution.LiveSafetyFlags
}

type loadedLiveLedger struct {
	led            *ledger.Ledger
	state          *liveRuntimeState
	loadedExisting bool
}

func validateLiveCLIOptions(opt liveCLIOptions, logger *slog.Logger) (validatedLiveConfig, bool) {
	mode, ok := parseLiveMode(opt.modeStr)
	if !ok {
		logger.Error("invalid --mode", "mode", opt.modeStr)
		return validatedLiveConfig{}, false
	}
	cashTol, ok := validateLiveTimingAndPaths(opt, logger)
	if !ok {
		return validatedLiveConfig{}, false
	}
	stratName, _, err := resolveLiveStrategy(opt.strategyFlag)
	if err != nil {
		logger.Error("invalid --strategy", "strategy", opt.strategyFlag, "err", err)
		return validatedLiveConfig{}, false
	}
	var receiptPtr *execution.VerifiedReceipt
	if opt.provenReceipt != "" {
		rec, rErr := execution.VerifyProvenReceiptFile(opt.provenReceipt, stratName)
		if rErr != nil {
			logger.Error("verify --proven-receipt failed", "err", rErr)
			return validatedLiveConfig{}, false
		}
		receiptPtr = &rec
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
		Mode: mode, ConfirmLive: opt.confirmLive, MaxOrderKRW: maxOrd, MaxDailyLossKRW: maxLoss,
		StrategyName: stratName, Receipt: receiptPtr, AllowUnverified: opt.allowUnverified,
	}
	if err := flags.Validate(); err != nil {
		logger.Error("live safety flags rejected", "err", err)
		return validatedLiveConfig{}, false
	}
	return validatedLiveConfig{mode: mode, cashTol: cashTol, flags: flags}, true
}

func initLiveClients(opt liveCLIOptions, mode execution.Mode, logger *slog.Logger) (*kis.Client, *opendart.Client, bool) {
	store := secrets.Load()
	kisCfg, err := kis.LoadConfigFromStore(store, mode)
	if err != nil {
		logger.Error("load kis config failed", "err", err)
		return nil, nil, false
	}
	if strings.TrimSpace(opt.kisBaseURL) != "" {
		kisCfg.BaseURL = strings.TrimSpace(opt.kisBaseURL)
	}
	brokerClient, err := kis.NewClient(kisCfg)
	if err != nil {
		logger.Error("init kis client failed", "err", err)
		return nil, nil, false
	}
	dartKey, err := opendart.LoadKeyFromStore(store)
	if err != nil {
		logger.Error("load opendart key failed", "err", err)
		return nil, nil, false
	}
	effDartURL := strings.TrimSpace(opt.dartBaseURL)
	if effDartURL == "" {
		if res, ok := store.Lookup("OPENDART_BASE_URL"); ok {
			effDartURL = res.Value
		}
	}
	return brokerClient, opendart.New(dartKey, effDartURL), true
}

func initLiveLedgerState(ctx context.Context, opt liveCLIOptions, brokerClient *kis.Client, logger *slog.Logger) (loadedLiveLedger, int) {
	_, statErr := os.Stat(opt.ledgerStatePath)
	if statErr == nil {
		if opt.bootstrapFromBroker {
			logger.Error("--ledger-state already exists; refusing --bootstrap-from-broker overwrite", "path", opt.ledgerStatePath)
			return loadedLiveLedger{}, 2
		}
		led, st, err := loadLiveSnapshot(opt.ledgerStatePath)
		if err != nil {
			logger.Error("load --ledger-state failed", "path", opt.ledgerStatePath, "err", err)
			return loadedLiveLedger{}, 1
		}
		return loadedLiveLedger{led: led, state: st, loadedExisting: true}, 0
	}
	if !errors.Is(statErr, os.ErrNotExist) {
		logger.Error("stat --ledger-state failed", "path", opt.ledgerStatePath, "err", statErr)
		return loadedLiveLedger{}, 1
	}
	if !opt.bootstrapFromBroker {
		logger.Error("missing --ledger-state; pass --bootstrap-from-broker for initial bootstrap", "path", opt.ledgerStatePath)
		return loadedLiveLedger{}, 1
	}
	todayDate := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))
	led, err := bootstrapLedgerFromBroker(ctx, brokerClient, brokerClient, todayDate)
	if err != nil {
		logger.Error("bootstrap ledger from broker failed", "err", err)
		return loadedLiveLedger{}, 1
	}
	st := newLiveRuntimeState()
	st.currentKSTDay = todayDate.Compact()
	if err := saveLiveSnapshot(opt.ledgerStatePath, led, st); err != nil {
		logger.Error("persist initial --ledger-state failed", "path", opt.ledgerStatePath, "err", err)
		return loadedLiveLedger{}, 1
	}
	logger.Info("bootstrapped --ledger-state from broker", "path", opt.ledgerStatePath, "cash_ticks", led.Cash.Ticks(), "positions", len(led.Positions))
	return loadedLiveLedger{led: led, state: st, loadedExisting: false}, 0
}

func runLiveLoop(ctx context.Context, opt liveCLIOptions, runner *liveRunner, mode execution.Mode) int {
	runOneCycle := func() error {
		pollCtx, cancel := context.WithTimeout(ctx, opt.pollTimeout)
		defer cancel()
		return runner.pollOnce(pollCtx, time.Now())
	}
	firstErr := runOneCycle()
	if opt.once {
		resBytes, _ := json.Marshal(runner.guard.Residuals())
		runner.logger.Info("single cycle complete", "residuals", string(resBytes), "halted", runner.guard.IsHalted())
		if firstErr != nil || runner.guard.IsHalted() {
			return 1
		}
		return 0
	}
	if ctx.Err() != nil {
		runner.logger.Info("graceful shutdown complete", "mode", mode.String())
		return 0
	}
	ticker := time.NewTicker(opt.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			runner.logger.Info("graceful shutdown complete", "mode", mode.String())
			return 0
		case <-ticker.C:
			_ = runOneCycle()
		}
	}
}

func preflightBootstrapCheck(opt liveCLIOptions, logger *slog.Logger) int {
	if !opt.bootstrapFromBroker {
		return 0
	}
	_, statErr := os.Stat(opt.ledgerStatePath)
	if statErr == nil {
		logger.Error("--ledger-state already exists; refusing --bootstrap-from-broker overwrite", "path", opt.ledgerStatePath)
		return 2
	}
	if !errors.Is(statErr, os.ErrNotExist) {
		logger.Error("stat --ledger-state failed", "path", opt.ledgerStatePath, "err", statErr)
		return 1
	}
	return 0
}

func reconcileLiveStartup(ctx context.Context, runner *liveRunner, opt liveCLIOptions, cfg validatedLiveConfig) int {
	todayDate := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))
	if err := runner.guard.Reconcile(ctx, runner.led, cfg.cashTol.Ticks()); err != nil {
		runner.logger.Error("startup reconciliation failed", "err", err)
		return 1
	}
	runner.logger.Info("startup reconciliation passed", "mode", cfg.mode.String(), "strategy", runner.strategyName, "cash_ticks", runner.led.Cash.Ticks(), "positions", len(runner.led.Positions))
	if !runner.guard.IsHalted() {
		return 0
	}
	if !opt.resetHalt {
		runner.logger.Error("executor is halted; pass --reset-halt after verifying broker state", "halt_epoch", runner.guard.CurrentHaltEpoch())
		return 1
	}
	if err := runner.guard.OperatorReset(todayDate); err != nil {
		runner.logger.Error("operator reset failed", "err", err)
		return 1
	}
	runner.logger.Info("operator halt reset complete", "date", todayDate.ISO(), "halt_epoch", runner.guard.CurrentHaltEpoch())
	return 0
}

func runLive(args []string) int {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	opt, err := parseLiveFlags(args)
	if err != nil {
		return 2
	}
	cfg, ok := validateLiveCLIOptions(opt, logger)
	if !ok {
		return 2
	}
	if code := preflightBootstrapCheck(opt, logger); code != 0 {
		return code
	}
	wal, err := execution.OpenWAL(opt.walPath)
	if err != nil {
		logger.Error("open wal failed", "err", err)
		return 1
	}
	defer func() { _ = wal.Close() }()
	brokerClient, dartClient, ok := initLiveClients(opt, cfg.mode, logger)
	if !ok {
		return 1
	}
	guard, err := execution.NewGuardedExecutor(brokerClient, cfg.flags, wal)
	if err != nil {
		logger.Error("init guarded executor failed", "err", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	startupCtx, cancel := context.WithTimeout(ctx, opt.pollTimeout)
	defer cancel()
	loaded, code := initLiveLedgerState(startupCtx, opt, brokerClient, logger)
	if code != 0 {
		return code
	}
	stratName, activeParser, _ := resolveLiveStrategy(opt.strategyFlag)
	runner := &liveRunner{
		guard: guard, wal: wal, dart: dartClient, quotes: brokerClient, parser: activeParser,
		strategyName: stratName, maxOrderKRW: cfg.flags.MaxOrderKRW, detailTypes: parseDetailTypes(opt.detailTy),
		cacheDir: opt.cacheDir, ledgerStatePath: opt.ledgerStatePath, led: loaded.led, state: loaded.state, logger: logger,
	}
	todayDate := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))
	if loaded.loadedExisting {
		if err := runner.syncWorkingOrders(startupCtx, todayDate); err != nil {
			logger.Error("startup working order sync failed", "err", err)
			return 1
		}
	}
	if code := reconcileLiveStartup(startupCtx, runner, opt, cfg); code != 0 {
		return code
	}
	return runLiveLoop(ctx, opt, runner, cfg.mode)
}
