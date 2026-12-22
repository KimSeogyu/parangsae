package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"parangsae/internal/broker/kis"
	"parangsae/internal/forward"
	"parangsae/internal/ingest/fchart"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

func readCachedKISDualBarsIfPresent(path string) ([]kis.DualDailyBar, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var bars []kis.DualDailyBar
	if err := json.Unmarshal(raw, &bars); err != nil {
		return nil, err
	}
	return bars, nil
}

func readCachedBarsIfPresent(path string) ([]pit.MarketBar, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var bars []pit.MarketBar
	if err := json.Unmarshal(raw, &bars); err != nil {
		return nil, err
	}
	return bars, nil
}

func (cs *collectState) loadCachedKISBar(sym string) {
	cachePath := filepath.Join(cs.opt.outDir, "kis_dual", sym+".json")
	cached, err := readCachedKISDualBarsIfPresent(cachePath)
	if err != nil {
		cs.logger.Warn("read kis dual cache failed", "symbol", sym, "path", cachePath, "err", err)
		return
	}
	if len(cached) > 0 {
		cs.kisBarsBySym[sym] = cached
	}
}

func (cs *collectState) saveKISBars(sym string, bars []kis.DualDailyBar) error {
	cs.kisBarsBySym[sym] = bars
	raw, err := json.Marshal(bars)
	if err != nil {
		return collectExitError{code: 1, err: err}
	}
	cachePath := filepath.Join(cs.opt.outDir, "kis_dual", sym+".json")
	if err := forward.WriteFileAtomic(cachePath, raw, 0o600); err != nil {
		cs.logger.Error("write kis dual failed", "symbol", sym, "err", err)
		return collectExitError{code: 1, err: err}
	}
	cs.logger.Info("kis dual bars saved", "symbol", sym, "bars", len(bars))
	return nil
}

func (cs *collectState) fetchKISBars(ctx context.Context) (bool, error) {
	if !cs.opt.useKIS || len(cs.targetSyms) == 0 {
		cs.loadAllCachedKISBars()
		return false, nil
	}
	kc, err := cs.getKISClient()
	if err != nil {
		cs.logger.Error("init kis client failed", "err", err)
		return false, collectExitError{code: 1, err: err}
	}
	hadErr := false
	for _, sym := range cs.targetSyms {
		bars, fErr := kc.FetchDailyDualOHLCV(ctx, kis.DualOHLCVRequest{
			Symbol: sym, Market: cs.resolvedMarket[sym], FromDate: cs.bgnDate, ToDate: cs.endDate,
		})
		if fErr != nil {
			cs.logger.Error("kis dual fetch failed", "symbol", sym, "err", fErr)
			hadErr = true
			continue
		}
		if len(bars) == 0 {
			cs.loadCachedKISBar(sym)
			cs.logger.Info("kis dual returned 0 bars; preserving existing cache", "symbol", sym)
			continue
		}
		if err := cs.saveKISBars(sym, bars); err != nil {
			return false, err
		}
	}
	return hadErr, nil
}

func (cs *collectState) loadAllCachedKISBars() {
	if !cs.wantStream {
		return
	}
	for _, sym := range cs.targetSyms {
		cs.loadCachedKISBar(sym)
	}
}

func (cs *collectState) loadCachedFChartBar(sym string) {
	cachePath := filepath.Join(cs.opt.outDir, "fchart", sym+".json")
	cached, err := readCachedBarsIfPresent(cachePath)
	if err != nil {
		cs.logger.Warn("read fchart cache failed", "symbol", sym, "path", cachePath, "err", err)
		return
	}
	if len(cached) > 0 {
		cs.fchartBarsBySym[sym] = cached
	}
}

func (cs *collectState) saveFChartBars(sym string, bars []pit.MarketBar) error {
	cs.fchartBarsBySym[sym] = bars
	raw, err := json.Marshal(bars)
	if err != nil {
		return collectExitError{code: 1, err: err}
	}
	cachePath := filepath.Join(cs.opt.outDir, "fchart", sym+".json")
	if err := forward.WriteFileAtomic(cachePath, raw, 0o600); err != nil {
		cs.logger.Error("write fchart failed", "symbol", sym, "err", err)
		return collectExitError{code: 1, err: err}
	}
	cs.logger.Info("fchart bars saved", "symbol", sym, "bars", len(bars))
	return nil
}

func (cs *collectState) loadAllCachedFChartBars() {
	if !cs.wantStream {
		return
	}
	for _, sym := range cs.targetSyms {
		cs.loadCachedFChartBar(sym)
	}
}

func (cs *collectState) fetchFChartBars(ctx context.Context) (bool, error) {
	if !cs.opt.useFChart || len(cs.targetSyms) == 0 {
		cs.loadAllCachedFChartBars()
		return false, nil
	}
	fc := fchart.New(cs.fchartBaseURL)
	hadErr := false
	for _, sym := range cs.targetSyms {
		bars, fErr := fc.FetchDailyAdjusted(ctx, fchart.DailyFetchRequest{
			Symbol: sym, Market: cs.resolvedMarket[sym], Count: 4000, MaxDate: cs.endDate,
		})
		if fErr != nil {
			cs.logger.Error("fchart fetch failed", "symbol", sym, "err", fErr)
			hadErr = true
			continue
		}
		if len(bars) == 0 {
			cs.loadCachedFChartBar(sym)
			cs.logger.Info("fchart returned 0 bars; preserving existing cache", "symbol", sym)
			continue
		}
		if err := cs.saveFChartBars(sym, bars); err != nil {
			return false, err
		}
	}
	return hadErr, nil
}

func (cs *collectState) loadKRXRawCSVBars() error {
	if strings.TrimSpace(cs.opt.krxRawDir) == "" || len(cs.targetSyms) == 0 {
		return nil
	}
	for _, sym := range cs.targetSyms {
		csvPath := filepath.Join(cs.opt.krxRawDir, sym+".csv")
		if _, statErr := os.Stat(csvPath); statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			return collectExitError{code: 1, err: statErr}
		}
		bars, err := LoadKRXRawCSV(krxCSVRequest{
			path: csvPath, symbol: sym, market: cs.resolvedMarket[sym],
			fromDate: cs.bgnDate, toDate: cs.endDate,
		})
		if err != nil {
			cs.logger.Error("load krx raw csv failed", "symbol", sym, "err", err)
			return collectExitError{code: 1, err: err}
		}
		cs.krxRawBarsBySym[sym] = bars
	}
	return nil
}

func (cs *collectState) persistSymbolCorpActions(sym string, actions []opendart.CorpActionEvent) error {
	if !cs.opt.corpActions || len(actions) == 0 {
		return nil
	}
	persisted := make([]opendart.CorpActionEvent, 0, len(actions))
	for _, act := range actions {
		if !act.RceptDate.IsZero() && act.RceptDate.After(cs.endDate) {
			continue
		}
		afterHoldout := (!act.RceptDate.IsZero() && act.RceptDate.After(cs.holdoutCutoff)) ||
			(!act.EffectiveDate.IsZero() && act.EffectiveDate.After(cs.holdoutCutoff))
		if !cs.opt.allowHoldout && afterHoldout {
			continue
		}
		persisted = append(persisted, act)
	}
	if len(persisted) == 0 {
		return nil
	}
	raw, err := json.MarshalIndent(persisted, "", "  ")
	if err != nil {
		return collectExitError{code: 1, err: err}
	}
	actPath := filepath.Join(cs.opt.outDir, "corp_actions", fmt.Sprintf("%s_%s_%s.json", sym, cs.bgnDate.Compact(), cs.endDate.Compact()))
	if err := forward.WriteFileAtomic(actPath, raw, 0o600); err != nil {
		return collectExitError{code: 1, err: err}
	}
	return nil
}

func (cs *collectState) resolveCorpCode(ctx context.Context, dc *opendart.Client, sym string, corpTable map[string]opendart.CorpEntry) (string, map[string]opendart.CorpEntry, error) {
	if code := cs.corpCodeBySym[sym]; code != "" {
		return code, corpTable, nil
	}
	if corpTable == nil {
		loaded, err := dc.FetchCorpCodesCached(ctx, cs.opt.outDir)
		if err != nil {
			cs.logger.Error("fetch opendart corp codes failed", "err", err)
			return "", nil, collectExitError{code: 1, err: err}
		}
		corpTable = loaded
	}
	entry, ok := corpTable[sym]
	if !ok {
		return "", corpTable, nil
	}
	cs.corpCodeBySym[sym] = entry.CorpCode
	if cs.corpNameBySym[sym] == "" {
		cs.corpNameBySym[sym] = entry.CorpName
	}
	return entry.CorpCode, corpTable, nil
}

func (cs *collectState) fetchCorpActions(ctx context.Context) error {
	if !cs.wantCorpActions || len(cs.targetSyms) == 0 {
		return nil
	}
	dc, err := cs.getDARTClient()
	if err != nil {
		cs.logger.Error("load opendart key for corp actions failed", "err", err)
		return collectExitError{code: 1, err: err}
	}
	var corpTable map[string]opendart.CorpEntry
	for _, sym := range cs.targetSyms {
		var corpCode string
		corpCode, corpTable, err = cs.resolveCorpCode(ctx, dc, sym, corpTable)
		if err != nil {
			return err
		}
		if corpCode == "" {
			continue
		}
		actions, fErr := dc.FetchCorpActions(ctx, opendart.CorpActionsRequest{
			CorpCode: corpCode, StockCode: sym, FromDate: cs.bgnDate, ToDate: cs.corpQueryEndDate(sym),
		})
		if fErr != nil {
			cs.logger.Error("fetch opendart corp actions failed", "symbol", sym, "corp_code", corpCode, "err", fErr)
			return collectExitError{code: 1, err: fErr}
		}
		cs.dartActionsBySym[sym] = actions
		cs.dartActionsOK[sym] = true
		if err := cs.persistSymbolCorpActions(sym, actions); err != nil {
			return err
		}
	}
	return nil
}

func (cs *collectState) corpQueryEndDate(sym string) timeline.Date {
	corpQueryEnd := cs.endDate
	usesFChart := cs.opt.useFChart || (len(cs.kisBarsBySym[sym]) == 0 && len(cs.krxRawBarsBySym[sym]) == 0 && len(cs.fchartBarsBySym[sym]) > 0)
	if usesFChart && cs.opt.allowHoldout {
		if todayKST := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro())); todayKST.After(corpQueryEnd) {
			corpQueryEnd = todayKST
		}
	}
	if !cs.opt.allowHoldout && corpQueryEnd.After(cs.holdoutCutoff) {
		corpQueryEnd = cs.holdoutCutoff
	}
	return corpQueryEnd
}
