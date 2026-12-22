package main

import (
	"flag"
	"log/slog"
	"strings"
	"time"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
)

type liveCLIOptions struct {
	modeStr             string
	confirmLive         bool
	maxOrderKRW         int64
	maxDailyLossKRW     int64
	strategyFlag        string
	universe            string
	universeSet         bool
	provenReceipt       string
	trialLog            string
	allowUnverified     bool
	walPath             string
	ledgerStatePath     string
	bootstrapFromBroker bool
	resetHalt           bool
	cashToleranceKRW    int64
	detailTy            string
	detailTySet         bool
	pollInterval        time.Duration
	pollTimeout         time.Duration
	cacheDir            string
	kisBaseURL          string
	dartBaseURL         string
	once                bool
	sim                 liveSimOptions
}

func parseLiveFlags(args []string) (liveCLIOptions, error) {
	fs := flag.NewFlagSet("live", flag.ContinueOnError)
	var opt liveCLIOptions
	fs.StringVar(&opt.modeStr, "mode", "paper", "execution mode: paper | live | sim (real KIS quotes, orders filled only in the local --sim-account)")
	fs.BoolVar(&opt.confirmLive, "confirm-live", false, "explicit acknowledgement required for --mode=live")
	fs.Int64Var(&opt.maxOrderKRW, "max-order-krw", 0, "per-order notional cap in KRW at the reference price known when the order is sent; a market fill can land above it, and reduce-only sells are exempt")
	fs.Int64Var(&opt.maxDailyLossKRW, "max-daily-loss-krw", 0, "hard daily loss kill-switch in KRW")
	fs.StringVar(&opt.strategyFlag, "strategy", "tender", "strategy: tender | rights | etf_cta | etf_risk_parity | residual_mom | etf_equal_weight | etf_risk_parity_v2 | etf_tsmom_12_1 | etf_trend_10m | etf_relative_strength | etf_sector_mom_12_1 | etf_sector_lowvol | etf_sector_reversal_1m (on hold: long_short_pair, nxt_post_disclosure, flow_smart_money); live tender judges the offer discount on the intraday KIS spot and rights enters during the ex-rights session, while court decides both on a session close and fills at the next open, so their live entries can differ from the court receipt by one session and price")
	fs.StringVar(&opt.universe, "universe", "", "bar strategies only: comma-separated SYMBOL:MARKET list traded by the strategy, e.g. 069500:KRX_ETF,114800:KRX_ETF; it must include every symbol the ledger holds; monthly ETF strategies accept only their pinned universe")
	fs.StringVar(&opt.provenReceipt, "proven-receipt", "", "path to PROVEN_VALID court verdict JSON")
	fs.StringVar(&opt.trialLog, "trial-log", "", "canonical trials.jsonl the --proven-receipt is anchored to (the log beside its --prereg); required with --proven-receipt, which must match its anchored trial row")
	fs.BoolVar(&opt.allowUnverified, "allow-unverified", false, "explicitly override verified receipt requirement")
	fs.StringVar(&opt.walPath, "wal", "./data/live/orders.wal.jsonl", "idempotent write-ahead log path")
	fs.StringVar(&opt.ledgerStatePath, "ledger-state", "./data/live/ledger_snapshot.json", "persisted local ledger JSON snapshot path")
	fs.BoolVar(&opt.bootstrapFromBroker, "bootstrap-from-broker", false, "one-time bootstrap of --ledger-state from broker account when absent")
	fs.BoolVar(&opt.resetHalt, "reset-halt", false, "explicit operator acknowledgement clearing halted WAL state after reconciliation")
	fs.Int64Var(&opt.cashToleranceKRW, "cash-tolerance-krw", 0, "integer KRW cash reconciliation tolerance")
	fs.StringVar(&opt.detailTy, "detail-ty", "", "comma-separated OpenDART detail types to poll; unset uses the strategy default (tender: D004, rights: B001), an explicit empty value lists every type")
	fs.DurationVar(&opt.pollInterval, "poll-interval", 30*time.Second, "intraday disclosure poll interval (>= 1s)")
	fs.DurationVar(&opt.pollTimeout, "poll-timeout", 20*time.Second, "per-poll RPC timeout (> 0); each order or cancel still gets at least 15s of its own")
	fs.StringVar(&opt.cacheDir, "cache-dir", "./data/live/dart_docs", "cache directory for intraday OpenDART disclosure ZIPs")
	fs.StringVar(&opt.kisBaseURL, "kis-base-url", "", "optional KIS OpenAPI base URL override")
	fs.StringVar(&opt.dartBaseURL, "dart-base-url", "", "optional OpenDART base URL override")
	fs.BoolVar(&opt.once, "once", false, "run startup reconciliation and one poll cycle then exit")
	registerSimFlags(fs, &opt.sim)
	if err := fs.Parse(args); err != nil {
		return liveCLIOptions{}, err
	}
	explicit := make(map[string]bool)
	fs.Visit(func(fl *flag.Flag) { explicit[fl.Name] = true })
	opt.detailTySet, opt.universeSet = explicit["detail-ty"], explicit["universe"]
	opt.sim.accountSet, opt.sim.initialCashSet = explicit["sim-account"], explicit["sim-initial-cash-krw"]
	applySimPathDefaults(&opt, explicit)
	return opt, nil
}

func liveStrategyDetailTypes(stratName string) ([]string, bool) {
	switch stratName {
	case "kr_tender_exchange_v1":
		return []string{"D004"}, true
	case "kr_rights_exrights_v1":
		return []string{"B001"}, true
	default:
		return nil, false
	}
}

func parseLiveMode(raw string) (execution.Mode, liveVenue, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "paper":
		return execution.ModePaper, liveVenueKIS, true
	case "live":
		return execution.ModeLive, liveVenueKIS, true
	case "sim":
		return execution.ModePaper, liveVenueSim, true
	default:
		return 0, "", false
	}
}

func validateLiveTimingAndPaths(opt liveCLIOptions, logger *slog.Logger) (fixed.Cash, bool) {
	if opt.pollInterval < time.Second {
		logger.Error("invalid --poll-interval: must be >= 1s", "poll_interval_ms", opt.pollInterval.Milliseconds())
		return fixed.Cash{}, false
	}
	if opt.pollTimeout <= 0 {
		logger.Error("invalid --poll-timeout: must be > 0", "poll_timeout_ms", opt.pollTimeout.Milliseconds())
		return fixed.Cash{}, false
	}
	cashTol, err := fixed.CashFromInt(opt.cashToleranceKRW)
	if opt.cashToleranceKRW < 0 || err != nil {
		logger.Error("invalid --cash-tolerance-krw", "cash_tolerance_krw", opt.cashToleranceKRW, "err", err)
		return fixed.Cash{}, false
	}
	if strings.TrimSpace(opt.walPath) == "" || strings.TrimSpace(opt.ledgerStatePath) == "" || strings.TrimSpace(opt.cacheDir) == "" {
		logger.Error("--wal, --ledger-state, and --cache-dir must be non-empty")
		return fixed.Cash{}, false
	}
	return cashTol, true
}
