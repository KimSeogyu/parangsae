package f1pension

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

func writeBarsCSV(path string, bars []Bar) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	if err := w.Write([]string{"date", "open", "high", "low", "close", "adj_close", "adj_open", "volume"}); err != nil {
		_ = f.Close()
		return err
	}
	for _, b := range bars {
		rec := []string{
			b.Date,
			strconv.FormatFloat(b.Open, 'f', 8, 64),
			strconv.FormatFloat(b.High, 'f', 8, 64),
			strconv.FormatFloat(b.Low, 'f', 8, 64),
			strconv.FormatFloat(b.Close, 'f', 8, 64),
			strconv.FormatFloat(b.AdjClose, 'f', 8, 64),
			strconv.FormatFloat(b.AdjOpen, 'f', 8, 64),
			strconv.FormatFloat(b.Volume, 'f', 2, 64),
		}
		if err := w.Write(rec); err != nil {
			_ = f.Close()
			return err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func ReadBarsCSV(path string) ([]Bar, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	records, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return nil, err
	}
	if len(records) < 2 {
		return nil, fmt.Errorf("empty csv %s", path)
	}
	colIdx, err := parseBarHeader(records[0], path)
	if err != nil {
		return nil, err
	}
	bars := make([]Bar, 0, len(records)-1)
	for i := 1; i < len(records); i++ {
		bar, err := parseBarRow(records[i], colIdx, path, i)
		if err != nil {
			return nil, err
		}
		bars = append(bars, bar)
	}
	if len(bars) == 0 {
		return nil, errors.New("no valid bars in csv")
	}
	return dedupSortBars(bars), nil
}

func parseBarHeader(header []string, path string) (map[string]int, error) {
	colIdx := make(map[string]int, len(header))
	for i, col := range header {
		colIdx[strings.ToLower(strings.TrimSpace(col))] = i
	}
	for _, c := range []string{"date", "close", "adj_open", "adj_close"} {
		if _, ok := colIdx[c]; !ok {
			return nil, fmt.Errorf("missing column %s in %s", c, path)
		}
	}
	return colIdx, nil
}

func parseBarRow(rec []string, colIdx map[string]int, path string, rowIdx int) (Bar, error) {
	cVal, err := parsePosCol(rec, colIdx["close"])
	if err != nil {
		return Bar{}, fmt.Errorf("invalid close %s row %d", path, rowIdx)
	}
	aoVal, err := parsePosCol(rec, colIdx["adj_open"])
	if err != nil {
		return Bar{}, fmt.Errorf("invalid adj_open %s row %d", path, rowIdx)
	}
	acVal, err := parsePosCol(rec, colIdx["adj_close"])
	if err != nil {
		return Bar{}, fmt.Errorf("invalid adj_close %s row %d", path, rowIdx)
	}
	return Bar{
		Date:     strings.TrimSpace(rec[colIdx["date"]]),
		Open:     parseOptFloat(rec, colIdx, "open", cVal),
		High:     parseOptFloat(rec, colIdx, "high", cVal),
		Low:      parseOptFloat(rec, colIdx, "low", cVal),
		Close:    cVal,
		AdjOpen:  aoVal,
		AdjClose: acVal,
		Volume:   parseOptFloat(rec, colIdx, "volume", 0.0),
	}, nil
}

func parsePosCol(rec []string, idx int) (float64, error) {
	v, err := strconv.ParseFloat(strings.TrimSpace(rec[idx]), 64)
	if err != nil || !isFinitePos(v) {
		return 0.0, errors.New("non-positive float")
	}
	return v, nil
}

func parseOptFloat(rec []string, colIdx map[string]int, name string, fallback float64) float64 {
	idx, ok := colIdx[name]
	if !ok || idx >= len(rec) {
		return fallback
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(rec[idx]), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return fallback
	}
	return v
}

func ComputeSourceHashes(moduleDir string) (map[string]string, string, error) {
	hashes := make(map[string]string)
	var files []string
	err := filepath.WalkDir(moduleDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		rel, relErr := filepath.Rel(moduleDir, path)
		if relErr != nil {
			return relErr
		}
		files = append(files, rel)
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	sort.Strings(files)
	comb := sha256.New()
	for _, rel := range files {
		raw, rErr := os.ReadFile(filepath.Join(moduleDir, rel))
		if rErr != nil {
			return nil, "", rErr
		}
		sum := sha256.Sum256(raw)
		hexStr := hex.EncodeToString(sum[:])
		hashes[rel] = hexStr
		comb.Write([]byte(rel))
		comb.Write([]byte(":"))
		comb.Write([]byte(hexStr))
		comb.Write([]byte("\n"))
	}
	return hashes, hex.EncodeToString(comb.Sum(nil)), nil
}

func CloneMarketSeries(ms *MarketSeries) *MarketSeries {
	nSym := len(ms.Symbols)
	cp := &MarketSeries{
		Dates:    append([]string(nil), ms.Dates...),
		Symbols:  append([]string(nil), ms.Symbols...),
		SymIndex: make(map[string]int, nSym),
		AdjOpen:  make([][]float64, nSym),
		AdjClose: make([][]float64, nSym),
		IRXPct:   append([]float64(nil), ms.IRXPct...),
		RfDaily:  append([]float64(nil), ms.RfDaily...),
	}
	for k, v := range ms.SymIndex {
		cp.SymIndex[k] = v
	}
	for s := 0; s < nSym; s++ {
		cp.AdjOpen[s] = append([]float64(nil), ms.AdjOpen[s]...)
		cp.AdjClose[s] = append([]float64(nil), ms.AdjClose[s]...)
	}
	return cp
}
