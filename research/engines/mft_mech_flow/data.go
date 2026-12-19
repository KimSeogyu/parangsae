package mft_mech_flow

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
)

type ohlcRow struct {
	date     string
	close    float64
	adjOpen  float64
	adjClose float64
}

func readOHLCCSV(path string, fence *FenceAudit) ([]ohlcRow, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	r := csv.NewReader(f)
	records, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("read csv %s: %w", path, err)
	}
	if len(records) < 2 {
		return nil, fmt.Errorf("empty csv %s", path)
	}

	header := make(map[string]int, len(records[0]))
	for i, col := range records[0] {
		header[col] = i
	}
	dateCol, okD := header["date"]
	closeCol, okC := header["close"]
	adjOpenCol, okAO := header["adj_open"]
	adjCloseCol, okAC := header["adj_close"]
	if !okD || !okC || !okAO || !okAC {
		return nil, fmt.Errorf("missing required columns in %s", path)
	}

	fence.FilesChecked++
	rows := make([]ohlcRow, 0, len(records)-1)
	for idx := 1; idx < len(records); idx++ {
		rec := records[idx]
		d := rec[dateCol]
		fence.TotalRows++
		if d > fence.MaxDateFound {
			fence.MaxDateFound = d
		}
		if d > MaxDevDate {
			fence.HoldoutRows++
			continue
		}
		cVal, err := strconv.ParseFloat(rec[closeCol], 64)
		if err != nil || !isValidPositive(cVal) {
			return nil, fmt.Errorf("invalid close at %s row %d", path, idx)
		}
		aoVal, err := strconv.ParseFloat(rec[adjOpenCol], 64)
		if err != nil || !isValidPositive(aoVal) {
			return nil, fmt.Errorf("invalid adj_open at %s row %d", path, idx)
		}
		acVal, err := strconv.ParseFloat(rec[adjCloseCol], 64)
		if err != nil || !isValidPositive(acVal) {
			return nil, fmt.Errorf("invalid adj_close at %s row %d", path, idx)
		}
		rows = append(rows, ohlcRow{
			date:     d,
			close:    cVal,
			adjOpen:  aoVal,
			adjClose: acVal,
		})
	}
	return rows, nil
}

func readRfCSV(path string, fence *FenceAudit) (map[string]float64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	r := csv.NewReader(f)
	records, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("read rf csv %s: %w", path, err)
	}
	if len(records) < 2 {
		return nil, fmt.Errorf("empty rf csv %s", path)
	}

	header := make(map[string]int, len(records[0]))
	for i, col := range records[0] {
		header[col] = i
	}
	dateCol, okD := header["date"]
	rateCol, okR := header["rate_annual"]
	if !okD || !okR {
		return nil, fmt.Errorf("missing columns in %s", path)
	}

	fence.FilesChecked++
	out := make(map[string]float64, len(records)-1)
	for idx := 1; idx < len(records); idx++ {
		rec := records[idx]
		d := rec[dateCol]
		fence.TotalRows++
		if d > fence.MaxDateFound {
			fence.MaxDateFound = d
		}
		if d > MaxDevDate {
			fence.HoldoutRows++
			continue
		}
		rate, err := strconv.ParseFloat(rec[rateCol], 64)
		if err != nil || math.IsNaN(rate) || math.IsInf(rate, 0) {
			return nil, fmt.Errorf("invalid rf rate at %s row %d", path, idx)
		}
		out[d] = rate
	}
	return out, nil
}

func isValidPositive(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0.0
}

func LoadMarketData(cacheDir string) (*MarketData, error) {
	syms := make([]string, len(RequiredETFs))
	copy(syms, RequiredETFs)
	sort.Strings(syms)

	symIndex := make(map[string]int, len(syms))
	for i, s := range syms {
		symIndex[s] = i
	}

	var fence FenceAudit
	etfRows := make([][]ohlcRow, len(syms))
	for i, s := range syms {
		rows, err := readOHLCCSV(filepath.Join(cacheDir, s+".csv"), &fence)
		if err != nil {
			return nil, err
		}
		etfRows[i] = rows
	}

	vixRows, err := readOHLCCSV(filepath.Join(cacheDir, "VIX.csv"), &fence)
	if err != nil {
		return nil, err
	}
	vix3mRows, err := readOHLCCSV(filepath.Join(cacheDir, "VIX3M.csv"), &fence)
	if err != nil {
		return nil, err
	}
	rfMap, err := readRfCSV(filepath.Join(cacheDir, "rf_bis_us.csv"), &fence)
	if err != nil {
		return nil, err
	}

	if fence.HoldoutRows > 0 {
		return nil, fmt.Errorf("holdout fence violated: holdout_rows=%d max_date=%s", fence.HoldoutRows, fence.MaxDateFound)
	}
	if fence.MaxDateFound > MaxDevDate {
		return nil, fmt.Errorf("max_date fence violated: %s > %s", fence.MaxDateFound, MaxDevDate)
	}

	n := len(etfRows[0])
	if n == 0 {
		return nil, fmt.Errorf("no trading rows loaded")
	}
	dates := make([]string, n)
	for t := 0; t < n; t++ {
		dates[t] = etfRows[0][t].date
		if t > 0 && dates[t] <= dates[t-1] {
			return nil, fmt.Errorf("non-increasing dates at %d: %s <= %s", t, dates[t], dates[t-1])
		}
	}

	adjOpen := make([][]float64, len(syms))
	adjClose := make([][]float64, len(syms))
	for s := range syms {
		if len(etfRows[s]) != n {
			return nil, fmt.Errorf("row count mismatch for %s: %d != %d", syms[s], len(etfRows[s]), n)
		}
		adjOpen[s] = make([]float64, n)
		adjClose[s] = make([]float64, n)
		for t := 0; t < n; t++ {
			if etfRows[s][t].date != dates[t] {
				return nil, fmt.Errorf("date mismatch for %s at %d: %s != %s", syms[s], t, etfRows[s][t].date, dates[t])
			}
			adjOpen[s][t] = etfRows[s][t].adjOpen
			adjClose[s][t] = etfRows[s][t].adjClose
		}
	}

	if len(vixRows) != n || len(vix3mRows) != n {
		return nil, fmt.Errorf("vix row count mismatch: vix=%d vix3m=%d expected=%d", len(vixRows), len(vix3mRows), n)
	}
	vixClose := make([]float64, n)
	vix3mClose := make([]float64, n)
	rfDaily := make([]float64, n)
	for t := 0; t < n; t++ {
		if vixRows[t].date != dates[t] || vix3mRows[t].date != dates[t] {
			return nil, fmt.Errorf("vix date mismatch at %d", t)
		}
		vixClose[t] = vixRows[t].close
		vix3mClose[t] = vix3mRows[t].close
		rVal, ok := rfMap[dates[t]]
		if !ok {
			return nil, fmt.Errorf("missing rf rate for date %s", dates[t])
		}
		rfDaily[t] = rVal / TradingDaysYear
	}

	cal, err := BuildCalendarInfo(dates)
	if err != nil {
		return nil, err
	}

	devStartIdx := -1
	devEndIdx := -1
	for t, d := range dates {
		if d == DevStartDate {
			devStartIdx = t
		}
		if d == DevEndDate {
			devEndIdx = t
		}
	}
	if dates[0] != WarmupStartDate {
		return nil, fmt.Errorf("warmup start mismatch: got %s expected %s", dates[0], WarmupStartDate)
	}
	if devStartIdx < 1 || devEndIdx < 0 || devStartIdx >= devEndIdx {
		return nil, fmt.Errorf("dev range %s..%s not found in dates", DevStartDate, DevEndDate)
	}

	return &MarketData{
		Dates:       dates,
		Symbols:     syms,
		SymIndex:    symIndex,
		AdjOpen:     adjOpen,
		AdjClose:    adjClose,
		VIXClose:    vixClose,
		VIX3MClose:  vix3mClose,
		RfDaily:     rfDaily,
		Calendar:    cal,
		Fence:       fence,
		DevStartIdx: devStartIdx,
		DevEndIdx:   devEndIdx,
	}, nil
}

func CloneMarketData(md *MarketData) *MarketData {
	sCount := len(md.Symbols)
	cp := &MarketData{
		Dates:       append([]string(nil), md.Dates...),
		Symbols:     append([]string(nil), md.Symbols...),
		SymIndex:    make(map[string]int, sCount),
		AdjOpen:     make([][]float64, sCount),
		AdjClose:    make([][]float64, sCount),
		VIXClose:    append([]float64(nil), md.VIXClose...),
		VIX3MClose:  append([]float64(nil), md.VIX3MClose...),
		RfDaily:     append([]float64(nil), md.RfDaily...),
		Calendar:    md.Calendar,
		Fence:       md.Fence,
		DevStartIdx: md.DevStartIdx,
		DevEndIdx:   md.DevEndIdx,
	}
	for k, v := range md.SymIndex {
		cp.SymIndex[k] = v
	}
	for s := 0; s < sCount; s++ {
		cp.AdjOpen[s] = append([]float64(nil), md.AdjOpen[s]...)
		cp.AdjClose[s] = append([]float64(nil), md.AdjClose[s]...)
	}
	return cp
}

type instRefFile struct {
	Stress20 map[string]struct {
		YearlyReturns map[string]float64 `json:"yearly_returns"`
	} `json:"stress_20bps_rt"`
}

func LoadInstRPCTAYearly(path string) (map[string]float64, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var parsed instRefFile
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	entry, ok := parsed.Stress20["INST_RP_CTA"]
	if !ok || len(entry.YearlyReturns) == 0 {
		return nil, fmt.Errorf("INST_RP_CTA yearly_returns missing in %s", path)
	}
	return entry.YearlyReturns, nil
}
