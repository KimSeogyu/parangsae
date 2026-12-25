package main

import (
	"context"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func runMultiSleeveLive(ctx context.Context, f liveFlags, rc liveRunCtx) int {
	doc, err := execution.ParseSleevesConfig(f.sleevesConfig, spec.Realm{})
	if err != nil {
		rc.logger.Error("invalid --sleeves-config", "err", err)
		return 2
	}
	if !validateMultiSleeveDoc(f, rc, doc) {
		return 2
	}
	metaMap, agg, ok := buildMultiSleeveMeta(rc, doc)
	if !ok {
		return 2
	}
	pf, err := buildLivePortFactory(portBuildOpts{
		env: rc.env, reg: rc.reg, specDir: rc.specDir, realmRoot: f.realmRoot, cacheDir: f.cacheDir,
		barInterval: f.barInterval, pollInterval: f.pollInterval, pollTimeout: f.pollTimeout,
		once: f.once, universe: agg.universe, boards: agg.boards, detailTypes: agg.detailTypes,
	})
	if err != nil {
		rc.logger.Error("configure multi-sleeve ports failed", "err", err)
		return 2
	}
	cfg := execution.MultiSleeveLiveConfig{
		Realm: doc.Realm, RealmRoot: f.realmRoot, SpecDir: rc.specDir, Registry: rc.reg,
		SleevesConfigPath: f.sleevesConfig, CacheDir: strings.TrimSpace(f.cacheDir),
		StrategyMeta: metaMap, CashTolerance: rc.cashTol, PollInterval: f.pollInterval,
		PollTimeout: f.pollTimeout, Once: f.once, BootstrapFromBroker: f.bootstrapFromBroker,
		ResetHalt: f.resetHalt, PortFactory: pf,
		AlertSink: resolveLiveAlertSink(rc.env, f.realmRoot, rc.mode),
	}
	return logLiveOutcome(rc.logger, execution.RunLiveMultiSleeve(ctx, cfg))
}

func validateMultiSleeveDoc(f liveFlags, rc liveRunCtx, doc execution.SleevesConfigDoc) bool {
	if doc.Realm.VenueID != spec.VenueIDKRX || doc.Realm.Env != rc.mode {
		rc.logger.Error("--sleeves-config realm must match KRX and --mode", "realm", doc.Realm.String(), "mode", rc.mode)
		return false
	}
	if v := strings.TrimSpace(f.venue); v != "" && spec.VenueID(v) != doc.Realm.VenueID {
		rc.logger.Error("--venue mismatches --sleeves-config realm", "venue", v, "realm", doc.Realm.String())
		return false
	}
	if f.accountSet && strings.TrimSpace(f.account) != doc.Realm.AccountID {
		rc.logger.Error("--account mismatches --sleeves-config realm", "account", f.account, "realm", doc.Realm.String())
		return false
	}
	if rc.mode == spec.EnvLive && !f.confirmLive {
		rc.logger.Error("--mode=live requires --confirm-live")
		return false
	}
	return true
}

type multiSleeveAgg struct {
	universe    []spec.InstrumentID
	boards      map[spec.InstrumentID]spec.Board
	detailTypes []string
	seenID      map[spec.InstrumentID]bool
	seenDT      map[string]bool
}

func buildMultiSleeveMeta(rc liveRunCtx, doc execution.SleevesConfigDoc) (map[string]execution.StrategyRuntimeMeta, multiSleeveAgg, bool) {
	meta := make(map[string]execution.StrategyRuntimeMeta, len(doc.Sleeves))
	agg := multiSleeveAgg{
		boards: make(map[spec.InstrumentID]spec.Board),
		seenID: make(map[spec.InstrumentID]bool),
		seenDT: make(map[string]bool),
	}
	for _, entry := range doc.Sleeves {
		if !validateAndAddSleeveMeta(entry, rc, meta) {
			return nil, multiSleeveAgg{}, false
		}
		mergeSleeveAggregate(&agg, entry)
	}
	return meta, agg, true
}

func mergeSleeveAggregate(agg *multiSleeveAgg, entry execution.SleeveConfigEntry) {
	for k, b := range entry.Boards {
		if id, err := spec.ParseInstrumentID(k); err == nil {
			agg.boards[id] = b
		}
	}
	for _, id := range entry.Universe {
		if !agg.seenID[id] {
			agg.seenID[id] = true
			agg.universe = append(agg.universe, id)
		}
	}
	for _, dt := range entry.DetailTy {
		if t := strings.TrimSpace(dt); t != "" && !agg.seenDT[t] {
			agg.seenDT[t] = true
			agg.detailTypes = append(agg.detailTypes, t)
		}
	}
}

func validateAndAddSleeveMeta(entry execution.SleeveConfigEntry, rc liveRunCtx, meta map[string]execution.StrategyRuntimeMeta) bool {
	if entry.TrialLogPath != "" && entry.ReceiptPath == "" {
		rc.logger.Error("sleeve trial_log_path requires receipt_path", "sleeve_id", entry.SleeveID)
		return false
	}
	if rc.mode == spec.EnvLive && (entry.ReceiptPath == "" || entry.ReportingCurrency == "" || entry.MaxOrderNotional.Amount.Sign() <= 0 || entry.MaxDailyLoss.Amount.Sign() <= 0) {
		rc.logger.Error("--mode=live sleeve requires receipt_path, reporting_currency, max_order_notional, and max_daily_loss", "sleeve_id", entry.SleeveID)
		return false
	}
	desc, ok := lookupStrategyByID(entry.StrategyID)
	if !ok {
		rc.logger.Error("unknown strategy_id in sleeve", "sleeve_id", entry.SleeveID, "strategy_id", entry.StrategyID)
		return false
	}
	codeSHA, ok := strategyCodeSHA256(desc.StrategyID)
	if !ok {
		rc.logger.Error("missing code version for sleeve strategy", "strategy_id", desc.StrategyID)
		return false
	}
	meta[desc.StrategyID] = execution.StrategyRuntimeMeta{
		Factory:          desc.Factory,
		AssetClass:       desc.AssetClass,
		SelectsByFilings: desc.SelectsByFilings,
		Expected:         forward.ExpectedCodeVersions{Court: forward.CourtCodeVersion, Strategy: codeSHA},
	}
	return true
}
