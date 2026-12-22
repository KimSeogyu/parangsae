package regimedetector

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
)

var (
	testDevYahooSymbols = []string{
		"SPY", "QQQ", "TLT", "IEF", "GLD", "DBC", "^VIX", "^VIX3M", "BTC-USD", "ETH-USD",
	}
	testBinanceFundingSymbols = []string{
		"BTCUSDT", "ETHUSDT", "SOLUSDT",
	}
)

type testManifestFileEntry struct {
	FileName string `json:"file_name"`
	Source   string `json:"source"`
	Symbol   string `json:"symbol"`
	Rows     int    `json:"rows"`
	MinDate  string `json:"min_date"`
	MaxDate  string `json:"max_date"`
	SHA256   string `json:"sha256"`
}

type testCacheManifest struct {
	Files []testManifestFileEntry `json:"files"`
}

func loadDevCache(cacheDir, manifestPath string) (MarketData, testCacheManifest, error) {
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return MarketData{}, testCacheManifest{}, err
	}
	var manifest testCacheManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return MarketData{}, testCacheManifest{}, err
	}
	audit, err := AuditDevCacheDir(cacheDir)
	if err != nil {
		return MarketData{}, testCacheManifest{}, err
	}
	if audit.HoldoutRows != 0 {
		return MarketData{}, testCacheManifest{}, ErrHoldoutDateViolation
	}

	data := MarketData{
		Bars:    make(map[string][]DailyBar, len(testDevYahooSymbols)),
		Funding: make(map[string][]FundingPoint, len(testBinanceFundingSymbols)),
	}
	for _, entry := range manifest.Files {
		fullPath := filepath.Join(cacheDir, entry.FileName)
		sum, err := sha256File(fullPath)
		if err != nil || sum != entry.SHA256 {
			return MarketData{}, testCacheManifest{}, fmt.Errorf("cache checksum mismatch on %s", entry.FileName)
		}
		switch entry.Source {
		case "yahoo_finance":
			bars, err := readBarsCSV(fullPath)
			if err != nil {
				return MarketData{}, testCacheManifest{}, err
			}
			data.Bars[entry.Symbol] = bars
		case "binance_usdm_funding":
			pts, err := readFundingCSV(fullPath, entry.Symbol)
			if err != nil {
				return MarketData{}, testCacheManifest{}, err
			}
			data.Funding[entry.Symbol] = pts
		}
	}
	if len(data.Bars) < len(testDevYahooSymbols) || len(data.Funding) < len(testBinanceFundingSymbols) {
		return MarketData{}, testCacheManifest{}, errors.New("incomplete dev cache")
	}
	return data, manifest, nil
}

func writeBarsCSV(path string, bars []DailyBar) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	w := csv.NewWriter(f)
	if err := w.Write([]string{"date", "open", "high", "low", "close", "adj_close", "volume"}); err != nil {
		return err
	}
	for _, b := range bars {
		rec := []string{
			b.Date,
			strconv.FormatFloat(b.Open, 'f', 6, 64),
			strconv.FormatFloat(b.High, 'f', 6, 64),
			strconv.FormatFloat(b.Low, 'f', 6, 64),
			strconv.FormatFloat(b.Close, 'f', 6, 64),
			strconv.FormatFloat(b.AdjClose, 'f', 6, 64),
			strconv.FormatFloat(b.Volume, 'f', 2, 64),
		}
		if err := w.Write(rec); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func readBarsCSV(path string) ([]DailyBar, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	r := csv.NewReader(f)
	if _, err := r.Read(); err != nil {
		return nil, err
	}
	var bars []DailyBar
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(rec) < 7 {
			continue
		}
		if err := ValidateDevDate(rec[0]); err != nil {
			return nil, err
		}
		openVal, err := strconv.ParseFloat(rec[1], 64)
		if err != nil {
			return nil, fmt.Errorf("parse open on %s: %w", rec[0], err)
		}
		highVal, err := strconv.ParseFloat(rec[2], 64)
		if err != nil {
			return nil, fmt.Errorf("parse high on %s: %w", rec[0], err)
		}
		lowVal, err := strconv.ParseFloat(rec[3], 64)
		if err != nil {
			return nil, fmt.Errorf("parse low on %s: %w", rec[0], err)
		}
		closeVal, err := strconv.ParseFloat(rec[4], 64)
		if err != nil {
			return nil, fmt.Errorf("parse close on %s: %w", rec[0], err)
		}
		adjVal, err := strconv.ParseFloat(rec[5], 64)
		if err != nil {
			return nil, fmt.Errorf("parse adj_close on %s: %w", rec[0], err)
		}
		volVal, err := strconv.ParseFloat(rec[6], 64)
		if err != nil {
			return nil, fmt.Errorf("parse volume on %s: %w", rec[0], err)
		}
		bars = append(bars, DailyBar{
			Date:     rec[0],
			Open:     openVal,
			High:     highVal,
			Low:      lowVal,
			Close:    closeVal,
			AdjClose: adjVal,
			Volume:   volVal,
		})
	}
	return sortBarsCopy(bars), nil
}

func writeFundingCSV(path string, pts []FundingPoint) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	w := csv.NewWriter(f)
	if err := w.Write([]string{"time_ms", "date", "rate", "mark_price"}); err != nil {
		return err
	}
	for _, p := range pts {
		rec := []string{
			strconv.FormatInt(p.TimeMS, 10),
			p.Date,
			strconv.FormatFloat(p.Rate, 'f', 8, 64),
			strconv.FormatFloat(p.MarkPrice, 'f', 4, 64),
		}
		if err := w.Write(rec); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func readFundingCSV(path, symbol string) ([]FundingPoint, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	r := csv.NewReader(f)
	if _, err := r.Read(); err != nil {
		return nil, err
	}
	var pts []FundingPoint
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(rec) < 4 {
			continue
		}
		ms, err := strconv.ParseInt(rec[0], 10, 64)
		if err != nil {
			return nil, err
		}
		if err := ValidateDevUnixMS(ms); err != nil {
			return nil, err
		}
		if err := ValidateDevDate(rec[1]); err != nil {
			return nil, err
		}
		rate, err := strconv.ParseFloat(rec[2], 64)
		if err != nil {
			return nil, fmt.Errorf("parse funding rate on %s: %w", rec[1], err)
		}
		mark, err := strconv.ParseFloat(rec[3], 64)
		if err != nil {
			return nil, fmt.Errorf("parse mark price on %s: %w", rec[1], err)
		}
		pts = append(pts, FundingPoint{
			Symbol:    symbol,
			TimeMS:    ms,
			Date:      rec[1],
			Rate:      rate,
			MarkPrice: mark,
		})
	}
	return sortFundingCopy(pts), nil
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
