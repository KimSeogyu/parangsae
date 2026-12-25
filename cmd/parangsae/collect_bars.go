package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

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
			path: csvPath, symbol: sym, board: cs.resolvedBoard[sym],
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
		persisted = append(persisted, act)
	}
	if len(persisted) == 0 {
		return nil
	}
	raw, err := json.MarshalIndent(persisted, "", "  ")
	if err != nil {
		return collectExitError{code: 1, err: err}
	}
	actPath := filepath.Join(cs.opt.cacheDir, "corp_actions", fmt.Sprintf("%s_%s_%s.json", sym, cs.bgnDate.Compact(), cs.endDate.Compact()))
	if err := opendart.WriteCacheFile(actPath, raw); err != nil {
		return collectExitError{code: 1, err: err}
	}
	return nil
}

func (cs *collectState) resolveCorpCode(ctx context.Context, dc *opendart.Client, sym string, corpTable map[string]opendart.CorpEntry) (string, map[string]opendart.CorpEntry, error) {
	if code := cs.corpCodeBySym[sym]; code != "" {
		return code, corpTable, nil
	}
	if corpTable == nil {
		loaded, err := dc.FetchCorpCodesCached(ctx, cs.opt.cacheDir)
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
	if cs.opt.split == "holdout" && !cs.holdoutEnd.IsZero() && corpQueryEnd.After(cs.holdoutEnd) {
		corpQueryEnd = cs.holdoutEnd
	}
	delisted := cs.fileMarketMap[sym].DelistDate
	if !delisted.IsZero() && delisted.Before(corpQueryEnd) && !delisted.Before(cs.bgnDate) {
		corpQueryEnd = delisted
	}
	return corpQueryEnd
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

func lastActiveSymbolDate(kisBars []kis.DualDailyBar, krxBars, fcBars []timeline.BarPayload) timeline.Date {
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
