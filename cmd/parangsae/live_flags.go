package main

import (
	"flag"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type liveFlags struct {
	mode                string
	modeSet             bool
	confirmLive         bool
	venue               string
	account             string
	accountSet          bool
	strategyName        string
	barInterval         string
	barIntervalSet      bool
	receiptPath         string
	trialLogPath        string
	reportingCurrency   string
	sleevesConfig       string
	hedgeGroupConfig    string
	dissolve            bool
	universeRaw         string
	maxOrderNotionalRaw string
	maxDailyLossRaw     string
	maxSlippageBps      int64
	maxSlippageSet      bool
	cashTolerances      stringSliceFlag
	detailTyRaw         string
	pollInterval        time.Duration
	pollTimeout         time.Duration
	once                bool
	bootstrapFromBroker bool
	resetHalt           bool
	cacheDir            string
	cacheDirSet         bool
	specDir             string
	specDirSet          bool
	realmRoot           string
	setFlags            map[string]bool
}

func registerLiveIdentityFlags(fs *flag.FlagSet, f *liveFlags) {
	fs.StringVar(&f.mode, "mode", "paper", "execution mode: paper | live")
	fs.BoolVar(&f.confirmLive, "confirm-live", false, "explicit confirmation required when --mode=live")
	fs.StringVar(&f.venue, "venue", "", "target venue ID: KRX | BINANCE | HYPERLIQUID")
	fs.StringVar(&f.account, "account", "default", "realm account ID")
	fs.StringVar(&f.strategyName, "strategy", "", courtStrategyUsage())
	fs.StringVar(&f.barInterval, "bar-interval", "1d", "live bar interval: 1m | 5m | 15m | 1h | 1d | tick")
	fs.StringVar(&f.receiptPath, "receipt", "", "path to verified court receipt JSON")
	fs.StringVar(&f.trialLogPath, "trial-log", "", "path to canonical trial log JSONL")
	fs.StringVar(&f.reportingCurrency, "reporting-currency", "", "reporting currency asset ID")
	fs.StringVar(&f.sleevesConfig, "sleeves-config", "", "KIS multi-sleeve configuration JSON path")
	fs.StringVar(&f.hedgeGroupConfig, "hedge-group-config", "", "multi-realm hedge group configuration JSON path")
	fs.BoolVar(&f.dissolve, "dissolve", false, "dissolve a flat multi-realm hedge group and remove member locks/refs")
	fs.StringVar(&f.universeRaw, "universe", "", "comma-separated <venue>:<market_type>:<native_symbol>[:<board>]")
}

func registerLiveControlFlags(fs *flag.FlagSet, f *liveFlags) {
	fs.StringVar(&f.maxOrderNotionalRaw, "max-order-notional", "", "single-order notional cap <asset>:<amount>")
	fs.StringVar(&f.maxDailyLossRaw, "max-daily-loss", "", "daily MTM loss cap <asset>:<amount>")
	fs.Int64Var(&f.maxSlippageBps, "max-slippage-bps", 50, "order slippage cap in bps [0..10000]")
	fs.Var(&f.cashTolerances, "cash-tolerance", "repeatable cash reconcile tolerance <asset>:<amount>")
	fs.StringVar(&f.detailTyRaw, "detail-ty", "", "comma-separated OpenDART detail types for live feed")
	fs.DurationVar(&f.pollInterval, "poll-interval", 15*time.Second, "poll interval for quote/feed loops")
	fs.DurationVar(&f.pollTimeout, "poll-timeout", 10*time.Second, "HTTP/order reconciliation timeout")
	fs.BoolVar(&f.once, "once", false, "run bootstrap/recovery, one feed cycle, and exit")
	fs.BoolVar(&f.bootstrapFromBroker, "bootstrap-from-broker", false, "initialize an empty realm from settled broker balances")
	fs.BoolVar(&f.resetHalt, "reset-halt", false, "clear operator/daily-loss halt after safe recovery")
	fs.StringVar(&f.cacheDir, "cache-dir", "", "OpenDART live document cache dir (default <realm-root>/<env>/<venue>/<account>/dart_docs)")
	fs.StringVar(&f.specDir, "spec-dir", "spec/markets", "market specification directory")
	fs.StringVar(&f.realmRoot, "realm-root", "./.parangsae_data/realms", "root directory for isolated realm WAL and snapshot state")
}

func parseLiveFlags(args []string) (liveFlags, error) {
	fs := flag.NewFlagSet("live", flag.ContinueOnError)
	var f liveFlags
	f.setFlags = make(map[string]bool)
	registerLiveIdentityFlags(fs, &f)
	registerLiveControlFlags(fs, &f)
	if err := parseFlagsOnly(fs, args); err != nil {
		return liveFlags{}, err
	}
	fs.Visit(func(set *flag.Flag) {
		f.setFlags[set.Name] = true
		switch set.Name {
		case "mode":
			f.modeSet = true
		case "account":
			f.accountSet = true
		case "bar-interval":
			f.barIntervalSet = true
		case "max-slippage-bps":
			f.maxSlippageSet = true
		case "cache-dir":
			f.cacheDirSet = true
		case "spec-dir":
			f.specDirSet = true
		}
	})
	return f, nil
}

func parseMoneyLimitFlag(raw string) (execution.MoneyLimit, error) {
	assetRaw, amtRaw, ok := strings.Cut(strings.TrimSpace(raw), ":")
	if !ok {
		return execution.MoneyLimit{}, fmt.Errorf("expected <asset>:<amount>, got %q", raw)
	}
	asset := spec.AssetID(strings.TrimSpace(assetRaw))
	if asset == "" {
		return execution.MoneyLimit{}, fmt.Errorf("empty asset in %q", raw)
	}
	amt, err := fixed.ParseInt128(strings.TrimSpace(amtRaw))
	if err != nil {
		return execution.MoneyLimit{}, fmt.Errorf("invalid amount in %q: %w", raw, err)
	}
	if amt.Sign() < 0 {
		return execution.MoneyLimit{}, fmt.Errorf("negative amount in %q", raw)
	}
	return execution.MoneyLimit{Asset: asset, Amount: amt}, nil
}

func parseCashToleranceFlags(vals []string) (map[spec.AssetID]fixed.Int128, error) {
	if len(vals) == 0 {
		return nil, nil
	}
	out := make(map[spec.AssetID]fixed.Int128, len(vals))
	for _, raw := range vals {
		ml, err := parseMoneyLimitFlag(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid --cash-tolerance %q: %w", raw, err)
		}
		if _, dup := out[ml.Asset]; dup {
			return nil, fmt.Errorf("duplicate --cash-tolerance for asset %s", ml.Asset)
		}
		out[ml.Asset] = ml.Amount
	}
	return out, nil
}

func splitDetailTypes(raw string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, part := range strings.Split(raw, ",") {
		dt := strings.TrimSpace(part)
		if dt == "" || seen[dt] {
			continue
		}
		seen[dt] = true
		out = append(out, dt)
	}
	return out
}

func validateCommonLiveFlags(f liveFlags, logger *slog.Logger) (spec.Env, bool) {
	mode := spec.Env(strings.TrimSpace(f.mode))
	if mode != spec.EnvPaper && mode != spec.EnvLive {
		logger.Error("invalid --mode (want paper | live)", "mode", f.mode)
		return "", false
	}
	if f.maxSlippageBps < 0 || f.maxSlippageBps > fixed.BpsDenom {
		logger.Error("invalid --max-slippage-bps", "value", f.maxSlippageBps)
		return "", false
	}
	if f.pollInterval <= 0 || f.pollTimeout <= 0 || strings.TrimSpace(f.realmRoot) == "" {
		logger.Error("--poll-interval, --poll-timeout, and --realm-root must be positive/non-empty")
		return "", false
	}
	if f.dissolve {
		if !validateDissolveFlags(f, logger) {
			return "", false
		}
		return mode, true
	}
	if strings.TrimSpace(f.hedgeGroupConfig) != "" {
		if !validateHedgeGroupExclusivity(f, logger) {
			return "", false
		}
		return mode, true
	}
	if f.sleevesConfig != "" {
		if !validateSleevesExclusivity(f, logger) {
			return "", false
		}
	}
	return mode, true
}

func validateHedgeGroupExclusivity(f liveFlags, logger *slog.Logger) bool {
	if anyLiveFlagSet(f.setFlags, "venue", "account", "bar-interval", "reporting-currency", "universe", "max-order-notional", "max-daily-loss", "max-slippage-bps", "sleeves-config", "detail-ty", "cache-dir") {
		logger.Error("--hedge-group-config is mutually exclusive with --venue, --account, --bar-interval, --reporting-currency, --universe, --max-order-notional, --max-daily-loss, --max-slippage-bps, --sleeves-config, --detail-ty, and --cache-dir")
		return false
	}
	return true
}

func validateDissolveFlags(f liveFlags, logger *slog.Logger) bool {
	if strings.TrimSpace(f.hedgeGroupConfig) == "" {
		logger.Error("--dissolve requires --hedge-group-config")
		return false
	}
	if !validateHedgeGroupExclusivity(f, logger) {
		return false
	}
	if anyLiveFlagSet(f.setFlags, "strategy", "receipt", "trial-log", "confirm-live", "once", "bootstrap-from-broker", "reset-halt", "poll-interval", "poll-timeout", "cash-tolerance") {
		logger.Error("--dissolve forbids runtime execution and trading flags")
		return false
	}
	return true
}

func anyLiveFlagSet(set map[string]bool, names ...string) bool {
	for _, n := range names {
		if set[n] {
			return true
		}
	}
	return false
}

func validateSleevesExclusivity(f liveFlags, logger *slog.Logger) bool {
	if f.strategyName != "" || f.barIntervalSet || f.receiptPath != "" || f.trialLogPath != "" ||
		f.reportingCurrency != "" || f.universeRaw != "" || f.detailTyRaw != "" ||
		f.maxOrderNotionalRaw != "" || f.maxDailyLossRaw != "" || f.maxSlippageSet {
		logger.Error("--sleeves-config is mutually exclusive with single-realm strategy, receipt, universe, and limit flags")
		return false
	}
	return true
}

func validLiveBarInterval(iv string) bool {
	switch strings.TrimSpace(iv) {
	case "1m", "5m", "15m", "1h", "1d", "tick":
		return true
	default:
		return false
	}
}
