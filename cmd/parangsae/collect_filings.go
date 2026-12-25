package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/ingest/series"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func decodeMarketMapEntry(sym string, val json.RawMessage) (marketMapEntry, error) {
	trimmed := bytes.TrimSpace(val)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var mktStr string
		if err := json.Unmarshal(trimmed, &mktStr); err != nil {
			return marketMapEntry{}, err
		}
		board, err := parseCollectKRXBoard(mktStr)
		if err != nil {
			return marketMapEntry{}, fmt.Errorf("market-map %s: %w", sym, err)
		}
		return marketMapEntry{Board: board}, nil
	}
	var obj struct {
		Market       string        `json:"market"`
		Board        string        `json:"board"`
		IsDelisted   bool          `json:"is_delisted"`
		DelistDate   timeline.Date `json:"delist_date"`
		CashPerShare fixed.Int128  `json:"cash_per_share"`
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&obj); err != nil {
		return marketMapEntry{}, fmt.Errorf("market-map %s: %w", sym, err)
	}
	boardRaw := strings.TrimSpace(obj.Board)
	if boardRaw == "" {
		boardRaw = strings.TrimSpace(obj.Market)
	}
	var board spec.Board
	if boardRaw != "" {
		parsed, err := parseCollectKRXBoard(boardRaw)
		if err != nil {
			return marketMapEntry{}, fmt.Errorf("market-map %s: %w", sym, err)
		}
		board = parsed
	}
	isDelist := obj.IsDelisted || !obj.DelistDate.IsZero()
	return marketMapEntry{
		Board: board, HasDelist: isDelist, IsDelisted: isDelist,
		DelistDate: obj.DelistDate, CashPerShare: obj.CashPerShare,
	}, nil
}

func loadMarketMapFile(path string) (map[string]marketMapEntry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rawEntries map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawEntries); err != nil {
		return nil, err
	}
	out := make(map[string]marketMapEntry, len(rawEntries))
	for symKey, val := range rawEntries {
		sym := strings.TrimSpace(symKey)
		if err := opendart.ValidateKRXSymbol(sym); err != nil {
			return nil, err
		}
		entry, err := decodeMarketMapEntry(sym, val)
		if err != nil {
			return nil, err
		}
		out[sym] = entry
	}
	return out, nil
}

func parseDetailTypes(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	for _, p := range strings.Split(raw, ",") {
		dt := strings.TrimSpace(p)
		if dt == "" || seen[dt] {
			continue
		}
		seen[dt] = true
		out = append(out, dt)
	}
	return out
}

func parseFilingDate(item opendart.ListItem) (timeline.Date, error) {
	if s := strings.TrimSpace(item.RceptDt); s != "" {
		if dt, err := timeline.ParseDate(s); err == nil {
			return dt, nil
		}
	}
	if err := opendart.ValidateRceptNo(item.RceptNo); err != nil {
		return timeline.Date{}, err
	}
	return timeline.ParseDate(item.RceptNo[:8])
}

type seriesCSVBounds struct {
	endDate, hStart, hEnd timeline.Date
}

func checkSeriesCSVBounds(opt collectOptions, sr timeline.SeriesPayload, b seriesCSVBounds) error {
	avDate := timeline.DateFromKSTMicros(timeline.UtcMicros(sr.AvailableTs))
	if opt.split == "holdout" {
		if sr.Date.Before(b.hStart) || sr.Date.After(b.hEnd) || avDate.Before(b.hStart) || avDate.After(b.hEnd) {
			return fmt.Errorf("holdout series row outside window [%s..%s]: %s date=%s available=%s", b.hStart.ISO(), b.hEnd.ISO(), sr.Series, sr.Date.ISO(), avDate.ISO())
		}
		return nil
	}
	if avDate.After(b.endDate) || sr.Date.After(b.endDate) {
		return fmt.Errorf("holdout series row available %s after --to %s: %s date=%s", avDate.ISO(), b.endDate.ISO(), sr.Series, sr.Date.ISO())
	}
	return nil
}

func loadCollectSeriesCSV(opt collectOptions, b seriesCSVBounds, logger *slog.Logger) ([]timeline.SeriesPayload, error) {
	if strings.TrimSpace(opt.seriesCSVPath) == "" {
		return nil, nil
	}
	if strings.TrimSpace(opt.outDir) == "" {
		err := fmt.Errorf("--series-csv requires --out-dir")
		logger.Error("invalid --series-csv usage", "err", err)
		return nil, collectExitError{code: 2, err: err}
	}
	imported, err := series.LoadCSVFile(opt.seriesCSVPath)
	if err != nil {
		logger.Error("load --series-csv failed", "path", opt.seriesCSVPath, "err", err)
		return nil, collectExitError{code: 2, err: err}
	}
	for _, sr := range imported {
		if err := checkSeriesCSVBounds(opt, sr, b); err != nil {
			logger.Error("series row out of bounds", "err", err)
			return nil, collectExitError{code: 2, err: err}
		}
	}
	return imported, nil
}

func (cs *collectState) processDARTListItem(it opendart.ListItem) {
	sym := strings.TrimSpace(it.StockCode)
	if sym == "" || opendart.ValidateKRXSymbol(sym) != nil {
		return
	}
	if strings.TrimSpace(it.CorpCls) == "N" || strings.Contains(it.Rm, "넥") {
		return
	}
	if len(cs.explicitSyms) > 0 && !cs.explicitSymSet[sym] {
		return
	}
	it.StockCode = sym
	it.RceptNo = strings.TrimSpace(it.RceptNo)
	it.CorpCode = strings.TrimSpace(it.CorpCode)
	it.CorpName = strings.TrimSpace(it.CorpName)
	if board, ok := opendart.ResolveMarketFromFiling(it.CorpCls, it.Rm); ok {
		cs.filingBoardBySym[sym] = board
	} else if strings.TrimSpace(it.CorpCls) == unlistedCorpCls {
		cs.unlistedFilers[sym] = true
	}
	if opendart.ValidateCorpCode(it.CorpCode) == nil {
		cs.corpCodeBySym[sym] = it.CorpCode
	}
	if it.CorpName != "" {
		cs.corpNameBySym[sym] = it.CorpName
	}
	if _, matched := codec.DisclosureFamily(it.ReportNm); !matched {
		return
	}
	if !cs.selection.keepsReport(it.ReportNm) {
		cs.filteredReports[strings.TrimSpace(it.ReportNm)]++
		return
	}
	cs.matchedFilings = append(cs.matchedFilings, it)
}

func (cs *collectState) logReportNameFilter() {
	if cs.selection.reportName == nil {
		return
	}
	level := slog.LevelInfo
	if len(cs.matchedFilings) == 0 {
		level = slog.LevelWarn
	}
	cs.logger.Log(context.Background(), level, "report name filter applied; the dataset holds only the kept filings", "regex", cs.selection.reportName.String(), "kept", len(cs.matchedFilings), "excluded_by_report_name", cs.filteredReports)
}

func (cs *collectState) classifyDARTFilings(allItems []opendart.ListItem) {
	cs.filingBoardBySym = make(map[string]spec.Board)
	cs.unlistedFilers = make(map[string]bool)
	cs.filteredReports = make(map[string]int)
	cs.corpCodeBySym = make(map[string]string)
	cs.corpNameBySym = make(map[string]string)
	for _, it := range allItems {
		cs.processDARTListItem(it)
	}
	cs.logReportNameFilter()
	if len(cs.explicitSyms) > 0 {
		cs.targetSyms = append([]string(nil), cs.explicitSyms...)
		return
	}
	seenSym := make(map[string]bool)
	for _, it := range cs.matchedFilings {
		if !seenSym[it.StockCode] {
			seenSym[it.StockCode] = true
			cs.targetSyms = append(cs.targetSyms, it.StockCode)
		}
	}
	sort.Strings(cs.targetSyms)
}
