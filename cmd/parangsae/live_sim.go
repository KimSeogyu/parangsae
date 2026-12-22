package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"parangsae/internal/broker/kis"
	"parangsae/internal/broker/sim"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/secrets"
)

type liveVenue string

const (
	liveVenueKIS liveVenue = ""
	liveVenueSim liveVenue = "sim"
)

type liveMode struct {
	exec  execution.Mode
	venue liveVenue
}

func (m *liveMode) String() string {
	if m.venue == liveVenueSim {
		return string(liveVenueSim)
	}
	return m.exec.String()
}

func (m *liveMode) Set(raw string) error {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "paper":
		*m = liveMode{exec: execution.ModePaper, venue: liveVenueKIS}
	case "live":
		*m = liveMode{exec: execution.ModeLive, venue: liveVenueKIS}
	case "sim":
		*m = liveMode{exec: execution.ModePaper, venue: liveVenueSim}
	default:
		return errors.New("want paper, live or sim")
	}
	return nil
}

func parseLiveVenue(raw string) (liveVenue, error) {
	switch v := liveVenue(raw); v {
	case liveVenueKIS, liveVenueSim:
		return v, nil
	default:
		return "", fmt.Errorf("unknown venue %q", raw)
	}
}

func (v liveVenue) label() string {
	if v == liveVenueKIS {
		return "KIS (--mode=paper or --mode=live)"
	}
	return "the simulated account (--mode=sim)"
}

const (
	simAccountDefault     = "./data/sim/account.json"
	simWALDefault         = "./data/sim/orders.wal.jsonl"
	simLedgerStateDefault = "./data/sim/ledger_snapshot.json"
	simCacheDirDefault    = "./data/sim/dart_docs"
)

type liveSimOptions struct {
	accountPath    string
	initialCashKRW int64
	accountSet     bool
	initialCashSet bool
}

func registerSimFlags(fs *flag.FlagSet, opt *liveSimOptions) {
	fs.StringVar(&opt.accountPath, "sim-account", simAccountDefault, "--mode=sim only: simulated account file holding its cash, positions, orders and fills")
	fs.Int64Var(&opt.initialCashKRW, "sim-initial-cash-krw", 0, "--mode=sim only: starting cash in KRW; required by the first --bootstrap-from-broker, which creates --sim-account, and refused everywhere else")
}

func applySimPathDefaults(opt *liveCLIOptions, explicit map[string]bool) {
	if opt.mode.venue != liveVenueSim {
		return
	}
	for name, target := range map[string]struct {
		path *string
		def  string
	}{
		"wal":          {&opt.walPath, simWALDefault},
		"ledger-state": {&opt.ledgerStatePath, simLedgerStateDefault},
		"cache-dir":    {&opt.cacheDir, simCacheDirDefault},
	} {
		if !explicit[name] {
			*target.path = target.def
		}
	}
}

func validateSimOptions(opt liveCLIOptions) error {
	if opt.mode.venue != liveVenueSim {
		if opt.sim.accountSet || opt.sim.initialCashSet {
			return errors.New("--sim-account and --sim-initial-cash-krw apply only with --mode=sim")
		}
		return nil
	}
	if opt.confirmLive || opt.provenReceipt != "" {
		return errors.New("--confirm-live and --proven-receipt are for real orders and are refused with --mode=sim")
	}
	if strings.TrimSpace(opt.sim.accountPath) == "" {
		return errors.New("--sim-account must be non-empty")
	}
	if opt.sim.initialCashSet && !opt.bootstrapFromBroker {
		return errors.New("--sim-initial-cash-krw applies only with --bootstrap-from-broker, when the simulated account is created")
	}
	if _, err := fixed.CashFromInt(opt.sim.initialCashKRW); err != nil || (opt.sim.initialCashSet && opt.sim.initialCashKRW <= 0) {
		return errors.New("--sim-initial-cash-krw must be a positive KRW amount")
	}
	return requireDistinctPaths(opt.walPath, opt.ledgerStatePath, opt.sim.accountPath, sim.LockPath(opt.sim.accountPath))
}

func requireDistinctPaths(paths ...string) error {
	seen := make(map[string]string, len(paths))
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return err
		}
		if other, dup := seen[abs]; dup {
			return fmt.Errorf("--wal, --ledger-state, --sim-account and its .lock file must be different files: %s and %s are the same", other, p)
		}
		seen[abs] = p
	}
	return nil
}

func preflightSimAccount(opt liveCLIOptions, logger *slog.Logger) int {
	if opt.mode.venue != liveVenueSim || !opt.bootstrapFromBroker {
		return 0
	}
	_, statErr := os.Stat(opt.sim.accountPath)
	switch {
	case statErr == nil && opt.sim.initialCashSet:
		logger.Error("--sim-account already exists; drop --sim-initial-cash-krw to bootstrap --ledger-state from it", "path", opt.sim.accountPath)
		return 2
	case errors.Is(statErr, os.ErrNotExist) && !opt.sim.initialCashSet:
		logger.Error("--sim-account does not exist; pass --sim-initial-cash-krw to create it", "path", opt.sim.accountPath)
		return 2
	case statErr != nil && !errors.Is(statErr, os.ErrNotExist):
		logger.Error("stat --sim-account failed", "path", opt.sim.accountPath, "err", statErr)
		return 1
	default:
		return 0
	}
}

func preflightLedgerVenue(opt liveCLIOptions, logger *slog.Logger) int {
	if _, statErr := os.Stat(opt.ledgerStatePath); errors.Is(statErr, os.ErrNotExist) {
		return 0
	}
	_, st, err := loadLiveSnapshot(opt.ledgerStatePath)
	if err != nil {
		logger.Error("load --ledger-state failed", "path", opt.ledgerStatePath, "err", err)
		return 1
	}
	if st.venue != opt.mode.venue {
		logger.Error("--ledger-state belongs to another venue; give each venue its own --ledger-state and --wal", "path", opt.ledgerStatePath, "ledger_venue", st.venue.label(), "requested_venue", opt.mode.venue.label())
		return 2
	}
	return 0
}

func openVenueWAL(opt liveCLIOptions) (*execution.WAL, error) {
	if opt.mode.venue == liveVenueKIS {
		return execution.OpenWAL(opt.walPath)
	}
	return execution.OpenVenueWAL(opt.walPath, string(opt.mode.venue))
}

func openLiveWAL(opt liveCLIOptions, logger *slog.Logger) (*execution.WAL, int) {
	wal, err := openVenueWAL(opt)
	if err == nil {
		return wal, 0
	}
	if errors.Is(err, execution.ErrWALVenue) {
		logger.Error("--wal cannot be used by this venue; give each venue its own --wal and --ledger-state", "path", opt.walPath, "requested_venue", opt.mode.venue.label(), "err", err)
		return nil, 2
	}
	logger.Error("open wal failed", "err", err)
	return nil, 1
}

func initSimQuotes(s *liveSession, store *secrets.Store) (*kis.QuoteClient, bool) {
	cfg, err := kis.LoadQuoteConfigFromStore(store)
	if err != nil {
		s.logger.Error("load kis config failed", "err", err)
		return nil, false
	}
	if base := strings.TrimSpace(s.opt.kisBaseURL); base != "" {
		cfg.BaseURL = base
	}
	quotes, err := kis.NewQuoteClient(cfg)
	if err != nil {
		s.logger.Error("init kis quote client failed", "err", err)
		return nil, false
	}
	s.logger.Info("simulated prices come from this KIS quote server", "quotes", cfg.String())
	return quotes, true
}

func initSimClients(s *liveSession, store *secrets.Store) (liveVenueClients, int) {
	quotes, ok := initSimQuotes(s, store)
	if !ok {
		return liveVenueClients{}, 1
	}
	account, err := s.openSimAccount(sim.Config{Path: s.opt.sim.accountPath, Quotes: quotes, Now: s.now, Logger: s.logger})
	if err != nil {
		s.logger.Error("open --sim-account failed", "path", s.opt.sim.accountPath, "err", err)
		if errors.Is(err, sim.ErrNotSimAccount) {
			return liveVenueClients{}, 2
		}
		return liveVenueClients{}, 1
	}
	return liveVenueClients{port: account, quotes: quotes, bars: quotes, holdings: account, orphans: account, release: account.Close}, 0
}

func (s *liveSession) openSimAccount(cfg sim.Config) (*sim.Broker, error) {
	if !s.opt.sim.initialCashSet {
		return sim.Open(cfg)
	}
	for _, rec := range s.wal.Records() {
		if rec.ClientOrderID != "" {
			return nil, fmt.Errorf("%w: --wal already holds simulated orders of an account that is gone", sim.ErrAccountMissing)
		}
	}
	cash, err := fixed.CashFromInt(s.opt.sim.initialCashKRW)
	if err != nil {
		return nil, err
	}
	account, err := sim.Create(cfg, cash)
	if err != nil {
		return nil, err
	}
	s.logger.Info("created simulated account", "path", cfg.Path, "cash_ticks", cash.Ticks())
	return account, nil
}

type liveHoldingsVerifier interface {
	VerifyHoldings(ctx context.Context) error
}

type liveOrphanSettler interface {
	SettleOrphanOrders(ctx context.Context, known func(clientOrderID string) bool) error
}

func (s *liveSession) settleSimOrphans(ctx context.Context) error {
	if s.venue.orphans == nil {
		return nil
	}
	return s.venue.orphans.SettleOrphanOrders(ctx, s.wal.Has)
}

func (r *liveRunner) verifySimHoldings(pc *pollCycle) error {
	if r.holdings == nil {
		return nil
	}
	err := r.holdings.VerifyHoldings(pc.ctx)
	if err != nil {
		r.logger.Error("simulated holdings cannot be verified; nothing is decided or sent", "date", pc.todayDate.ISO(), "err", err)
		pc.pollFailed = true
	}
	return err
}
