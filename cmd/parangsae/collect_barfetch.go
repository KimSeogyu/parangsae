package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/ingest/fchart"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

type barFetchOutcome int

const (
	barFetchCached barFetchOutcome = iota + 1
	barFetchEmpty
	barFetchFailed
	barFetchTimedOut
)

func (cs *collectState) newBarCacheRecord(spans []sessionSpan) barCacheRecord {
	return barCacheRecord{CollectedAtUs: cs.collectStartUs, From: cs.bgnDate, To: cs.endDate, Spans: spans}
}

func (cs *collectState) collectTimeoutError(ctx context.Context, stage string, done int) error {
	err := fmt.Errorf("collect %s stage exceeded --timeout=%s with %d/%d symbols cached under %s; rerun the same command to resume from the caches: %w", stage, cs.opt.timeout, done, len(cs.targetSyms), cs.opt.cacheDir, ctx.Err())
	cs.logger.Error("collect timed out", "stage", stage, "err", err)
	return collectExitError{code: 1, err: err}
}

func (cs *collectState) fetchFailureOutcome(ctx context.Context, msg, sym string, err error) barFetchOutcome {
	if ctx.Err() != nil {
		return barFetchTimedOut
	}
	cs.logger.Error(msg, "symbol", sym, "err", err)
	return barFetchFailed
}

func (cs *collectState) collectSymbolBars(ctx context.Context, stage string, fetch func(string) (barFetchOutcome, error)) (bool, error) {
	hadErr, done := false, 0
	for _, sym := range cs.targetSyms {
		outcome, err := fetch(sym)
		switch {
		case err != nil:
			return false, err
		case outcome == barFetchTimedOut:
			return false, cs.collectTimeoutError(ctx, stage, done)
		case outcome == barFetchFailed:
			hadErr = true
		case outcome == barFetchCached:
			done++
		}
	}
	return hadErr, nil
}

func (cs *collectState) kisCacheSources() []barCacheSource {
	if cs.selection.window.enabled() {
		return []barCacheSource{kisEventCacheSource, kisDualCacheSource}
	}
	return []barCacheSource{kisDualCacheSource}
}

func (cs *collectState) reuseCoveringKISCache(sym string) bool {
	spans := cs.requiredSpans(sym)
	for _, src := range cs.kisCacheSources() {
		cached, err := readBarCache(cs.opt.cacheDir, src, sym, kisDualBarDate)
		if err != nil {
			cs.logger.Info("kis dual cache not reusable; refetching", "symbol", sym, "err", err)
			continue
		}
		if cached == nil || !cached.record.holdsFinalSessions(spans) {
			continue
		}
		cs.kisBarsBySym[sym] = barsInSpans(cached.bars, kisDualBarDate, spans)
		cs.logger.Info("kis dual cache covers window; skipping fetch", "symbol", sym, "collected_at_us", int64(cached.record.CollectedAtUs))
		return true
	}
	return false
}

func (cs *collectState) storeFetchedKISBars(sym string, fetched []kis.DualDailyBar) (barFetchOutcome, error) {
	bars, unfinished := dropUnfinishedSessionBars(fetched, kisDualBarDate, cs.collectStartUs)
	if len(unfinished) > 0 {
		cs.logger.Warn("dropped kis dual bars of sessions not final at collection start", "symbol", sym, "dates", strings.Join(unfinished, ","))
	}
	if len(bars) == 0 {
		cs.logger.Info("kis dual returned 0 finished bars; any non-covering cache stays on disk unused", "symbol", sym)
		return barFetchEmpty, nil
	}
	cs.kisBarsBySym[sym] = bars
	record := cs.newBarCacheRecord(cs.eventSpans[sym])
	if err := writeBarCache(cs.opt.cacheDir, cs.kisCacheSources()[0], sym, barCache[kis.DualDailyBar]{bars: bars, record: record}); err != nil {
		cs.logger.Error("write kis dual failed", "symbol", sym, "err", err)
		return barFetchFailed, collectExitError{code: 1, err: err}
	}
	cs.logger.Info("kis dual bars saved", "symbol", sym, "bars", len(bars))
	return barFetchCached, nil
}

func (cs *collectState) fetchKISSymbol(ctx context.Context, kc *kis.QuoteClient, sym string) (barFetchOutcome, error) {
	if cs.reuseCoveringKISCache(sym) {
		return barFetchCached, nil
	}
	var fetched []kis.DualDailyBar
	for _, span := range cs.fetchSpans(sym) {
		bars, err := kc.FetchDailyDualOHLCV(ctx, kis.DualOHLCVRequest{
			Symbol: sym, Board: cs.resolvedBoard[sym], FromDate: span.From, ToDate: span.To,
		})
		if err != nil {
			return cs.fetchFailureOutcome(ctx, "kis dual fetch failed", sym, err), nil
		}
		fetched = append(fetched, bars...)
	}
	return cs.storeFetchedKISBars(sym, fetched)
}

func (cs *collectState) fetchKISBars(ctx context.Context) (bool, error) {
	if !cs.opt.useKIS || len(cs.targetSyms) == 0 {
		return false, cs.loadAllCachedKISBars()
	}
	kc, err := cs.getKISClient()
	if err != nil {
		cs.logger.Error("init kis client failed", "err", err)
		return false, collectExitError{code: 1, err: err}
	}
	return cs.collectSymbolBars(ctx, "kis", func(sym string) (barFetchOutcome, error) {
		return cs.fetchKISSymbol(ctx, kc, sym)
	})
}

func (cs *collectState) loadCoveringKISCache(sym string) error {
	spans := cs.requiredSpans(sym)
	var stale []string
	for _, src := range cs.kisCacheSources() {
		cached, err := readBarCache(cs.opt.cacheDir, src, sym, kisDualBarDate)
		if err != nil {
			cs.logger.Error("read kis dual cache failed", "symbol", sym, "err", err)
			return collectExitError{code: 1, err: err}
		}
		if cached == nil {
			continue
		}
		if cached.record.holdsFinalSessions(spans) {
			cs.kisBarsBySym[sym] = barsInSpans(cached.bars, kisDualBarDate, spans)
			return nil
		}
		stale = append(stale, fmt.Sprintf("%s cache collected at %d us holds %s", src.dir, int64(cached.record.CollectedAtUs), formatSpans(cached.record.heldSpans())))
	}
	if len(stale) == 0 {
		return nil
	}
	err := fmt.Errorf("%w: %s %s, not final sessions %s; refetch it with --kis", ErrBarCacheWindowNotCovered, sym, strings.Join(stale, " and "), formatSpans(spans))
	cs.logger.Error("kis dual cache does not cover window", "symbol", sym, "err", err)
	return collectExitError{code: 1, err: err}
}

func (cs *collectState) loadAllCachedKISBars() error {
	if !cs.wantDataset {
		return nil
	}
	for _, sym := range cs.targetSyms {
		if err := cs.loadCoveringKISCache(sym); err != nil {
			return err
		}
	}
	return nil
}

func (cs *collectState) loadCachedFChartBars(sym string) error {
	cached, err := readBarCache(cs.opt.cacheDir, fchartCacheSource, sym, marketBarDate)
	if err != nil {
		cs.logger.Error("read fchart cache failed", "symbol", sym, "err", err)
		return collectExitError{code: 1, err: err}
	}
	if cached != nil {
		cs.fchartBarsBySym[sym], cs.fchartRecBySym[sym] = cached.bars, cached.record
	}
	return nil
}

func (cs *collectState) loadAllCachedFChartBars() error {
	if !cs.wantDataset || cs.selection.window.enabled() {
		return nil
	}
	for _, sym := range cs.targetSyms {
		if err := cs.loadCachedFChartBars(sym); err != nil {
			return err
		}
	}
	return nil
}

func (cs *collectState) logNormalizedFChartRows(sym string, normalized []fchart.NormalizedRow) {
	if len(normalized) == 0 {
		return
	}
	dates := make([]string, 0, len(normalized))
	for _, n := range normalized {
		dates = append(dates, n.Date.ISO()+":"+n.Field)
	}
	cs.logger.Warn("fchart adjusted OHLC rounding drift normalized within one tick", "symbol", sym, "rows", len(normalized), "dates", strings.Join(dates, ","))
}

func (cs *collectState) fetchFChartSymbol(ctx context.Context, fc *fchart.Client, sym string) (barFetchOutcome, error) {
	fetched, normalized, err := fc.FetchDailyAdjustedReport(ctx, fchart.DailyFetchRequest{
		Symbol: sym, Board: cs.resolvedBoard[sym], Count: 4000, Window: fchart.DateWindow{From: cs.bgnDate, Through: cs.endDate},
	})
	if err != nil {
		return cs.fetchFailureOutcome(ctx, "fchart fetch failed", sym, err), nil
	}
	cs.logNormalizedFChartRows(sym, normalized)
	bars, unfinished := dropUnfinishedSessionBars(fetched, marketBarDate, cs.collectStartUs)
	if len(unfinished) > 0 {
		cs.logger.Warn("dropped fchart bars of sessions not final at collection start", "symbol", sym, "dates", strings.Join(unfinished, ","))
	}
	if len(bars) == 0 {
		if err := cs.loadCachedFChartBars(sym); err != nil {
			return barFetchFailed, err
		}
		cs.logger.Info("fchart returned 0 finished bars; preserving existing cache", "symbol", sym)
		return barFetchEmpty, nil
	}
	cs.fchartBarsBySym[sym], cs.fchartRecBySym[sym] = bars, cs.newBarCacheRecord(nil)
	if err := writeBarCache(cs.opt.cacheDir, fchartCacheSource, sym, barCache[timeline.BarPayload]{bars: bars, record: cs.fchartRecBySym[sym]}); err != nil {
		cs.logger.Error("write fchart failed", "symbol", sym, "err", err)
		return barFetchFailed, collectExitError{code: 1, err: err}
	}
	cs.logger.Info("fchart bars saved", "symbol", sym, "bars", len(bars))
	return barFetchCached, nil
}

func (cs *collectState) fetchFChartBars(ctx context.Context) (bool, error) {
	if !cs.opt.useFChart || len(cs.targetSyms) == 0 {
		return false, cs.loadAllCachedFChartBars()
	}
	fc := fchart.New(cs.fchartBaseURL)
	return cs.collectSymbolBars(ctx, "fchart", func(sym string) (barFetchOutcome, error) {
		return cs.fetchFChartSymbol(ctx, fc, sym)
	})
}
