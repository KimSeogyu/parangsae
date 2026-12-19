package lftqvqm

import (
	"encoding/csv"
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
	"sync"
	"time"
)

const (
	defaultBrowserUA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36"
	sp500CSVURL      = "https://raw.githubusercontent.com/datasets/s-and-p-500-companies/main/data/constituents.csv"
)

var predecessorCIKMap = map[string]string{
	"XOM": "0000034088",
}

func PredecessorCIKForSymbol(sym string) (string, bool) {
	cik, ok := predecessorCIKMap[strings.ToUpper(strings.TrimSpace(sym))]
	return cik, ok
}

type PriceProvider interface {
	FetchDailyBars(symbol, startDate, endDate string) ([]DailyBar, error)
}

type rateLimiter struct {
	mu          sync.Mutex
	interval    time.Duration
	nextAllowed time.Time
}

func newRateLimiter(interval time.Duration) *rateLimiter {
	return &rateLimiter{interval: interval}
}

func (r *rateLimiter) Wait() {
	if r == nil || r.interval <= 0 {
		return
	}
	r.mu.Lock()
	now := time.Now()
	var wait time.Duration
	if r.nextAllowed.After(now) {
		wait = r.nextAllowed.Sub(now)
		r.nextAllowed = r.nextAllowed.Add(r.interval)
	} else {
		r.nextAllowed = now.Add(r.interval)
	}
	r.mu.Unlock()
	if wait > 0 {
		time.Sleep(wait)
	}
}

func NormalizeYahooSymbol(sym string) string {
	return strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(sym)), ".", "-")
}

func cacheSafeSymbol(sym string) string {
	s := NormalizeYahooSymbol(sym)
	s = strings.ReplaceAll(s, "^", "IDX_")
	s = strings.ReplaceAll(s, "/", "_")
	return s
}

func NormalizeCIK(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, '.'); idx >= 0 {
		s = s[:idx]
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			b.WriteByte(s[i])
		}
	}
	digits := b.String()
	if digits == "" {
		return ""
	}
	if len(digits) < 10 {
		digits = strings.Repeat("0", 10-len(digits)) + digits
	}
	return digits
}

type YahooPriceProvider struct {
	CacheDir   string
	HTTPClient *http.Client
	Limiter    *rateLimiter
	MaxRetries int
	SessionTTL time.Duration
}

func NewYahooPriceProvider(cacheDir string, client *http.Client) *YahooPriceProvider {
	if client == nil {
		client = &http.Client{Timeout: 25 * time.Second}
	}
	return &YahooPriceProvider{
		CacheDir:   cacheDir,
		HTTPClient: client,
		Limiter:    newRateLimiter(120 * time.Millisecond),
		MaxRetries: 3,
		SessionTTL: 10 * time.Hour,
	}
}

func expectedLastTradingDate(endDate string) string {
	t, err := time.Parse("2006-01-02", endDate)
	if err != nil {
		return endDate
	}
	cur := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	if IsNYSETradingDay(cur) {
		return cur.Format("2006-01-02")
	}
	return PrevNYSETradingDay(cur).Format("2006-01-02")
}

func (p *YahooPriceProvider) cacheCovers(path, startDate, endDate string) ([]DailyBar, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, false
	}
	bars, err := readDailyBarsCSV(path)
	if err != nil || len(bars) == 0 {
		return nil, false
	}
	firstDate := bars[0].Date
	lastDate := bars[len(bars)-1].Date
	startT, errS := time.Parse("2006-01-02", startDate)
	firstT, errF := time.Parse("2006-01-02", firstDate)
	coversStart := true
	if errS == nil && errF == nil {
		if firstT.After(startT.AddDate(0, 0, 20)) && len(bars) < 253 {
			coversStart = false
		}
	}
	if !coversStart {
		return nil, false
	}
	expected := expectedLastTradingDate(endDate)
	if lastDate >= expected {
		return filterBarsByDate(bars, startDate, endDate), true
	}
	if p.SessionTTL > 0 && time.Since(info.ModTime()) < p.SessionTTL {
		return filterBarsByDate(bars, startDate, endDate), true
	}
	return nil, false
}

func (p *YahooPriceProvider) FetchDailyBars(symbol, startDate, endDate string) ([]DailyBar, error) {
	bars, _, err := p.FetchDailyBarsCached(symbol, startDate, endDate)
	return bars, err
}

func (p *YahooPriceProvider) FetchDailyBarsCached(symbol, startDate, endDate string) ([]DailyBar, bool, error) {
	bars, _, cached, err := p.FetchDailyBarsAndSplitsCached(symbol, startDate, endDate)
	return bars, cached, err
}

func (p *YahooPriceProvider) splitsCachePath(symbol string) string {
	return filepath.Join(p.CacheDir, "splits", cacheSafeSymbol(symbol)+".csv")
}

func (p *YahooPriceProvider) FetchDailyBarsAndSplitsCached(symbol, startDate, endDate string) ([]DailyBar, []SplitEvent, bool, error) {
	cachePath := filepath.Join(p.CacheDir, cacheSafeSymbol(symbol)+".csv")
	splitsPath := p.splitsCachePath(symbol)
	if p.CacheDir != "" {
		if bars, ok := p.cacheCovers(cachePath, startDate, endDate); ok {
			if splits, sErr := readSplitsCSV(splitsPath); sErr == nil {
				return bars, filterSplitsByDate(splits, startDate, endDate), true, nil
			}
		}
	}

	startT, err := time.Parse("2006-01-02", startDate)
	if err != nil {
		return nil, nil, false, fmt.Errorf("invalid start date %q: %w", startDate, err)
	}
	endT, err := time.Parse("2006-01-02", endDate)
	if err != nil {
		return nil, nil, false, fmt.Errorf("invalid end date %q: %w", endDate, err)
	}

	ySym := NormalizeYahooSymbol(symbol)
	period1 := startT.AddDate(0, 0, -5).Unix()
	period2 := endT.AddDate(0, 0, 2).Unix()

	bars, splits, err := p.fetchFromYahoo(ySym, period1, period2)
	if err != nil {
		return nil, nil, false, err
	}
	bars = sortAndDedupBars(bars)
	splits = sortAndDedupSplits(splits)
	if p.CacheDir != "" && len(bars) > 0 {
		if err := os.MkdirAll(p.CacheDir, 0o755); err != nil {
			return nil, nil, false, err
		}
		if err := writeDailyBarsCSV(cachePath, bars); err != nil {
			return nil, nil, false, err
		}
		if err := os.MkdirAll(filepath.Dir(splitsPath), 0o755); err != nil {
			return nil, nil, false, err
		}
		if err := writeSplitsCSV(splitsPath, splits); err != nil {
			return nil, nil, false, err
		}
	}
	return filterBarsByDate(bars, startDate, endDate), filterSplitsByDate(splits, startDate, endDate), false, nil
}

type yahooSplitEntry struct {
	Date        int64   `json:"date"`
	Numerator   float64 `json:"numerator"`
	Denominator float64 `json:"denominator"`
}

type yahooChartResp struct {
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
			Events *struct {
				Splits map[string]yahooSplitEntry `json:"splits"`
			} `json:"events"`
		} `json:"result"`
		Error *struct {
			Code        string `json:"code"`
			Description string `json:"description"`
		} `json:"error"`
	} `json:"chart"`
}

func (p *YahooPriceProvider) fetchFromYahoo(ySym string, period1, period2 int64) ([]DailyBar, []SplitEvent, error) {
	hosts := []string{"query1.finance.yahoo.com", "query2.finance.yahoo.com"}
	maxRetries := p.MaxRetries
	if maxRetries <= 0 {
		maxRetries = 3
	}

	var lastErr error
	for attempt := 0; attempt < maxRetries; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(500*(1<<uint(attempt-1))) * time.Millisecond
			time.Sleep(backoff)
		}
		p.Limiter.Wait()

		host := hosts[attempt%len(hosts)]
		endpoint := fmt.Sprintf(
			"https://%s/v8/finance/chart/%s?period1=%d&period2=%d&interval=1d&events=div%%2Csplit",
			host,
			url.PathEscape(ySym),
			period1,
			period2,
		)
		req, err := http.NewRequest(http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("User-Agent", defaultBrowserUA)
		req.Header.Set("Accept", "application/json")

		resp, err := p.HTTPClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("yahoo %s HTTP %d", ySym, resp.StatusCode)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return nil, nil, fmt.Errorf("yahoo %s HTTP %d", ySym, resp.StatusCode)
		}

		var payload yahooChartResp
		if err := json.Unmarshal(body, &payload); err != nil {
			lastErr = fmt.Errorf("yahoo %s json decode: %w", ySym, err)
			continue
		}
		if payload.Chart.Error != nil {
			return nil, nil, fmt.Errorf("yahoo %s error %s: %s", ySym, payload.Chart.Error.Code, payload.Chart.Error.Description)
		}
		if len(payload.Chart.Result) == 0 {
			return nil, nil, fmt.Errorf("yahoo %s empty chart result", ySym)
		}
		res := payload.Chart.Result[0]
		if len(res.Timestamp) == 0 || len(res.Indicators.Quote) == 0 {
			return nil, nil, fmt.Errorf("yahoo %s missing quote series", ySym)
		}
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
			c := *q.Close[i]
			if c <= 0 || math.IsNaN(c) || math.IsInf(c, 0) {
				continue
			}
			o := c
			if i < len(q.Open) && q.Open[i] != nil && *q.Open[i] > 0 {
				o = *q.Open[i]
			}
			h := c
			if i < len(q.High) && q.High[i] != nil && *q.High[i] > 0 {
				h = *q.High[i]
			}
			l := c
			if i < len(q.Low) && q.Low[i] != nil && *q.Low[i] > 0 {
				l = *q.Low[i]
			}
			ac := c
			if i < len(adj) && adj[i] != nil && *adj[i] > 0 && !math.IsNaN(*adj[i]) && !math.IsInf(*adj[i], 0) {
				ac = *adj[i]
			}
			vol := 0.0
			if i < len(q.Volume) && q.Volume[i] != nil && *q.Volume[i] >= 0 {
				vol = *q.Volume[i]
			}
			dStr := time.Unix(ts, 0).UTC().Format("2006-01-02")
			bars = append(bars, DailyBar{
				Date:     dStr,
				Open:     o,
				High:     h,
				Low:      l,
				Close:    c,
				AdjClose: ac,
				Volume:   vol,
			})
		}
		if len(bars) == 0 {
			return nil, nil, fmt.Errorf("yahoo %s zero valid bars", ySym)
		}
		var splits []SplitEvent
		if res.Events != nil && len(res.Events.Splits) > 0 {
			for _, sp := range res.Events.Splits {
				if sp.Numerator > 0 && sp.Denominator > 0 && sp.Date > 0 {
					splits = append(splits, SplitEvent{
						Date:        time.Unix(sp.Date, 0).UTC().Format("2006-01-02"),
						Numerator:   sp.Numerator,
						Denominator: sp.Denominator,
					})
				}
			}
		}
		return bars, splits, nil
	}
	if lastErr == nil {
		lastErr = errors.New("yahoo fetch failed")
	}
	return nil, nil, lastErr
}

type LocalCSVPriceProvider struct {
	Dir string
}

func NewLocalCSVPriceProvider(dir string) *LocalCSVPriceProvider {
	return &LocalCSVPriceProvider{Dir: dir}
}

func (p *LocalCSVPriceProvider) FetchDailyBars(symbol, startDate, endDate string) ([]DailyBar, error) {
	candidates := []string{
		filepath.Join(p.Dir, strings.ToUpper(strings.TrimSpace(symbol))+".csv"),
		filepath.Join(p.Dir, cacheSafeSymbol(symbol)+".csv"),
		filepath.Join(p.Dir, NormalizeYahooSymbol(symbol)+".csv"),
	}
	var found string
	for _, cand := range candidates {
		if _, err := os.Stat(cand); err == nil {
			found = cand
			break
		}
	}
	if found == "" {
		return nil, fmt.Errorf("local csv not found for symbol %s in %s", symbol, p.Dir)
	}
	bars, err := readDailyBarsCSV(found)
	if err != nil {
		return nil, err
	}
	return filterBarsByDate(bars, startDate, endDate), nil
}

func sortAndDedupBars(bars []DailyBar) []DailyBar {
	if len(bars) == 0 {
		return nil
	}
	cp := make([]DailyBar, len(bars))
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

func sortAndDedupSplits(splits []SplitEvent) []SplitEvent {
	if len(splits) == 0 {
		return nil
	}
	cp := make([]SplitEvent, len(splits))
	copy(cp, splits)
	sort.Slice(cp, func(i, j int) bool {
		return cp[i].Date < cp[j].Date
	})
	out := cp[:0]
	for _, s := range cp {
		if len(out) > 0 && out[len(out)-1].Date == s.Date {
			out[len(out)-1] = s
			continue
		}
		out = append(out, s)
	}
	return out
}

func filterSplitsByDate(splits []SplitEvent, startDate, endDate string) []SplitEvent {
	var out []SplitEvent
	for _, s := range splits {
		if startDate != "" && s.Date < startDate {
			continue
		}
		if endDate != "" && s.Date > endDate {
			continue
		}
		out = append(out, s)
	}
	return out
}

func readSplitsCSV(path string) ([]SplitEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	if _, err := r.Read(); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, err
	}
	var out []SplitEvent
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || len(rec) < 3 {
			continue
		}
		num, e1 := strconv.ParseFloat(strings.TrimSpace(rec[1]), 64)
		den, e2 := strconv.ParseFloat(strings.TrimSpace(rec[2]), 64)
		if e1 != nil || e2 != nil || num <= 0 || den <= 0 {
			continue
		}
		out = append(out, SplitEvent{
			Date:        strings.TrimSpace(rec[0]),
			Numerator:   num,
			Denominator: den,
		})
	}
	return sortAndDedupSplits(out), nil
}

func writeSplitsCSV(path string, splits []SplitEvent) error {
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	if err := w.Write([]string{"date", "numerator", "denominator"}); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	for _, s := range splits {
		rec := []string{
			s.Date,
			strconv.FormatFloat(s.Numerator, 'f', 6, 64),
			strconv.FormatFloat(s.Denominator, 'f', 6, 64),
		}
		if err := w.Write(rec); err != nil {
			f.Close()
			os.Remove(tmp)
			return err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func filterBarsByDate(bars []DailyBar, startDate, endDate string) []DailyBar {
	var out []DailyBar
	for _, b := range bars {
		if startDate != "" && b.Date < startDate {
			continue
		}
		if endDate != "" && b.Date > endDate {
			continue
		}
		out = append(out, b)
	}
	return out
}

func readDailyBarsCSV(path string) ([]DailyBar, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	r := csv.NewReader(f)
	header, err := r.Read()
	if err != nil {
		return nil, err
	}
	col := make(map[string]int, len(header))
	for i, h := range header {
		col[strings.ToLower(strings.TrimSpace(h))] = i
	}
	get := func(rec []string, name string) (string, bool) {
		idx, ok := col[name]
		if !ok || idx >= len(rec) {
			return "", false
		}
		return strings.TrimSpace(rec[idx]), true
	}
	parseF := func(rec []string, name string, fallback float64) float64 {
		s, ok := get(rec, name)
		if !ok || s == "" {
			return fallback
		}
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return fallback
		}
		return v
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
		d, ok := get(rec, "date")
		if !ok || d == "" {
			continue
		}
		c := parseF(rec, "close", 0)
		if c <= 0 {
			continue
		}
		ac := parseF(rec, "adj_close", c)
		if ac <= 0 {
			ac = c
		}
		o := parseF(rec, "open", c)
		h := parseF(rec, "high", c)
		l := parseF(rec, "low", c)
		vol := parseF(rec, "volume", 0)
		bars = append(bars, DailyBar{
			Date:     d,
			Open:     o,
			High:     h,
			Low:      l,
			Close:    c,
			AdjClose: ac,
			Volume:   vol,
		})
	}
	return sortAndDedupBars(bars), nil
}

func writeDailyBarsCSV(path string, bars []DailyBar) error {
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	if err := w.Write([]string{"date", "open", "high", "low", "close", "adj_close", "volume"}); err != nil {
		f.Close()
		os.Remove(tmp)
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
			f.Close()
			os.Remove(tmp)
			return err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func LoadSP500Constituents(cacheDir, asOfDate string, client *http.Client) ([]Constituent, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	dateTag := strings.ReplaceAll(asOfDate, "-", "_")
	cachePath := filepath.Join(cacheDir, fmt.Sprintf("sp500_constituents_%s.csv", dateTag))
	var raw []byte
	if b, err := os.ReadFile(cachePath); err == nil && len(b) > 0 {
		raw = b
	} else {
		req, err := http.NewRequest(http.MethodGet, sp500CSVURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", defaultBrowserUA)
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("fetch sp500 constituents: %w", err)
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("fetch sp500 constituents HTTP %d", resp.StatusCode)
		}
		raw = body
		if err := os.MkdirAll(cacheDir, 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(cachePath, raw, 0o644); err != nil {
			return nil, err
		}
	}
	return ParseSP500ConstituentsCSV(string(raw))
}

func ParseSP500ConstituentsCSV(content string) ([]Constituent, error) {
	r := csv.NewReader(strings.NewReader(content))
	header, err := r.Read()
	if err != nil {
		return nil, err
	}
	col := make(map[string]int, len(header))
	for i, h := range header {
		col[strings.ToLower(strings.TrimSpace(h))] = i
	}
	symIdx, okSym := col["symbol"]
	secIdx, okSec := col["gics sector"]
	cikIdx, okCIK := col["cik"]
	nameIdx := col["security"]
	if !okSym || !okSec || !okCIK {
		return nil, fmt.Errorf("sp500 csv missing required columns")
	}

	seen := make(map[string]bool)
	var out []Constituent
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if symIdx >= len(rec) || secIdx >= len(rec) || cikIdx >= len(rec) {
			continue
		}
		sym := strings.ToUpper(strings.TrimSpace(rec[symIdx]))
		if sym == "" || seen[sym] {
			continue
		}
		seen[sym] = true
		security := sym
		if nameIdx >= 0 && nameIdx < len(rec) && strings.TrimSpace(rec[nameIdx]) != "" {
			security = strings.TrimSpace(rec[nameIdx])
		}
		out = append(out, Constituent{
			Symbol:     sym,
			Security:   security,
			GICSSector: strings.TrimSpace(rec[secIdx]),
			CIK:        NormalizeCIK(rec[cikIdx]),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Symbol < out[j].Symbol
	})
	return out, nil
}
