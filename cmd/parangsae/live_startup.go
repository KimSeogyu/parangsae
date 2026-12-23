package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type loadedLiveLedger struct {
	led            *ledger.Ledger
	state          *liveRuntimeState
	loadedExisting bool
}

type liveSession struct {
	opt    liveCLIOptions
	cfg    validatedLiveConfig
	wal    *execution.WAL
	venue  liveVenueClients
	dart   *opendart.Client
	guard  *execution.GuardedExecutor
	logger *slog.Logger
	now    func() time.Time
	today  timeline.Date
}

func preflightLiveState(opt liveCLIOptions, logger *slog.Logger) int {
	if code := preflightBootstrapCheck(opt, logger); code != 0 {
		return code
	}
	if code := preflightSimAccount(opt, logger); code != 0 {
		return code
	}
	return preflightLedgerVenue(opt, logger)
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

func liveStateBindingError(stratName string, isAdapter bool, st *liveRuntimeState) error {
	if st.strategy != "" && st.strategy != stratName {
		return fmt.Errorf("--ledger-state belongs to live strategy %s; run that strategy or give %s its own --ledger-state and --wal", st.strategy, stratName)
	}
	if st.adapter != nil && (!isAdapter || st.adapter.strategy != stratName) {
		return fmt.Errorf("--ledger-state belongs to live strategy %s; run that strategy or give %s its own --ledger-state and --wal", st.adapter.strategy, stratName)
	}
	if isAdapter && (len(st.targetExit) > 0 || len(st.pendingRcept) > 0 || len(st.filings) > 0 || len(st.activeOffers) > 0) {
		return fmt.Errorf("--ledger-state holds disclosure-strategy state; bar strategy %s needs its own --ledger-state and --wal", stratName)
	}
	return nil
}

func (s *liveSession) releaseVenue() {
	if s.venue.release == nil {
		return
	}
	if err := s.venue.release(); err != nil {
		s.logger.Error("release --sim-account lock failed", "err", err)
	}
}

func (s *liveSession) initExecutor() int {
	store := secrets.Load()
	var code int
	if s.venue, code = initVenueClients(s, store); code != 0 {
		return code
	}
	if s.cfg.strategy.adapterFactory == nil {
		var ok bool
		if s.dart, ok = initDARTClient(s.opt, store, s.logger); !ok {
			return 1
		}
	}
	guard, err := execution.NewGuardedExecutor(s.venue.port, s.cfg.flags, s.wal)
	if err != nil {
		s.logger.Error("init guarded executor failed", "err", err)
		return 1
	}
	guard.SetNotFoundAuthorityBound(liveUnknownNotFoundBound)
	guard.SetClock(func() timeline.UtcMicros { return timeline.UtcMicros(s.now().UTC().UnixMicro()) })
	s.guard = guard
	s.today = timeline.DateFromKSTMicros(timeline.UtcMicros(s.now().UTC().UnixMicro()))
	return 0
}

func (s *liveSession) initLedgerState(ctx context.Context) (loadedLiveLedger, int) {
	_, statErr := os.Stat(s.opt.ledgerStatePath)
	if statErr == nil {
		if s.opt.bootstrapFromBroker {
			s.logger.Error("--ledger-state already exists; refusing --bootstrap-from-broker overwrite", "path", s.opt.ledgerStatePath)
			return loadedLiveLedger{}, 2
		}
		led, st, err := loadLiveSnapshot(s.opt.ledgerStatePath)
		if err != nil {
			s.logger.Error("load --ledger-state failed", "path", s.opt.ledgerStatePath, "err", err)
			return loadedLiveLedger{}, 1
		}
		return loadedLiveLedger{led: led, state: st, loadedExisting: true}, 0
	}
	if !errors.Is(statErr, os.ErrNotExist) {
		s.logger.Error("stat --ledger-state failed", "path", s.opt.ledgerStatePath, "err", statErr)
		return loadedLiveLedger{}, 1
	}
	if !s.opt.bootstrapFromBroker {
		s.logger.Error("missing --ledger-state; pass --bootstrap-from-broker for initial bootstrap", "path", s.opt.ledgerStatePath)
		return loadedLiveLedger{}, 1
	}
	return s.bootstrapLedgerState(ctx)
}

func (s *liveSession) resolveBeforeBootstrap(ctx context.Context) int {
	if _, err := s.guard.SyncWorkingOrders(ctx, s.today); err != nil {
		s.logger.Error("sync WAL working orders before bootstrap failed", "err", err)
		return 1
	}
	for _, res := range resolveUnknownWALOrders(ctx, s.wal, s.guard, func(string) bool { return true }) {
		if res.err != nil {
			s.logger.Error("resolve Unknown order before bootstrap failed", "client_order_id", res.before.ClientOrderID, "err", res.err)
			return 1
		}
		if res.after.State == execution.StateUnknown {
			s.logger.Error("refusing --bootstrap-from-broker while a WAL order is still Unknown at the broker", "client_order_id", res.before.ClientOrderID)
			return 1
		}
	}
	if err := s.settleSimOrphans(ctx); err != nil {
		s.logger.Error("settle simulated orders missing from --wal failed", "err", err)
		return 1
	}
	return 0
}

func (s *liveSession) checkHoldings(led *ledger.Ledger) int {
	if s.cfg.strategy.adapterFactory == nil {
		return 0
	}
	if err := requireHoldingsInUniverse(led, s.cfg.strategy.universe); err != nil {
		s.logger.Error("refusing to start a bar strategy over holdings it does not trade", "strategy", s.cfg.strategy.name, "err", err)
		return 2
	}
	return 0
}

func (s *liveSession) bootstrapLedgerState(ctx context.Context) (loadedLiveLedger, int) {
	if code := s.resolveBeforeBootstrap(ctx); code != 0 {
		return loadedLiveLedger{}, code
	}
	opening, code := s.openingDistributions(ctx)
	if code != 0 {
		return loadedLiveLedger{}, code
	}
	led, err := bootstrapLedgerFromBroker(ctx, s.venue.port, s.venue.quotes, s.today)
	if err != nil {
		s.logger.Error("bootstrap ledger from broker failed", "err", err)
		return loadedLiveLedger{}, 1
	}
	if code := s.checkHoldings(led); code != 0 {
		return loadedLiveLedger{}, code
	}
	st := newLiveRuntimeState()
	st.strategy = s.cfg.strategy.name
	st.venue = s.opt.mode.venue
	st.currentKSTDay = s.today.Compact()
	st.distributions = opening
	if st.appliedFills, err = walAppliedFills(s.wal, s.guard); err != nil {
		s.logger.Error("seed applied fills from WAL failed", "err", err)
		return loadedLiveLedger{}, 1
	}
	if st.bookedLoss, err = walLoggedLoss(s.wal); err != nil {
		s.logger.Error("seed booked daily loss from WAL failed", "err", err)
		return loadedLiveLedger{}, 1
	}
	if err := saveLiveSnapshot(s.opt.ledgerStatePath, led, st); err != nil {
		s.logger.Error("persist initial --ledger-state failed", "path", s.opt.ledgerStatePath, "err", err)
		return loadedLiveLedger{}, 1
	}
	s.logger.Info("bootstrapped --ledger-state from broker", "path", s.opt.ledgerStatePath, "cash_ticks", led.Cash.Ticks(), "positions", len(led.Positions))
	return loadedLiveLedger{led: led, state: st, loadedExisting: false}, 0
}

func (s *liveSession) bindStrategy(loaded loadedLiveLedger) int {
	name := s.cfg.strategy.name
	if err := liveStateBindingError(name, s.cfg.strategy.adapterFactory != nil, loaded.state); err != nil {
		s.logger.Error("--ledger-state does not match --strategy", "strategy", name, "err", err)
		return 2
	}
	if loaded.state.strategy != "" {
		return 0
	}
	loaded.state.strategy = name
	if err := saveLiveSnapshot(s.opt.ledgerStatePath, loaded.led, loaded.state); err != nil {
		s.logger.Error("persist --ledger-state strategy binding failed", "path", s.opt.ledgerStatePath, "err", err)
		return 1
	}
	s.logger.Info("bound --ledger-state to its first live strategy", "path", s.opt.ledgerStatePath, "strategy", name)
	return 0
}

func (s *liveSession) newRunner(loaded loadedLiveLedger) *liveRunner {
	strat := s.cfg.strategy
	runner := &liveRunner{
		guard: s.guard, wal: s.wal, dart: s.dart, quotes: s.venue.quotes, holdings: s.venue.holdings, parser: strat.parser,
		strategyName: strat.name, maxOrderKRW: s.cfg.flags.MaxOrderKRW, detailTypes: strat.detailTypes,
		cacheDir: s.opt.cacheDir, ledgerStatePath: s.opt.ledgerStatePath, pollTimeout: s.opt.pollTimeout, led: loaded.led, state: loaded.state, logger: s.logger,
	}
	if strat.adapterFactory != nil {
		runner.adapter = &liveAdapterConfig{factory: strat.adapterFactory, universe: strat.universe, bars: s.venue.bars}
	}
	return runner
}

func (s *liveSession) catchUpExistingState(ctx context.Context, runner *liveRunner) int {
	if err := runner.applyUnappliedWALFills(s.today); err != nil {
		s.logger.Error("re-apply WAL fills missing from ledger snapshot failed", "err", err)
		return 1
	}
	resolvedDirty, err := runner.resolveUnknownOrders(ctx, s.now())
	if err != nil {
		s.logger.Error("startup Unknown order resolution failed", "err", err)
		return 1
	}
	if resolvedDirty {
		if err := saveLiveSnapshot(s.opt.ledgerStatePath, runner.led, runner.state); err != nil {
			s.logger.Error("persist ledger snapshot after Unknown resolution failed", "err", err)
			return 1
		}
	}
	if err := runner.syncWorkingOrders(ctx, s.today); err != nil {
		s.logger.Error("startup working order sync failed", "err", err)
		return 1
	}
	if err := runner.bookSimDistributions(ctx); err != nil {
		s.logger.Error("startup check of simulated holdings failed", "err", err)
		return 1
	}
	return s.checkHoldings(runner.led)
}

func (s *liveSession) reconcileStartup(ctx context.Context, runner *liveRunner) int {
	if err := runner.reconcileWithBroker(ctx, s.cfg.cashTol.Ticks()); err != nil {
		runner.logger.Error("startup reconciliation failed", "err", err)
		return 1
	}
	runner.logger.Info("startup reconciliation passed", "mode", s.opt.mode.String(), "strategy", runner.strategyName, "cash_ticks", runner.led.Cash.Ticks(), "positions", len(runner.led.Positions))
	if !runner.guard.IsHalted() {
		return 0
	}
	if !s.opt.resetHalt {
		runner.logger.Error("executor is halted; pass --reset-halt after verifying broker state", "halt_epoch", runner.guard.CurrentHaltEpoch())
		return 1
	}
	if err := runner.guard.OperatorReset(s.today); err != nil {
		runner.logger.Error("operator reset failed", "err", err)
		return 1
	}
	runner.logger.Info("operator halt reset complete", "date", s.today.ISO(), "halt_epoch", runner.guard.CurrentHaltEpoch())
	return 0
}

func (s *liveSession) startRunner(ctx context.Context) (*liveRunner, int) {
	loaded, code := s.initLedgerState(ctx)
	if code != 0 {
		return nil, code
	}
	if code := s.bindStrategy(loaded); code != 0 {
		return nil, code
	}
	runner := s.newRunner(loaded)
	if loaded.loadedExisting {
		if code := s.catchUpExistingState(ctx, runner); code != 0 {
			return nil, code
		}
	}
	if code := s.reconcileStartup(ctx, runner); code != 0 {
		return nil, code
	}
	return runner, 0
}
