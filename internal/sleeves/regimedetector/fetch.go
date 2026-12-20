package regimedetector

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	DevYahooSymbols = []string{
		"SPY", "QQQ", "TLT", "IEF", "GLD", "DBC", "^VIX", "^VIX3M", "BTC-USD", "ETH-USD",
	}
	LiveYahooSymbols = []string{
		"SPY", "TLT", "GLD", "DBC", "^VIX", "^VIX3M", "BTC-USD", "ETH-USD",
	}
	BinanceFundingSymbols = []string{
		"BTCUSDT", "ETHUSDT", "SOLUSDT",
	}
)

type ManifestFileEntry struct {
	FileName string `json:"file_name"`
	Source   string `json:"source"`
	Symbol   string `json:"symbol"`
	Rows     int    `json:"rows"`
	MinDate  string `json:"min_date"`
	MaxDate  string `json:"max_date"`
	SHA256   string `json:"sha256"`
}

type CacheManifest struct {
	GeneratedAtUTC string              `json:"generated_at_utc"`
	DevRange       string              `json:"dev_range"`
	WarmupStart    string              `json:"warmup_start"`
	HoldoutFence   string              `json:"holdout_fence"`
	HoldoutRows    int                 `json:"holdout_rows"`
	TotalRows      int                 `json:"total_rows"`
	Files          []ManifestFileEntry `json:"files"`
}

type yahooChartResponse struct {
	Chart struct {
		Result []struct {
			Timestamp  []int64 `json:"timestamp"`
			Indicators struct {
				Quote []struct {
					Open   []*float64 `json:"open"`
					High   []*float64 `json:"high"`
					Low    []*float64 `json:"low"`
					Close  []*float64 `json:"close"`
					Volume []*float64 `json:"volume"`
				} `json:"quote"`
				AdjClose []struct {
					AdjClose []*float64 `json:"adjclose"`
				} `json:"adjclose"`
			} `json:"indicators"`
		} `json:"result"`
		Error *struct {
			Code        string `json:"code"`
			Description string `json:"description"`
		} `json:"error"`
	} `json:"chart"`
}

type binanceFundingRaw struct {
	Symbol      string `json:"symbol"`
	FundingTime int64  `json:"fundingTime"`
	FundingRate string `json:"fundingRate"`
	MarkPrice   string `json:"markPrice"`
}

type binancePremiumRaw struct {
	Symbol          string `json:"symbol"`
	MarkPrice       string `json:"markPrice"`
	IndexPrice      string `json:"indexPrice"`
	LastFundingRate string `json:"lastFundingRate"`
	Time            int64  `json:"time"`
}

func sanitizeSymbolFileName(sym string) string {
	return strings.ReplaceAll(sym, "^", "")
}

func FetchYahooDaily(client *http.Client, symbol string, startUnix, endUnix int64, devMode bool) ([]DailyBar, error) {
	if devMode {
		if err := ValidateDevUnixSec(endUnix - 1); err != nil {
			return nil, err
		}
	}

	endpoint := fmt.Sprintf(
		"https://query1.finance.yahoo.com/v8/finance/chart/%s?period1=%d&period2=%d&interval=1d",
		url.PathEscape(symbol),
		startUnix,
		endUnix,
	)
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("yahoo %s HTTP %d: %s", symbol, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed yahooChartResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decode yahoo %s: %w", symbol, err)
	}
	if parsed.Chart.Error != nil {
		return nil, fmt.Errorf("yahoo %s error: %s %s", symbol, parsed.Chart.Error.Code, parsed.Chart.Error.Description)
	}
	if len(parsed.Chart.Result) == 0 || len(parsed.Chart.Result[0].Indicators.Quote) == 0 {
		return nil, fmt.Errorf("yahoo %s empty result", symbol)
	}

	res := parsed.Chart.Result[0]
	q := res.Indicators.Quote[0]
	var adj []*float64
	if len(res.Indicators.AdjClose) > 0 {
		adj = res.Indicators.AdjClose[0].AdjClose
	}

	bars := make([]DailyBar, 0, len(res.Timestamp))
	for i, ts := range res.Timestamp {
		if i >= len(q.Close) || q.Close[i] == nil {
			continue
		}
		date := time.Unix(ts, 0).UTC().Format("2006-01-02")
		if devMode {
			if err := ValidateDevDate(date); err != nil {
				return nil, fmt.Errorf("yahoo %s bar %s: %w", symbol, date, err)
			}
		}
		closeVal := *q.Close[i]
		if closeVal <= 0 {
			continue
		}
		adjVal := closeVal
		if i < len(adj) && adj[i] != nil && *adj[i] > 0 {
			adjVal = *adj[i]
		}
		bar := DailyBar{
			Date:     date,
			Open:     derefOr(q.Open, i, closeVal),
			High:     derefOr(q.High, i, closeVal),
			Low:      derefOr(q.Low, i, closeVal),
			Close:    closeVal,
			AdjClose: adjVal,
			Volume:   derefOr(q.Volume, i, 0),
		}
		bars = append(bars, bar)
	}
	return sortBarsCopy(bars), nil
}

func derefOr(slice []*float64, idx int, fallback float64) float64 {
	if idx < len(slice) && slice[idx] != nil {
		return *slice[idx]
	}
	return fallback
}

func FetchBinanceFundingRange(client *http.Client, symbol string, startMS, endMS int64, devMode bool) ([]FundingPoint, error) {
	if devMode {
		if err := ValidateDevUnixMS(endMS); err != nil {
			return nil, err
		}
	}

	var all []FundingPoint
	cursor := startMS
	for cursor <= endMS {
		endpoint := fmt.Sprintf(
			"https://fapi.binance.com/fapi/v1/fundingRate?symbol=%s&startTime=%d&endTime=%d&limit=1000",
			url.QueryEscape(symbol),
			cursor,
			endMS,
		)
		req, err := http.NewRequest(http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			return nil, fmt.Errorf("binance funding %s HTTP %d: %s", symbol, resp.StatusCode, strings.TrimSpace(string(body)))
		}
		var batch []binanceFundingRaw
		err = json.NewDecoder(resp.Body).Decode(&batch)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("decode binance funding %s: %w", symbol, err)
		}
		if len(batch) == 0 {
			break
		}
		var lastTS int64
		for _, item := range batch {
			if devMode {
				if err := ValidateDevUnixMS(item.FundingTime); err != nil {
					return nil, fmt.Errorf("binance funding %s: %w", symbol, err)
				}
			}
			rate, err := strconv.ParseFloat(item.FundingRate, 64)
			if err != nil {
				continue
			}
			mark, _ := strconv.ParseFloat(item.MarkPrice, 64)
			date := time.UnixMilli(item.FundingTime).UTC().Format("2006-01-02")
			if devMode {
				if err := ValidateDevDate(date); err != nil {
					return nil, fmt.Errorf("binance funding %s date %s: %w", symbol, date, err)
				}
			}
			all = append(all, FundingPoint{
				Symbol:    symbol,
				TimeMS:    item.FundingTime,
				Date:      date,
				Rate:      rate,
				MarkPrice: mark,
			})
			if item.FundingTime > lastTS {
				lastTS = item.FundingTime
			}
		}
		if len(batch) < 1000 || lastTS < cursor {
			break
		}
		cursor = lastTS + 1
	}
	return sortFundingCopy(all), nil
}

func FetchBinancePremiumIndex(client *http.Client, symbol string) (LiveBasisPoint, error) {
	endpoint := fmt.Sprintf(
		"https://fapi.binance.com/fapi/v1/premiumIndex?symbol=%s",
		url.QueryEscape(symbol),
	)
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return LiveBasisPoint{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return LiveBasisPoint{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return LiveBasisPoint{}, fmt.Errorf("binance premiumIndex %s HTTP %d: %s", symbol, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var raw binancePremiumRaw
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return LiveBasisPoint{}, err
	}
	mark, err := strconv.ParseFloat(raw.MarkPrice, 64)
	if err != nil {
		return LiveBasisPoint{}, err
	}
	idx, err := strconv.ParseFloat(raw.IndexPrice, 64)
	if err != nil || idx <= 0 {
		return LiveBasisPoint{}, fmt.Errorf("invalid index price for %s", symbol)
	}
	fr, _ := strconv.ParseFloat(raw.LastFundingRate, 64)
	basisBps := ((mark - idx) / idx) * 10000.0
	return LiveBasisPoint{
		Symbol:          symbol,
		MarkPrice:       mark,
		IndexPrice:      idx,
		LastFundingRate: fr,
		BasisBps:        basisBps,
		TimeMS:          raw.Time,
	}, nil
}

func EnsureDevCache(client *http.Client, cacheDir string, refresh bool) (MarketData, CacheManifest, error) {
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return MarketData{}, CacheManifest{}, err
	}

	manifestPath := filepath.Join(cacheDir, "manifest.json")
	if !refresh {
		if data, manifest, err := loadDevCache(cacheDir, manifestPath); err == nil {
			return data, manifest, nil
		}
	}

	data := MarketData{
		Bars:    make(map[string][]DailyBar, len(DevYahooSymbols)),
		Funding: make(map[string][]FundingPoint, len(BinanceFundingSymbols)),
	}
	entries := make([]ManifestFileEntry, 0, len(DevYahooSymbols)+len(BinanceFundingSymbols))

	for _, sym := range DevYahooSymbols {
		bars, err := FetchYahooDaily(client, sym, DevWarmupUnixSec, HoldoutStartUnixSec-1, true)
		if err != nil {
			return MarketData{}, CacheManifest{}, fmt.Errorf("fetch yahoo %s: %w", sym, err)
		}
		fileName := fmt.Sprintf("yahoo_%s.csv", sanitizeSymbolFileName(sym))
		fullPath := filepath.Join(cacheDir, fileName)
		if err := writeBarsCSV(fullPath, bars); err != nil {
			return MarketData{}, CacheManifest{}, err
		}
		sum, err := sha256File(fullPath)
		if err != nil {
			return MarketData{}, CacheManifest{}, err
		}
		minDate, maxDate := "", ""
		if len(bars) > 0 {
			minDate = bars[0].Date
			maxDate = bars[len(bars)-1].Date
		}
		data.Bars[sym] = bars
		entries = append(entries, ManifestFileEntry{
			FileName: fileName,
			Source:   "yahoo_finance",
			Symbol:   sym,
			Rows:     len(bars),
			MinDate:  minDate,
			MaxDate:  maxDate,
			SHA256:   sum,
		})
	}

	fundingStartMS := time.Date(2019, 9, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	fundingEndMS := HoldoutStartUnixMS - 1
	for _, sym := range BinanceFundingSymbols {
		pts, err := FetchBinanceFundingRange(client, sym, fundingStartMS, fundingEndMS, true)
		if err != nil {
			return MarketData{}, CacheManifest{}, fmt.Errorf("fetch binance %s: %w", sym, err)
		}
		fileName := fmt.Sprintf("binance_funding_%s.csv", sym)
		fullPath := filepath.Join(cacheDir, fileName)
		if err := writeFundingCSV(fullPath, pts); err != nil {
			return MarketData{}, CacheManifest{}, err
		}
		sum, err := sha256File(fullPath)
		if err != nil {
			return MarketData{}, CacheManifest{}, err
		}
		minDate, maxDate := "", ""
		if len(pts) > 0 {
			minDate = pts[0].Date
			maxDate = pts[len(pts)-1].Date
		}
		data.Funding[sym] = pts
		entries = append(entries, ManifestFileEntry{
			FileName: fileName,
			Source:   "binance_usdm_funding",
			Symbol:   sym,
			Rows:     len(pts),
			MinDate:  minDate,
			MaxDate:  maxDate,
			SHA256:   sum,
		})
	}

	audit, err := AuditDevCacheDir(cacheDir)
	if err != nil {
		return MarketData{}, CacheManifest{}, err
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].FileName < entries[j].FileName
	})

	manifest := CacheManifest{
		GeneratedAtUTC: time.Now().UTC().Format(time.RFC3339),
		DevRange:       DevStartDate + ".." + DevEndDate,
		WarmupStart:    DevWarmupStartDate,
		HoldoutFence:   HoldoutStartDate,
		HoldoutRows:    audit.HoldoutRows,
		TotalRows:      audit.TotalRows,
		Files:          entries,
	}

	rawManifest, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return MarketData{}, CacheManifest{}, err
	}
	if err := os.WriteFile(manifestPath, append(rawManifest, '\n'), 0o644); err != nil {
		return MarketData{}, CacheManifest{}, err
	}

	return data, manifest, nil
}

func loadDevCache(cacheDir, manifestPath string) (MarketData, CacheManifest, error) {
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return MarketData{}, CacheManifest{}, err
	}
	var manifest CacheManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return MarketData{}, CacheManifest{}, err
	}
	audit, err := AuditDevCacheDir(cacheDir)
	if err != nil {
		return MarketData{}, CacheManifest{}, err
	}
	if audit.HoldoutRows != 0 {
		return MarketData{}, CacheManifest{}, ErrHoldoutDateViolation
	}

	data := MarketData{
		Bars:    make(map[string][]DailyBar, len(DevYahooSymbols)),
		Funding: make(map[string][]FundingPoint, len(BinanceFundingSymbols)),
	}
	for _, entry := range manifest.Files {
		fullPath := filepath.Join(cacheDir, entry.FileName)
		sum, err := sha256File(fullPath)
		if err != nil || sum != entry.SHA256 {
			return MarketData{}, CacheManifest{}, fmt.Errorf("cache checksum mismatch on %s", entry.FileName)
		}
		switch entry.Source {
		case "yahoo_finance":
			bars, err := readBarsCSV(fullPath)
			if err != nil {
				return MarketData{}, CacheManifest{}, err
			}
			data.Bars[entry.Symbol] = bars
		case "binance_usdm_funding":
			pts, err := readFundingCSV(fullPath, entry.Symbol)
			if err != nil {
				return MarketData{}, CacheManifest{}, err
			}
			data.Funding[entry.Symbol] = pts
		}
	}
	if len(data.Bars) < len(DevYahooSymbols) || len(data.Funding) < len(BinanceFundingSymbols) {
		return MarketData{}, CacheManifest{}, errors.New("incomplete dev cache")
	}
	return data, manifest, nil
}

func FetchLiveMarketData(client *http.Client, asOfUTC time.Time) (MarketData, error) {
	startUnix := asOfUTC.AddDate(0, 0, -400).Unix()
	endUnix := asOfUTC.Add(24 * time.Hour).Unix()

	data := MarketData{
		Bars:      make(map[string][]DailyBar, len(LiveYahooSymbols)),
		Funding:   make(map[string][]FundingPoint, len(BinanceFundingSymbols)),
		LiveBasis: make(map[string]LiveBasisPoint, len(BinanceFundingSymbols)),
	}

	for _, sym := range LiveYahooSymbols {
		bars, err := FetchYahooDaily(client, sym, startUnix, endUnix, false)
		if err != nil {
			return MarketData{}, fmt.Errorf("live yahoo %s: %w", sym, err)
		}
		data.Bars[sym] = bars
	}

	fundingStartMS := asOfUTC.AddDate(0, 0, -45).UnixMilli()
	fundingEndMS := asOfUTC.UnixMilli()
	for _, sym := range BinanceFundingSymbols {
		pts, err := FetchBinanceFundingRange(client, sym, fundingStartMS, fundingEndMS, false)
		if err != nil {
			return MarketData{}, fmt.Errorf("live binance funding %s: %w", sym, err)
		}
		data.Funding[sym] = pts

		bp, err := FetchBinancePremiumIndex(client, sym)
		if err != nil {
			return MarketData{}, fmt.Errorf("live binance premiumIndex %s: %w", sym, err)
		}
		data.LiveBasis[sym] = bp
	}

	return data, nil
}

func writeBarsCSV(path string, bars []DailyBar) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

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
	defer f.Close()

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
	defer f.Close()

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
	defer f.Close()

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
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func SHA256Bytes(b []byte) [32]byte {
	return sha256.Sum256(b)
}
