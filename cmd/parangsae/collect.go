package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func runCollect(args []string) int {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	err := runCollectWithEnv(args, collectEnv{store: secrets.Load()}, logger)
	if err == nil {
		return 0
	}
	var exitErr collectExitError
	if errors.As(err, &exitErr) {
		return exitErr.code
	}
	return 1
}

func initCollectState(args []string, env collectEnv, logger *slog.Logger) (*collectState, bool, error) {
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(os.Stderr, nil))
	}
	store := env.store
	if store == nil {
		store = secrets.Load()
	}
	opt, err := parseCollectFlags(args)
	if err != nil {
		return nil, false, err
	}
	if opt.checkCreds {
		raw, mErr := json.MarshalIndent(buildCredReport(store), "", "  ")
		if mErr != nil {
			logger.Error("marshal credential diagnostics failed", "err", mErr)
			return nil, false, collectExitError{code: 1, err: mErr}
		}
		fmt.Println(string(raw))
		return nil, true, nil
	}
	cs, err := buildCollectState(opt, env, store, logger)
	return cs, false, err
}

func parseCollectDateRange(opt collectOptions, holdoutCutoff timeline.Date, logger *slog.Logger) (timeline.Date, timeline.Date, error) {
	if opt.timeout <= 0 {
		err := fmt.Errorf("invalid --timeout %s: must be > 0", opt.timeout)
		logger.Error("invalid --timeout", "err", err)
		return timeline.Date{}, timeline.Date{}, collectExitError{code: 2, err: err}
	}
	endDate, err := timeline.ParseDate(opt.end)
	if err != nil {
		logger.Error("invalid --to date", "err", err)
		return timeline.Date{}, timeline.Date{}, collectExitError{code: 2, err: err}
	}
	if !opt.allowHoldout && endDate.After(holdoutCutoff) {
		err := fmt.Errorf("refusing holdout collection without --allow-holdout: to=%s", opt.end)
		logger.Error("refusing holdout collection without --allow-holdout", "to", opt.end)
		return timeline.Date{}, timeline.Date{}, collectExitError{code: 2, err: err}
	}
	bgnDate, err := timeline.ParseDate(opt.bgn)
	if err != nil {
		logger.Error("invalid --from date", "err", err)
		return timeline.Date{}, timeline.Date{}, collectExitError{code: 2, err: err}
	}
	if bgnDate.After(endDate) {
		err := fmt.Errorf("--from %s is after --to %s", bgnDate.ISO(), endDate.ISO())
		logger.Error("invalid date range", "err", err)
		return timeline.Date{}, timeline.Date{}, collectExitError{code: 2, err: err}
	}
	return bgnDate, endDate, nil
}

func resolveCollectURL(override string, store *secrets.Store, key string) string {
	if override != "" {
		return override
	}
	if res, ok := store.Lookup(key); ok {
		return res.Value
	}
	return ""
}

func buildCollectState(opt collectOptions, env collectEnv, store *secrets.Store, logger *slog.Logger) (*collectState, error) {
	holdoutCutoff := timeline.MakeDate(2024, time.December, 31)
	bgnDate, endDate, err := parseCollectDateRange(opt, holdoutCutoff, logger)
	if err != nil {
		return nil, err
	}
	selection, err := parseCollectSelection(opt, logger)
	if err != nil {
		return nil, err
	}
	importedSeries, err := loadCollectSeriesCSV(opt, holdoutCutoff, logger)
	if err != nil {
		return nil, err
	}
	explicitSyms, explicitMkts, err := parseExplicitSymbolsFlag(opt.symbolsCSV)
	if err != nil {
		logger.Error("invalid --symbols", "err", err)
		return nil, collectExitError{code: 2, err: err}
	}
	explicitSymSet := make(map[string]bool, len(explicitSyms))
	for _, s := range explicitSyms {
		explicitSymSet[s] = true
	}
	var fileMarketMap map[string]marketMapEntry
	if strings.TrimSpace(opt.marketMapPath) != "" {
		if fileMarketMap, err = loadMarketMapFile(opt.marketMapPath); err != nil {
			logger.Error("load --market-map failed", "err", err)
			return nil, collectExitError{code: 1, err: err}
		}
	}
	wantStream := strings.TrimSpace(opt.streamOut) != ""
	collectStartUs := env.clockMicros()
	return &collectState{
		opt: opt, env: env, store: store, logger: logger, bgnDate: bgnDate, endDate: endDate,
		collectStartUs: collectStartUs, lastFinalSession: lastFinalKRXSession(endDate, collectStartUs),
		holdoutCutoff: holdoutCutoff, dartBaseURL: resolveCollectURL(env.dartBaseURL, store, "OPENDART_BASE_URL"),
		fchartBaseURL: resolveCollectURL(env.fchartBaseURL, store, "FCHART_BASE_URL"),
		explicitSyms:  explicitSyms, explicitSymSet: explicitSymSet, explicitMkts: explicitMkts,
		fileMarketMap: fileMarketMap, detailTypes: parseDetailTypes(opt.detailTy),
		wantStream: wantStream, wantDocs: opt.fetchDocs || wantStream,
		wantCorpActions: opt.corpActions || wantStream || selection.window.enabled(), importedSeries: importedSeries,
		selection:    selection,
		kisBarsBySym: make(map[string][]kis.DualDailyBar), fchartBarsBySym: make(map[string][]pit.MarketBar),
		krxRawBarsBySym: make(map[string][]pit.MarketBar), dartActionsBySym: make(map[string][]opendart.CorpActionEvent),
		dartActionsOK: make(map[string]bool), fchartRecBySym: make(map[string]barCacheRecord),
	}, nil
}

func runCollectWithEnv(args []string, env collectEnv, logger *slog.Logger) error {
	cs, done, err := initCollectState(args, env, logger)
	if err != nil || done {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), cs.opt.timeout)
	defer cancel()
	if cs.opt.useKIS {
		if _, err := cs.getKISClient(); err != nil {
			cs.logger.Error("init kis client failed", "err", err)
			return collectExitError{code: 1, err: err}
		}
	}
	allItems, err := cs.fetchDARTLists(ctx)
	if err != nil {
		return err
	}
	cs.classifyDARTFilings(allItems)
	if err := cs.resolveSymbolMarkets(ctx); err != nil {
		return err
	}
	if err := cs.fetchAndLinkDocs(ctx); err != nil {
		return err
	}
	if err := cs.collectBarsAndActions(ctx); err != nil {
		return err
	}
	if !cs.wantStream {
		return nil
	}
	return cs.writeCollectStream(ctx)
}

func (cs *collectState) collectBarsAndActions(ctx context.Context) error {
	if !cs.selection.window.enabled() {
		if err := cs.collectBars(ctx); err != nil {
			return err
		}
		return cs.fetchCorpActions(ctx)
	}
	if err := cs.fetchCorpActions(ctx); err != nil {
		return err
	}
	if err := cs.planEventWindows(); err != nil {
		return err
	}
	return cs.collectBars(ctx)
}

func (cs *collectState) collectBars(ctx context.Context) error {
	kisErr, err := cs.fetchKISBars(ctx)
	if err != nil {
		return err
	}
	fcErr, err := cs.fetchFChartBars(ctx)
	if err != nil {
		return err
	}
	if kisErr || fcErr {
		return collectExitError{code: 1, err: fmt.Errorf("one or more bar collection requests failed")}
	}
	return cs.loadKRXRawCSVBars()
}

type delistDateWindow struct {
	endDate     timeline.Date
	tLast       timeline.Date
	windowFinal timeline.Date
}

func lookupDelistFromMap(entry marketMapEntry, ok bool, win delistDateWindow) DelistInfo {
	if !ok || !entry.HasDelist {
		return DelistInfo{}
	}
	if !entry.DelistDate.IsZero() {
		if !entry.DelistDate.After(win.endDate) {
			return DelistInfo{IsDelisted: true, DelistDate: entry.DelistDate, CashPerShare: entry.CashPerShare}
		}
		return DelistInfo{}
	}
	if entry.IsDelisted && !win.tLast.IsZero() && win.tLast.Before(win.windowFinal) {
		return DelistInfo{IsDelisted: true, CashPerShare: entry.CashPerShare}
	}
	return DelistInfo{}
}

func lastActiveSymbolDate(kisBars []kis.DualDailyBar, krxBars, fcBars []pit.MarketBar) timeline.Date {
	switch {
	case len(kisBars) > 0:
		return lastActiveKISDualBarDate(kisBars)
	case len(krxBars) > 0:
		return lastActiveBarDate(krxBars)
	case len(fcBars) > 0:
		return lastActiveBarDate(fcBars)
	default:
		return timeline.Date{}
	}
}

func (cs *collectState) appendSymbolRecords(ctx context.Context, sym string, acc *streamCollectAcc) error {
	delist := cs.resolveSymbolDelistInfo(ctx, sym, acc.windowNearLive)
	if err := cs.requireFChartEvidence(sym); err != nil {
		return err
	}
	bars, corpRecs, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol: sym, market: cs.resolvedMarket[sym], fromDate: cs.bgnDate, toDate: cs.endDate,
		kisDualBars: cs.kisBarsBySym[sym], krxRawBars: cs.krxRawBarsBySym[sym],
		fchartBars: cs.fchartBarsBySym[sym], fchartCollectedOn: timeline.DateFromKSTMicros(cs.fchartRecBySym[sym].CollectedAtUs),
		dartActions: cs.dartActionsBySym[sym], delist: delist, spans: cs.requiredSpans(sym),
	})
	if err != nil {
		cs.logger.Error("reconcile symbol timeline failed", "symbol", sym, "err", err)
		return collectExitError{code: 1, err: err}
	}
	acc.reconciled[sym] = bars
	for _, b := range bars {
		rec, err := streamjsonl.BarRecord(b)
		if err != nil {
			return collectExitError{code: 1, err: err}
		}
		acc.records = append(acc.records, rec)
	}
	for _, cr := range corpRecs {
		if cr.Date.Before(cs.bgnDate) || cr.Date.After(cs.endDate) {
			continue
		}
		acc.records = append(acc.records, cr)
		if cr.CorpAction != nil && cr.CorpAction.ActionKind == "DELIST" && cr.AvailableTs.Micros() > acc.delistAvail[sym] {
			acc.delistAvail[sym] = cr.AvailableTs.Micros()
		}
	}
	return nil
}

type streamCollectAcc struct {
	windowNearLive bool
	records        []streamjsonl.Record
	reconciled     map[string][]pit.MarketBar
	delistAvail    map[string]timeline.UtcMicros
}
