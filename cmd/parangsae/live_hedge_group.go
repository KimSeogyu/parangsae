package main

import (
	"context"
	"log/slog"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/hlmargin"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type groupPortMaps struct {
	universes map[spec.Realm][]spec.InstrumentID
	boards    map[spec.Realm]map[spec.InstrumentID]spec.Board
}

func buildGroupPortMaps(legs []execution.HedgeGroupLegConfig) groupPortMaps {
	m := groupPortMaps{
		universes: make(map[spec.Realm][]spec.InstrumentID),
		boards:    make(map[spec.Realm]map[spec.InstrumentID]spec.Board),
	}
	seenByRealm := make(map[spec.Realm]map[spec.InstrumentID]bool)
	for _, leg := range legs {
		if seenByRealm[leg.Realm] == nil {
			seenByRealm[leg.Realm] = make(map[spec.InstrumentID]bool)
			m.boards[leg.Realm] = make(map[spec.InstrumentID]spec.Board)
		}
		if !seenByRealm[leg.Realm][leg.InstrumentID] {
			seenByRealm[leg.Realm][leg.InstrumentID] = true
			m.universes[leg.Realm] = append(m.universes[leg.Realm], leg.InstrumentID)
		}
		board := leg.Board
		if board == "" {
			board = defaultBoardForMarket(leg.InstrumentID.VenueID, leg.InstrumentID.MarketType)
		}
		if board != "" {
			m.boards[leg.Realm][leg.InstrumentID] = board
		}
	}
	return m
}

func runHedgeGroupLive(ctx context.Context, f liveFlags, rc liveRunCtx) int {
	doc, err := execution.ParseHedgeGroupConfig(f.hedgeGroupConfig, rc.mode)
	if err != nil {
		rc.logger.Error("invalid --hedge-group-config", "err", err)
		return 2
	}
	maps := buildGroupPortMaps(doc.Legs)
	pf, err := buildLivePortFactory(portBuildOpts{
		env: rc.env, reg: rc.reg, specDir: rc.specDir, realmRoot: f.realmRoot,
		barInterval: doc.BarInterval, pollInterval: f.pollInterval, pollTimeout: f.pollTimeout,
		once: f.once, realmUniverses: maps.universes, realmBoards: maps.boards,
	})
	if err != nil {
		rc.logger.Error("configure hedge-group ports failed", "err", err)
		return 2
	}
	if f.dissolve {
		err = execution.DissolveHedgeGroup(ctx, execution.DissolveConfig{
			Env: rc.mode, RealmRoot: f.realmRoot, SpecDir: rc.specDir, Registry: rc.reg,
			HedgeGroupPath: f.hedgeGroupConfig, PortFactory: pf,
		})
		return logLiveOutcome(rc.logger, err)
	}
	cfg, ok := buildHedgeGroupLiveConfig(f, rc, doc, pf)
	if !ok {
		return 2
	}
	return logLiveOutcome(rc.logger, execution.RunLiveHedgeGroup(ctx, cfg))
}

func buildHedgeGroupLiveConfig(f liveFlags, rc liveRunCtx, doc execution.HedgeGroupConfigDoc, pf execution.PortFactory) (execution.HedgeGroupLiveConfig, bool) {
	if strings.TrimSpace(f.strategyName) == "" {
		rc.logger.Error("--hedge-group-config requires --strategy")
		return execution.HedgeGroupLiveConfig{}, false
	}
	if strings.TrimSpace(f.trialLogPath) != "" && strings.TrimSpace(f.receiptPath) == "" {
		rc.logger.Error("--trial-log requires --receipt")
		return execution.HedgeGroupLiveConfig{}, false
	}
	if rc.mode == spec.EnvLive && (!f.confirmLive || strings.TrimSpace(f.receiptPath) == "") {
		rc.logger.Error("--mode=live with --hedge-group-config requires --confirm-live and --receipt")
		return execution.HedgeGroupLiveConfig{}, false
	}
	desc, ok := lookupStrategyByCLIKey(f.strategyName)
	if !ok {
		rc.logger.Error("unknown --strategy", "strategy", f.strategyName)
		return execution.HedgeGroupLiveConfig{}, false
	}
	if !strategyMatchesHedgeGroup(desc.AssetClass, doc) {
		rc.logger.Error("strategy asset_class mismatches hedge group legs", "strategy", desc.CLIKey, "asset_class", desc.AssetClass)
		return execution.HedgeGroupLiveConfig{}, false
	}
	codeSHA, ok := strategyCodeSHA256(desc.StrategyID)
	if !ok {
		rc.logger.Error("missing code version for strategy", "strategy_id", desc.StrategyID)
		return execution.HedgeGroupLiveConfig{}, false
	}
	provs, ok := resolveLiveProviders(desc, hedgeGroupHasVenue(doc, spec.VenueIDHyperliquid), rc.logger)
	if !ok {
		return execution.HedgeGroupLiveConfig{}, false
	}
	return execution.HedgeGroupLiveConfig{
		Env: rc.mode, RealmRoot: f.realmRoot, SpecDir: rc.specDir, Registry: rc.reg,
		HedgeGroupPath: f.hedgeGroupConfig, StrategyID: desc.StrategyID,
		AssetClass: desc.AssetClass, SelectsByFilings: desc.SelectsByFilings,
		StrategyFactory: desc.Factory, AssetSpecProvider: provs.assetProv, PositionRiskRules: provs.positionRules,
		ExpectedVersions: forward.ExpectedCodeVersions{Court: forward.CourtCodeVersion, Strategy: codeSHA, AssetSpec: provs.expectedAssetSHA},
		ReceiptPath:      strings.TrimSpace(f.receiptPath), TrialLogPath: strings.TrimSpace(f.trialLogPath),
		CashTolerance: rc.cashTol, PollInterval: f.pollInterval, PollTimeout: f.pollTimeout,
		Once: f.once, BootstrapFromBroker: f.bootstrapFromBroker, ResetHalt: f.resetHalt,
		PortFactory: pf, AlertSink: resolveLiveAlertSink(rc.env, f.realmRoot, rc.mode),
	}, true
}

func hedgeGroupHasVenue(doc execution.HedgeGroupConfigDoc, venue spec.VenueID) bool {
	for _, leg := range doc.Legs {
		if leg.Realm.VenueID == venue {
			return true
		}
	}
	return false
}

func strategyMatchesHedgeGroup(ac spec.AssetClass, doc execution.HedgeGroupConfigDoc) bool {
	for _, leg := range doc.Legs {
		if !strategyMatchesVenue(ac, leg.Realm.VenueID) {
			return false
		}
	}
	return true
}

type resolvedLiveProviders struct {
	assetProv        spec.AssetSpecProvider
	positionRules    []spec.PositionRiskRule
	expectedAssetSHA string
}

func resolveLiveProviders(desc strategyDescriptor, hasHyperliquid bool, logger *slog.Logger) (resolvedLiveProviders, bool) {
	stratProv, ok := loadLiveAssetSpecProvider(desc, logger)
	if !ok {
		return resolvedLiveProviders{}, false
	}
	var expectedAssetSHA string
	if stratProv != nil {
		expectedAssetSHA = stratProv.AssetSpecCodeSHA256()
	}
	assetProv := stratProv
	if hasHyperliquid {
		assetProv, ok = withHyperliquidMarginProvider(stratProv, logger)
		if !ok {
			return resolvedLiveProviders{}, false
		}
	}
	var posRules []spec.PositionRiskRule
	if assetProv != nil {
		posRules = assetProv.PositionRiskRules()
	}
	return resolvedLiveProviders{
		assetProv:        assetProv,
		positionRules:    posRules,
		expectedAssetSHA: expectedAssetSHA,
	}, true
}

func withHyperliquidMarginProvider(stratProv spec.AssetSpecProvider, logger *slog.Logger) (spec.AssetSpecProvider, bool) {
	hlProv := hlmargin.NewProvider()
	if stratProv == nil {
		return hlProv, true
	}
	if stratProv.MarginRules()[spec.VenueIDHyperliquid] != nil {
		return stratProv, true
	}
	combined, err := spec.CombineAssetSpecProviders(stratProv, hlProv)
	if err != nil {
		logger.Error("combine asset spec providers failed", "err", err)
		return nil, false
	}
	return combined, true
}
