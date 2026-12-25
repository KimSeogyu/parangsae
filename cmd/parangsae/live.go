package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func runLive(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runLiveWithEnv(args, liveEnv{ctx: ctx})
}

func runLiveWithEnv(args []string, env liveEnv) int {
	f, err := parseLiveFlags(args)
	if err != nil {
		return flagExitCode(err)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	mode, ok := validateCommonLiveFlags(f, logger)
	if !ok {
		return 2
	}
	reg := env.registry
	if reg == nil {
		reg, err = loadCLIRegistry(f.specDir, f.specDirSet)
		if err != nil {
			logger.Error("load --spec-dir failed", "err", err)
			return 2
		}
	}
	cashTol, err := parseCashToleranceFlags(f.cashTolerances)
	if err != nil {
		logger.Error("invalid --cash-tolerance", "err", err)
		return 2
	}
	ctx := env.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	specDir := resolveLiveSpecDir(f.specDir, f.specDirSet)
	rc := liveRunCtx{mode: mode, reg: reg, specDir: specDir, cashTol: cashTol, env: env, logger: logger}
	if strings.TrimSpace(f.hedgeGroupConfig) != "" {
		return runHedgeGroupLive(ctx, f, rc)
	}
	if strings.TrimSpace(f.sleevesConfig) != "" {
		return runMultiSleeveLive(ctx, f, rc)
	}
	return runSingleRealmLive(ctx, f, rc)
}

type liveRunCtx struct {
	mode    spec.Env
	reg     *spec.Registry
	specDir string
	cashTol map[spec.AssetID]fixed.Int128
	env     liveEnv
	logger  *slog.Logger
}

func runSingleRealmLive(ctx context.Context, f liveFlags, rc liveRunCtx) int {
	req, ok := buildSingleRealmConfig(f, rc)
	if !ok {
		return 2
	}
	return logLiveOutcome(rc.logger, execution.RunLiveSingleRealm(ctx, req))
}

func buildSingleRealmConfig(f liveFlags, rc liveRunCtx) (execution.SingleRealmConfig, bool) {
	realm, desc, ok := resolveSingleRealmIdentity(f, rc)
	if !ok {
		return execution.SingleRealmConfig{}, false
	}
	universe, boards, err := parseUniverseAndBoards(f.universeRaw, realm.VenueID)
	if err != nil {
		rc.logger.Error("invalid --universe", "err", err)
		return execution.SingleRealmConfig{}, false
	}
	limits, ok := resolveSingleLimitsAndReceipt(f, rc, realm.VenueID)
	if !ok {
		return execution.SingleRealmConfig{}, false
	}
	barInterval := f.barInterval
	if !f.barIntervalSet && desc.BarInterval != "" {
		barInterval = desc.BarInterval
	}
	if !validLiveBarInterval(barInterval) {
		rc.logger.Error("invalid --bar-interval", "bar_interval", barInterval)
		return execution.SingleRealmConfig{}, false
	}
	codeSHA, ok := strategyCodeSHA256(desc.StrategyID)
	if !ok {
		rc.logger.Error("missing code version for strategy", "strategy_id", desc.StrategyID)
		return execution.SingleRealmConfig{}, false
	}
	provs, ok := resolveLiveProviders(desc, realm.VenueID == spec.VenueIDHyperliquid, rc.logger)
	if !ok {
		return execution.SingleRealmConfig{}, false
	}
	detailTypes := splitDetailTypes(f.detailTyRaw)
	pf, err := buildLivePortFactory(portBuildOpts{
		env: rc.env, reg: rc.reg, specDir: rc.specDir, realmRoot: f.realmRoot, cacheDir: f.cacheDir,
		barInterval: barInterval, pollInterval: f.pollInterval, pollTimeout: f.pollTimeout,
		once: f.once, universe: universe, boards: boards, detailTypes: detailTypes,
	})
	if err != nil {
		rc.logger.Error("configure venue ports failed", "err", err)
		return execution.SingleRealmConfig{}, false
	}
	return execution.SingleRealmConfig{
		Realm: realm, RealmRoot: f.realmRoot, SpecDir: rc.specDir, Registry: rc.reg, StrategyID: desc.StrategyID,
		AssetClass: desc.AssetClass, SelectsByFilings: desc.SelectsByFilings,
		StrategyFactory: desc.Factory, AssetSpecProvider: provs.assetProv, PositionRiskRules: provs.positionRules,
		ExpectedVersions: forward.ExpectedCodeVersions{Court: forward.CourtCodeVersion, Strategy: codeSHA, AssetSpec: provs.expectedAssetSHA},
		ReceiptPath:      strings.TrimSpace(f.receiptPath), TrialLogPath: strings.TrimSpace(f.trialLogPath),
		ReportingCurrency: limits.reportingCcy, BarInterval: barInterval,
		Universe: universe, Boards: boards, DetailTy: detailTypes, CacheDir: strings.TrimSpace(f.cacheDir),
		MaxOrderNotional: limits.maxOrder, MaxDailyLoss: limits.maxLoss,
		MaxSlippageBps: fixed.MustBps(f.maxSlippageBps), CashTolerance: rc.cashTol,
		PollInterval: f.pollInterval, PollTimeout: f.pollTimeout, Once: f.once,
		BootstrapFromBroker: f.bootstrapFromBroker, ResetHalt: f.resetHalt,
		PortFactory: pf, AlertSink: resolveLiveAlertSink(rc.env, f.realmRoot, rc.mode),
	}, true
}

func loadLiveAssetSpecProvider(desc strategyDescriptor, logger *slog.Logger) (spec.AssetSpecProvider, bool) {
	if desc.AssetSpecProvider == nil {
		return nil, true
	}
	p, err := desc.AssetSpecProvider()
	if err != nil {
		logger.Error("load strategy asset specs failed", "err", err)
		return nil, false
	}
	return p, true
}

func resolveSingleRealmIdentity(f liveFlags, rc liveRunCtx) (spec.Realm, strategyDescriptor, bool) {
	venue := spec.VenueID(strings.TrimSpace(f.venue))
	if venue != spec.VenueIDKRX && venue != spec.VenueIDBinance && venue != spec.VenueIDHyperliquid {
		rc.logger.Error("unsupported or missing --venue (want KRX | BINANCE | HYPERLIQUID)", "venue", f.venue)
		return spec.Realm{}, strategyDescriptor{}, false
	}
	realm := spec.Realm{Env: rc.mode, VenueID: venue, AccountID: strings.TrimSpace(f.account)}
	if err := realm.Validate(); err != nil {
		rc.logger.Error("invalid realm identity", "err", err)
		return spec.Realm{}, strategyDescriptor{}, false
	}
	desc, ok := lookupStrategyByCLIKey(f.strategyName)
	if !ok {
		rc.logger.Error("unknown or missing --strategy", "strategy", f.strategyName)
		return spec.Realm{}, strategyDescriptor{}, false
	}
	if !strategyMatchesVenue(desc.AssetClass, venue) {
		rc.logger.Error("strategy asset_class mismatches --venue", "strategy", desc.CLIKey, "asset_class", desc.AssetClass, "venue", venue)
		return spec.Realm{}, strategyDescriptor{}, false
	}
	return realm, desc, true
}

func strategyMatchesVenue(ac spec.AssetClass, venue spec.VenueID) bool {
	switch venue {
	case spec.VenueIDKRX:
		return ac == spec.AssetKRXEquity
	case spec.VenueIDBinance:
		return ac == spec.AssetCryptoSpotPerp
	case spec.VenueIDHyperliquid:
		return ac == spec.AssetCryptoSpotPerp || ac == spec.AssetTokenizedEquity
	default:
		return false
	}
}

type parsedSingleLimits struct {
	reportingCcy spec.AssetID
	maxOrder     *execution.MoneyLimit
	maxLoss      *execution.MoneyLimit
}

func parseOptionalMoneyLimit(flagName, raw string, logger *slog.Logger) (*execution.MoneyLimit, bool) {
	if strings.TrimSpace(raw) == "" {
		return nil, true
	}
	ml, err := parseMoneyLimitFlag(raw)
	if err != nil {
		logger.Error("invalid "+flagName, "err", err)
		return nil, false
	}
	return &ml, true
}

func resolveSingleLimitsAndReceipt(f liveFlags, rc liveRunCtx, venue spec.VenueID) (parsedSingleLimits, bool) {
	if strings.TrimSpace(f.trialLogPath) != "" && strings.TrimSpace(f.receiptPath) == "" {
		rc.logger.Error("--trial-log requires --receipt")
		return parsedSingleLimits{}, false
	}
	maxOrder, ok := parseOptionalMoneyLimit("--max-order-notional", f.maxOrderNotionalRaw, rc.logger)
	if !ok {
		return parsedSingleLimits{}, false
	}
	maxLoss, ok := parseOptionalMoneyLimit("--max-daily-loss", f.maxDailyLossRaw, rc.logger)
	if !ok {
		return parsedSingleLimits{}, false
	}
	rep := spec.AssetID(strings.TrimSpace(f.reportingCurrency))
	if rep == "" && rc.mode == spec.EnvPaper {
		if v, err := rc.reg.Venue(venue); err == nil {
			rep = v.AccountBaseCurrency
		}
	}
	if rc.mode == spec.EnvLive && (!f.confirmLive || strings.TrimSpace(f.receiptPath) == "" || !validPositiveLimit(maxOrder) || !validPositiveLimit(maxLoss) || rep == "") {
		rc.logger.Error("--mode=live requires --confirm-live, --receipt, positive --max-order-notional, positive --max-daily-loss, and --reporting-currency")
		return parsedSingleLimits{}, false
	}
	return parsedSingleLimits{reportingCcy: rep, maxOrder: maxOrder, maxLoss: maxLoss}, true
}

func validPositiveLimit(ml *execution.MoneyLimit) bool {
	return ml != nil && ml.Amount.Sign() > 0
}

func resolveLiveAlertSink(env liveEnv, realmRoot string, mode spec.Env) execution.AlertSink {
	if env.alertSink != nil {
		return env.alertSink
	}
	return execution.DefaultAlertSink(realmRoot, mode)
}

func logLiveOutcome(logger *slog.Logger, err error) int {
	if err == nil {
		return 0
	}
	code := execution.ExitCode(err)
	logger.Error("live execution exited", "exit_code", code, "err", err)
	return code
}

func resolveLiveSpecDir(specDir string, explicit bool) string {
	resolved := resolveSpecDirPath(specDir, explicit)
	if explicit || resolved == "" {
		return resolved
	}
	if st, err := os.Stat(resolved); err == nil && st.IsDir() {
		return resolved
	}
	return ""
}
