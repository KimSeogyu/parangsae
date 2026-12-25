package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/hlmargin"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type flattenFlags struct {
	realmRaw        string
	marketTypeRaw   string
	hedgeGroupPath  string
	realmRoot       string
	specDir         string
	specDirSet      bool
	reduceOnly      bool
	maxSlippageBps  int64
	forceVenueState bool
	timeout         time.Duration
}

func parseFlattenFlags(args []string) (flattenFlags, error) {
	fs := flag.NewFlagSet("emergency-flatten", flag.ContinueOnError)
	var f flattenFlags
	fs.StringVar(&f.realmRaw, "realm", "", "required target realm <env>/<venue>/<account>")
	fs.StringVar(&f.marketTypeRaw, "market-type", "", "market type (spot | perp; required for BINANCE --force-venue-state or empty interner, defaults to perp for HYPERLIQUID --force-venue-state)")
	fs.StringVar(&f.hedgeGroupPath, "hedge-group-config", "", "multi-realm hedge group configuration JSON path")
	fs.StringVar(&f.realmRoot, "realm-root", "./.parangsae_data/realms", "root directory for isolated realm WAL and snapshot state")
	fs.StringVar(&f.specDir, "spec-dir", "spec/markets", "market specification directory")
	fs.BoolVar(&f.reduceOnly, "reduce-only", true, "must remain true; --reduce-only=false is refused")
	fs.Int64Var(&f.maxSlippageBps, "max-slippage-bps", 50, "limit slippage offset in bps [0..10000]")
	fs.BoolVar(&f.forceVenueState, "force-venue-state", false, "offline-only bypass when WAL/snapshot are damaged")
	fs.DurationVar(&f.timeout, "timeout", 30*time.Second, "emergency flatten timeout duration")
	if err := parseFlagsOnly(fs, args); err != nil {
		return flattenFlags{}, err
	}
	fs.Visit(func(set *flag.Flag) {
		if set.Name == "spec-dir" {
			f.specDirSet = true
		}
	})
	return f, nil
}

func runEmergencyFlatten(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runEmergencyFlattenWithEnv(args, liveEnv{ctx: ctx})
}

func runEmergencyFlattenWithEnv(args []string, env liveEnv) int {
	f, err := parseFlattenFlags(args)
	if err != nil {
		return flagExitCode(err)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	req, ok := buildFlattenRequest(f, env, logger)
	if !ok {
		return 2
	}
	baseCtx := env.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(baseCtx, f.timeout)
	defer cancel()
	res, err := execution.RunEmergencyFlatten(ctx, req)
	if err != nil {
		code := execution.ExitCode(err)
		logger.Error("emergency-flatten failed", "exit_code", code, "err", err)
		return code
	}
	b, merr := json.MarshalIndent(res, "", "  ")
	if merr != nil {
		logger.Error("marshal emergency-flatten result failed", "err", merr)
		return 1
	}
	fmt.Println(string(b))
	for _, cnt := range res.RemainingPositions {
		if cnt > 0 {
			return 1
		}
	}
	return 0
}

func buildFlattenRequest(f flattenFlags, env liveEnv, logger *slog.Logger) (execution.EmergencyFlattenRequest, bool) {
	if !f.reduceOnly {
		logger.Error("emergency-flatten refuses --reduce-only=false")
		return execution.EmergencyFlattenRequest{}, false
	}
	realm, mkt, ok := validateFlattenIdentity(f, logger)
	if !ok {
		return execution.EmergencyFlattenRequest{}, false
	}
	reg := env.registry
	if reg == nil {
		var err error
		reg, err = loadCLIRegistry(f.specDir, f.specDirSet)
		if err != nil {
			logger.Error("load --spec-dir failed", "err", err)
			return execution.EmergencyFlattenRequest{}, false
		}
	}
	specDir := resolveLiveSpecDir(f.specDir, f.specDirSet)
	grpMeta, ok := resolveFlattenGroupMaps(f.hedgeGroupPath, realm, logger)
	if !ok {
		return execution.EmergencyFlattenRequest{}, false
	}
	pf, err := buildLivePortFactory(portBuildOpts{
		env: env, reg: reg, specDir: specDir, realmRoot: f.realmRoot,
		barInterval: grpMeta.barInterval, pollTimeout: f.timeout,
		realmUniverses: grpMeta.maps.universes, realmBoards: grpMeta.maps.boards,
	})
	if err != nil {
		logger.Error("configure venue ports failed", "err", err)
		return execution.EmergencyFlattenRequest{}, false
	}
	var assetProv spec.AssetSpecProvider
	if realm.VenueID == spec.VenueIDHyperliquid || grpMeta.hasHL {
		assetProv = hlmargin.NewProvider()
	}
	return execution.EmergencyFlattenRequest{
		RealmRoot:         f.realmRoot,
		Realm:             realm,
		MarketType:        mkt,
		HedgeGroupPath:    strings.TrimSpace(f.hedgeGroupPath),
		SpecDir:           specDir,
		Registry:          reg,
		AssetSpecProvider: assetProv,
		ReduceOnly:        f.reduceOnly,
		MaxSlippageBps:    fixed.MustBps(f.maxSlippageBps),
		ForceVenueState:   f.forceVenueState,
		Timeout:           f.timeout,
		PortFactory:       pf,
		AlertSink:         resolveLiveAlertSink(env, f.realmRoot, realm.Env),
	}, true
}

type flattenGroupMeta struct {
	maps        groupPortMaps
	barInterval string
	hasHL       bool
}

func resolveFlattenGroupMaps(path string, realm spec.Realm, logger *slog.Logger) (flattenGroupMeta, bool) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return flattenGroupMeta{}, true
	}
	doc, err := execution.ParseHedgeGroupConfig(trimmed, realm.Env)
	if err != nil {
		logger.Error("invalid --hedge-group-config", "err", err)
		return flattenGroupMeta{}, false
	}
	return flattenGroupMeta{
		maps:        buildGroupPortMaps(doc.Legs),
		barInterval: doc.BarInterval,
		hasHL:       hedgeGroupHasVenue(doc, spec.VenueIDHyperliquid),
	}, true
}

func validateFlattenIdentity(f flattenFlags, logger *slog.Logger) (spec.Realm, spec.MarketType, bool) {
	if f.maxSlippageBps < 0 || f.maxSlippageBps > fixed.BpsDenom {
		logger.Error("invalid --max-slippage-bps", "value", f.maxSlippageBps)
		return spec.Realm{}, "", false
	}
	if f.timeout <= 0 || strings.TrimSpace(f.realmRoot) == "" {
		logger.Error("--timeout and --realm-root must be positive/non-empty")
		return spec.Realm{}, "", false
	}
	realm, err := spec.ParseRealm(strings.TrimSpace(f.realmRaw))
	if err != nil {
		logger.Error("invalid or missing --realm", "realm", f.realmRaw, "err", err)
		return spec.Realm{}, "", false
	}
	mkt := spec.MarketType(strings.TrimSpace(f.marketTypeRaw))
	if mkt == "" && realm.VenueID == spec.VenueIDHyperliquid && f.forceVenueState {
		mkt = spec.MarketPerp
	}
	if mkt != "" && !validMarketTypeForVenue(realm.VenueID, mkt) {
		logger.Error("invalid --market-type for venue", "venue", realm.VenueID, "market_type", mkt)
		return spec.Realm{}, "", false
	}
	return realm, mkt, true
}

func validMarketTypeForVenue(venue spec.VenueID, mkt spec.MarketType) bool {
	switch venue {
	case spec.VenueIDKRX:
		return mkt == spec.MarketEquity || mkt == spec.MarketETF
	case spec.VenueIDBinance:
		return mkt == spec.MarketSpot || mkt == spec.MarketPerp
	case spec.VenueIDHyperliquid:
		return mkt == spec.MarketPerp
	default:
		return false
	}
}
