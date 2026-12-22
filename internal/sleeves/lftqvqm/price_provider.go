package lftqvqm

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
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

type CachedBarsAndSplits struct {
	Bars   []DailyBar
	Splits []SplitEvent
	Cached bool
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
	startT, errS := time.Parse("2006-01-02", startDate)
	firstT, errF := time.Parse("2006-01-02", bars[0].Date)
	if errS == nil && errF == nil && firstT.After(startT.AddDate(0, 0, 20)) && len(bars) < 253 {
		return nil, false
	}
	lastDate := bars[len(bars)-1].Date
	if lastDate >= expectedLastTradingDate(endDate) || (p.SessionTTL > 0 && time.Since(info.ModTime()) < p.SessionTTL) {
		return filterBarsByDate(bars, startDate, endDate), true
	}
	return nil, false
}

func (p *YahooPriceProvider) FetchDailyBars(symbol, startDate, endDate string) ([]DailyBar, error) {
	bars, _, err := p.FetchDailyBarsCached(symbol, startDate, endDate)
	return bars, err
}

func (p *YahooPriceProvider) FetchDailyBarsCached(symbol, startDate, endDate string) ([]DailyBar, bool, error) {
	res, err := p.FetchDailyBarsAndSplitsCached(symbol, startDate, endDate)
	return res.Bars, res.Cached, err
}

func (p *YahooPriceProvider) splitsCachePath(symbol string) string {
	return filepath.Join(p.CacheDir, "splits", cacheSafeSymbol(symbol)+".csv")
}

func (p *YahooPriceProvider) readCachedPair(cachePath, splitsPath, startDate, endDate string) (CachedBarsAndSplits, bool) {
	if p.CacheDir == "" {
		return CachedBarsAndSplits{}, false
	}
	bars, ok := p.cacheCovers(cachePath, startDate, endDate)
	if !ok {
		return CachedBarsAndSplits{}, false
	}
	splits, err := readSplitsCSV(splitsPath)
	if err != nil {
		return CachedBarsAndSplits{}, false
	}
	return CachedBarsAndSplits{Bars: bars, Splits: filterSplitsByDate(splits, startDate, endDate), Cached: true}, true
}

func (p *YahooPriceProvider) writeCachedPair(cachePath, splitsPath string, bars []DailyBar, splits []SplitEvent) error {
	if err := os.MkdirAll(p.CacheDir, 0o755); err != nil {
		return err
	}
	if err := writeDailyBarsCSV(cachePath, bars); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(splitsPath), 0o755); err != nil {
		return err
	}
	return writeSplitsCSV(splitsPath, splits)
}

func (p *YahooPriceProvider) FetchDailyBarsAndSplitsCached(symbol, startDate, endDate string) (CachedBarsAndSplits, error) {
	cachePath := filepath.Join(p.CacheDir, cacheSafeSymbol(symbol)+".csv")
	splitsPath := p.splitsCachePath(symbol)
	if res, ok := p.readCachedPair(cachePath, splitsPath, startDate, endDate); ok {
		return res, nil
	}
	startT, err := time.Parse("2006-01-02", startDate)
	if err != nil {
		return CachedBarsAndSplits{}, fmt.Errorf("invalid start date %q: %w", startDate, err)
	}
	endT, err := time.Parse("2006-01-02", endDate)
	if err != nil {
		return CachedBarsAndSplits{}, fmt.Errorf("invalid end date %q: %w", endDate, err)
	}
	bars, splits, err := p.fetchFromYahoo(NormalizeYahooSymbol(symbol), startT.AddDate(0, 0, -5).Unix(), endT.AddDate(0, 0, 2).Unix())
	if err != nil {
		return CachedBarsAndSplits{}, err
	}
	bars = sortAndDedupBars(bars)
	splits = sortAndDedupSplits(splits)
	if p.CacheDir != "" && len(bars) > 0 {
		if err := p.writeCachedPair(cachePath, splitsPath, bars, splits); err != nil {
			return CachedBarsAndSplits{}, err
		}
	}
	return CachedBarsAndSplits{
		Bars:   filterBarsByDate(bars, startDate, endDate),
		Splits: filterSplitsByDate(splits, startDate, endDate),
		Cached: false,
	}, nil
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
	for _, cand := range candidates {
		if _, err := os.Stat(cand); err == nil {
			bars, rErr := readDailyBarsCSV(cand)
			if rErr != nil {
				return nil, rErr
			}
			return filterBarsByDate(bars, startDate, endDate), nil
		}
	}
	return nil, fmt.Errorf("local csv not found for symbol %s in %s", symbol, p.Dir)
}
