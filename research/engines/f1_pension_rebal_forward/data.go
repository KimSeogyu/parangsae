package f1_pension_rebal_forward

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type yahooChartResp struct {
	Chart struct {
		Result []struct {
			Meta struct {
				ExchangeTimezoneName string `json:"exchangeTimezoneName"`
			} `json:"meta"`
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

func yahooCacheFileName(sym, ext string) string {
	clean := strings.ReplaceAll(sym, "^", "IDX_")
	clean = strings.ReplaceAll(clean, "-", "_")
	return "yf_" + clean + ext
}

func NewReadOnlyHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout}
}

func FetchYahooDaily(client *http.Client, sym string, startUnix, endUnix int64, maxDate string) ([]Bar, []byte, error) {
	endpoint := fmt.Sprintf(
		"https://query1.finance.yahoo.com/v8/finance/chart/%s?period1=%d&period2=%d&interval=1d&events=div%%2Csplits",
		url.PathEscape(sym),
		startUnix,
		endUnix,
	)
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")

	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("yahoo %s HTTP %d: %s", sym, resp.StatusCode, strings.TrimSpace(string(body[:min(len(body), 300)])))
	}

	var parsed yahooChartResp
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, nil, fmt.Errorf("yahoo %s decode json: %w", sym, err)
	}
	if parsed.Chart.Error != nil {
		return nil, nil, fmt.Errorf("yahoo %s api error %s: %s", sym, parsed.Chart.Error.Code, parsed.Chart.Error.Description)
	}
	if len(parsed.Chart.Result) == 0 {
		return nil, nil, fmt.Errorf("yahoo %s returned empty result", sym)
	}

	res := parsed.Chart.Result[0]
	if len(res.Timestamp) == 0 || len(res.Indicators.Quote) == 0 {
		return nil, nil, fmt.Errorf("yahoo %s missing timestamps or quote", sym)
	}
	q := res.Indicators.Quote[0]
	var adj []*float64
	if len(res.Indicators.AdjClose) > 0 {
		adj = res.Indicators.AdjClose[0].AdjClose
	}

	loc := time.UTC
	if res.Meta.ExchangeTimezoneName != "" {
		if loaded, lErr := time.LoadLocation(res.Meta.ExchangeTimezoneName); lErr == nil {
			loc = loaded
		}
	}

	bars := make([]Bar, 0, len(res.Timestamp))
	for i, ts := range res.Timestamp {
		if i >= len(q.Close) || q.Close[i] == nil {
			continue
		}
		c := *q.Close[i]
		if !isFinitePos(c) {
			continue
		}
		d := time.Unix(ts, 0).In(loc).Format("2006-01-02")
		if maxDate != "" && d > maxDate {
			continue
		}
		o := c
		if i < len(q.Open) && q.Open[i] != nil && isFinitePos(*q.Open[i]) {
			o = *q.Open[i]
		}
		h := math.Max(o, c)
		if i < len(q.High) && q.High[i] != nil && isFinitePos(*q.High[i]) {
			h = *q.High[i]
		}
		l := math.Min(o, c)
		if i < len(q.Low) && q.Low[i] != nil && isFinitePos(*q.Low[i]) {
			l = *q.Low[i]
		}
		v := 0.0
		if i < len(q.Volume) && q.Volume[i] != nil && !math.IsNaN(*q.Volume[i]) && !math.IsInf(*q.Volume[i], 0) {
			v = *q.Volume[i]
		}
		ac := c
		if i < len(adj) && adj[i] != nil && isFinitePos(*adj[i]) {
			ac = *adj[i]
		}
		factor := ac / c
		ao := o * factor
		bars = append(bars, Bar{
			Date:     d,
			Open:     o,
			High:     h,
			Low:      l,
			Close:    c,
			AdjClose: ac,
			AdjOpen:  ao,
			Volume:   v,
		})
	}
	bars = dedupSortBars(bars)
	if len(bars) == 0 {
		return nil, nil, fmt.Errorf("yahoo %s yielded zero valid bars", sym)
	}
	return bars, body, nil
}

func isFinitePos(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0.0
}

func dedupSortBars(bars []Bar) []Bar {
	if len(bars) == 0 {
		return nil
	}
	cp := make([]Bar, len(bars))
	copy(cp, bars)
	sort.Slice(cp, func(i, j int) bool {
		return cp[i].Date < cp[j].Date
	})
	out := cp[:0]
	for _, b := range cp {
		if len(out) > 0 && out[len(out)-1].Date == b.Date {
			out[len(out)-1] = b
			continue
		}
		out = append(out, b)
	}
	return out
}

func IRXPctToDailyRf(irxPct float64) float64 {
	if math.IsNaN(irxPct) || math.IsInf(irxPct, 0) {
		return 0.0
	}
	base := 1.0 + irxPct/100.0
	if base <= 0.0 {
		return 0.0
	}
	return math.Pow(base, 1.0/TradingDaysYear) - 1.0
}

func AlignMarketSeries(rawBars map[string][]Bar, irxBars []Bar) (*MarketSeries, error) {
	syms := make([]string, len(TradeSymbols))
	copy(syms, TradeSymbols)
	sort.Strings(syms)
	symIndex := make(map[string]int, len(syms))
	for i, s := range syms {
		symIndex[s] = i
		if len(rawBars[s]) == 0 {
			return nil, fmt.Errorf("missing bars for required symbol %s", s)
		}
	}

	barMaps := make([]map[string]Bar, len(syms))
	for i, s := range syms {
		sorted := dedupSortBars(rawBars[s])
		m := make(map[string]Bar, len(sorted))
		for _, b := range sorted {
			m[b.Date] = b
		}
		barMaps[i] = m
	}

	spyIdx := symIndex["SPY"]
	commonDates := make([]string, 0, len(barMaps[spyIdx]))
	for d := range barMaps[spyIdx] {
		allPresent := true
		for i := range syms {
			if _, ok := barMaps[i][d]; !ok {
				allPresent = false
				break
			}
		}
		if allPresent {
			commonDates = append(commonDates, d)
		}
	}
	sort.Strings(commonDates)
	if len(commonDates) < 25 {
		return nil, fmt.Errorf("insufficient common trading dates: %d < 25", len(commonDates))
	}

	n := len(commonDates)
	adjOpen := make([][]float64, len(syms))
	adjClose := make([][]float64, len(syms))
	for i := range syms {
		adjOpen[i] = make([]float64, n)
		adjClose[i] = make([]float64, n)
		for t, d := range commonDates {
			b := barMaps[i][d]
			if !isFinitePos(b.AdjOpen) || !isFinitePos(b.AdjClose) {
				return nil, fmt.Errorf("non-positive adjusted price for %s on %s", syms[i], d)
			}
			adjOpen[i][t] = b.AdjOpen
			adjClose[i][t] = b.AdjClose
		}
	}

	irxSorted := dedupSortBars(irxBars)
	irxOut := make([]float64, n)
	rfOut := make([]float64, n)
	j := 0
	lastIRX := 0.0
	hasIRX := false
	for t, d := range commonDates {
		for j < len(irxSorted) && irxSorted[j].Date <= d {
			if !math.IsNaN(irxSorted[j].Close) && !math.IsInf(irxSorted[j].Close, 0) && irxSorted[j].Close >= 0.0 {
				lastIRX = irxSorted[j].Close
				hasIRX = true
			}
			j++
		}
		if hasIRX {
			irxOut[t] = lastIRX
			rfOut[t] = IRXPctToDailyRf(lastIRX)
		} else {
			irxOut[t] = 0.0
			rfOut[t] = 0.0
		}
	}

	return &MarketSeries{
		Dates:    commonDates,
		Symbols:  syms,
		SymIndex: symIndex,
		AdjOpen:  adjOpen,
		AdjClose: adjClose,
		IRXPct:   irxOut,
		RfDaily:  rfOut,
	}, nil
}

func FetchAndCacheLiveLookback(liveCacheDir string, asOfDate string, asOfUTC time.Time) (*MarketSeries, error) {
	if err := os.MkdirAll(liveCacheDir, 0o755); err != nil {
		return nil, err
	}
	client := NewReadOnlyHTTPClient(30 * time.Second)
	startUnix := asOfUTC.AddDate(0, 0, -LookbackCalDays).Unix()
	endUnix := asOfUTC.Add(24 * time.Hour).Unix()

	rawBars := make(map[string][]Bar, len(TradeSymbols))
	for _, sym := range TradeSymbols {
		bars, rawJSON, err := FetchYahooDaily(client, sym, startUnix, endUnix, asOfDate)
		if err != nil {
			return nil, fmt.Errorf("fetch %s: %w", sym, err)
		}
		if err := os.WriteFile(filepath.Join(liveCacheDir, yahooCacheFileName(sym, ".json")), rawJSON, 0o644); err != nil {
			return nil, err
		}
		if err := writeBarsCSV(filepath.Join(liveCacheDir, yahooCacheFileName(sym, ".csv")), bars); err != nil {
			return nil, err
		}
		rawBars[sym] = bars
	}

	irxBars, irxJSON, err := FetchYahooDaily(client, IRXSymbol, startUnix, endUnix, asOfDate)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", IRXSymbol, err)
	}
	if err := os.WriteFile(filepath.Join(liveCacheDir, yahooCacheFileName(IRXSymbol, ".json")), irxJSON, 0o644); err != nil {
		return nil, err
	}
	if err := writeBarsCSV(filepath.Join(liveCacheDir, yahooCacheFileName(IRXSymbol, ".csv")), irxBars); err != nil {
		return nil, err
	}

	return AlignMarketSeries(rawBars, irxBars)
}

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
	defer f.Close()

	r := csv.NewReader(f)
	records, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(records) < 2 {
		return nil, fmt.Errorf("empty csv %s", path)
	}
	colIdx := make(map[string]int, len(records[0]))
	for i, col := range records[0] {
		colIdx[strings.ToLower(strings.TrimSpace(col))] = i
	}
	reqCols := []string{"date", "close", "adj_open", "adj_close"}
	for _, c := range reqCols {
		if _, ok := colIdx[c]; !ok {
			return nil, fmt.Errorf("missing column %s in %s", c, path)
		}
	}

	bars := make([]Bar, 0, len(records)-1)
	for i := 1; i < len(records); i++ {
		rec := records[i]
		d := strings.TrimSpace(rec[colIdx["date"]])
		cVal, err := strconv.ParseFloat(strings.TrimSpace(rec[colIdx["close"]]), 64)
		if err != nil || !isFinitePos(cVal) {
			return nil, fmt.Errorf("invalid close %s row %d", path, i)
		}
		aoVal, err := strconv.ParseFloat(strings.TrimSpace(rec[colIdx["adj_open"]]), 64)
		if err != nil || !isFinitePos(aoVal) {
			return nil, fmt.Errorf("invalid adj_open %s row %d", path, i)
		}
		acVal, err := strconv.ParseFloat(strings.TrimSpace(rec[colIdx["adj_close"]]), 64)
		if err != nil || !isFinitePos(acVal) {
			return nil, fmt.Errorf("invalid adj_close %s row %d", path, i)
		}
		bars = append(bars, Bar{
			Date:     d,
			Open:     parseOptFloat(rec, colIdx, "open", cVal),
			High:     parseOptFloat(rec, colIdx, "high", cVal),
			Low:      parseOptFloat(rec, colIdx, "low", cVal),
			Close:    cVal,
			AdjOpen:  aoVal,
			AdjClose: acVal,
			Volume:   parseOptFloat(rec, colIdx, "volume", 0.0),
		})
	}
	if len(bars) == 0 {
		return nil, errors.New("no valid bars in csv")
	}
	return dedupSortBars(bars), nil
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
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), ".go") {
			rel, relErr := filepath.Rel(moduleDir, path)
			if relErr != nil {
				return relErr
			}
			files = append(files, rel)
		}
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
