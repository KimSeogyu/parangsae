package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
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
	hStart, hEnd, err := validateCollectTargetFlags(&opt, logger)
	if err != nil {
		return nil, err
	}
	if err := validateCollectOutputFlags(&opt, logger); err != nil {
		return nil, err
	}
	bgnDate, endDate, err := parseCollectDateRange(opt, hStart, hEnd, logger)
	if err != nil {
		return nil, err
	}
	reg, err := loadCLIRegistry(opt.specDir, opt.specDirSet)
	if err != nil {
		logger.Error("load spec registry failed", "spec_dir", opt.specDir, "err", err)
		return nil, collectExitError{code: 2, err: err}
	}
	selection, err := parseCollectSelection(opt, logger)
	if err != nil {
		return nil, err
	}
	importedSeries, err := loadCollectSeriesCSV(opt, seriesCSVBounds{endDate: endDate, hStart: hStart, hEnd: hEnd}, logger)
	if err != nil {
		return nil, err
	}
	explicitSyms, explicitBoards, err := parseExplicitSymbolsFlag(opt.symbolsCSV, spec.MarketType(opt.marketType))
	if err != nil {
		logger.Error("invalid --symbols", "err", err)
		return nil, collectExitError{code: 2, err: err}
	}
	return finishBuildCollectState(collectBuildArgs{
		opt: opt, env: env, store: store, reg: reg, logger: logger,
		bgnDate: bgnDate, endDate: endDate, hStart: hStart, hEnd: hEnd,
		selection: selection, importedSeries: importedSeries,
		explicitSyms: explicitSyms, explicitBoards: explicitBoards,
	})
}

type collectBuildArgs struct {
	opt            collectOptions
	env            collectEnv
	store          *secrets.Store
	reg            *spec.Registry
	logger         *slog.Logger
	bgnDate        timeline.Date
	endDate        timeline.Date
	hStart         timeline.Date
	hEnd           timeline.Date
	selection      collectSelection
	importedSeries []timeline.SeriesPayload
	explicitSyms   []string
	explicitBoards map[string]spec.Board
}

func finishBuildCollectState(a collectBuildArgs) (*collectState, error) {
	explicitSymSet := make(map[string]bool, len(a.explicitSyms))
	for _, s := range a.explicitSyms {
		explicitSymSet[s] = true
	}
	var fileMarketMap map[string]marketMapEntry
	if strings.TrimSpace(a.opt.marketMapPath) != "" {
		var err error
		if fileMarketMap, err = loadMarketMapFile(a.opt.marketMapPath); err != nil {
			a.logger.Error("load --market-map failed", "err", err)
			return nil, collectExitError{code: 1, err: err}
		}
	}
	wantDataset := strings.TrimSpace(a.opt.outDir) != ""
	collectStartUs := a.env.clockMicros()
	return &collectState{
		opt: a.opt, env: a.env, store: a.store, registry: a.reg, logger: a.logger,
		bgnDate: a.bgnDate, endDate: a.endDate, holdoutStart: a.hStart, holdoutEnd: a.hEnd,
		collectStartUs: collectStartUs, lastFinalSession: lastFinalKRXSession(a.endDate, collectStartUs),
		dartBaseURL:   resolveCollectURL(a.env.dartBaseURL, a.store, "OPENDART_BASE_URL"),
		fchartBaseURL: resolveCollectURL(a.env.fchartBaseURL, a.store, "FCHART_BASE_URL"),
		explicitSyms:  a.explicitSyms, explicitSymSet: explicitSymSet, explicitBoards: a.explicitBoards,
		fileMarketMap: fileMarketMap, detailTypes: parseDetailTypes(a.opt.detailTy),
		wantDataset: wantDataset, wantDocs: a.opt.fetchDocs || wantDataset,
		wantCorpActions: a.opt.corpActions || wantDataset || a.selection.window.enabled(),
		importedSeries:  a.importedSeries, selection: a.selection,
		kisBarsBySym: make(map[string][]kis.DualDailyBar), fchartBarsBySym: make(map[string][]timeline.BarPayload),
		krxRawBarsBySym: make(map[string][]timeline.BarPayload), dartActionsBySym: make(map[string][]opendart.CorpActionEvent),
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
	if !cs.wantDataset {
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

func (cs *collectState) appendSymbolRecords(ctx context.Context, sym string, acc *streamCollectAcc) error {
	delist := cs.resolveSymbolDelistInfo(ctx, sym, acc.windowNearLive)
	if err := cs.requireFChartEvidence(sym); err != nil {
		return err
	}
	bars, corpRecs, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol: sym, board: cs.resolvedBoard[sym], fromDate: cs.bgnDate, toDate: cs.endDate,
		kisDualBars: cs.kisBarsBySym[sym], krxRawBars: cs.krxRawBarsBySym[sym],
		fchartBars: cs.fchartBarsBySym[sym], fchartCollectedOn: timeline.DateFromKSTMicros(cs.fchartRecBySym[sym].CollectedAtUs),
		dartActions: cs.dartActionsBySym[sym], delist: delist, spans: cs.requiredSpans(sym),
	})
	if err != nil {
		cs.logger.Error("reconcile symbol timeline failed", "symbol", sym, "err", err)
		return collectExitError{code: 1, err: err}
	}
	acc.reconciled[sym] = bars
	board := cs.resolvedBoard[sym]
	key := acc.interner.Intern(krxBoardInstrumentID(board, sym), board)
	acc.appendBarsAndCorpActions(appendSymbolArgs{sym: sym, key: key, bars: bars, corpRecs: corpRecs, bgnDate: cs.bgnDate, endDate: cs.endDate})
	return nil
}

type appendSymbolArgs struct {
	sym      string
	key      uint32
	bars     []timeline.BarPayload
	corpRecs []reconciledCorpAction
	bgnDate  timeline.Date
	endDate  timeline.Date
}

type streamCollectAcc struct {
	windowNearLive bool
	interner       spec.MutableInterner
	facts          []timeline.Fact
	quarantined    []forward.QuarantinedDisclosureMeta
	reconciled     map[string][]timeline.BarPayload
	delistAvail    map[string]timeline.UtcMicros
	seq            uint64
}

func (a *streamCollectAcc) nextSeq() uint64 {
	a.seq++
	return a.seq
}

func (a *streamCollectAcc) appendBarsAndCorpActions(in appendSymbolArgs) {
	for _, b := range in.bars {
		evUs, avUs := int64(b.Date.KSTMarketOpenMicros()), int64(b.Date.KSTMarketCloseMicros())
		ts := timeline.Timestamps{SourceEvent: evUs, SourceAvailable: avUs, LocalReceived: avUs, IngestSeq: a.nextSeq()}
		a.facts = append(a.facts, timeline.NewBarFact(ts, in.key, b))
	}
	for _, cr := range in.corpRecs {
		if cr.Date.Before(in.bgnDate) || cr.Date.After(in.endDate) {
			continue
		}
		evUs := int64(cr.Date.KSTMarketOpenMicros())
		ts := timeline.Timestamps{SourceEvent: evUs, SourceAvailable: evUs, LocalReceived: evUs, IngestSeq: a.nextSeq()}
		a.facts = append(a.facts, timeline.NewCorpActionFact(ts, in.key, cr.Payload))
		if cr.Payload.Kind == timeline.CorpActionDelist && timeline.UtcMicros(evUs) > a.delistAvail[in.sym] {
			a.delistAvail[in.sym] = timeline.UtcMicros(evUs)
		}
	}
}
