package f1pension

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type YahooFetchRequest struct {
	Client    *http.Client
	Symbol    string
	StartUnix int64
	EndUnix   int64
	MaxDate   string
}

type yahooQuote struct {
	Open   []*float64 `json:"open"`
	High   []*float64 `json:"high"`
	Low    []*float64 `json:"low"`
	Close  []*float64 `json:"close"`
	Volume []*float64 `json:"volume"`
}

type yahooChartResult struct {
	Meta struct {
		ExchangeTimezoneName string `json:"exchangeTimezoneName"`
	} `json:"meta"`
	Timestamp  []int64 `json:"timestamp"`
	Indicators struct {
		Quote    []yahooQuote `json:"quote"`
		AdjClose []struct {
			AdjClose []*float64 `json:"adjclose"`
		} `json:"adjclose"`
	} `json:"indicators"`
}

type yahooChartResp struct {
	Chart struct {
		Result []yahooChartResult `json:"result"`
		Error  *struct {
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

func FetchYahooDaily(req YahooFetchRequest) ([]Bar, []byte, error) {
	body, err := fetchYahooBody(req)
	if err != nil {
		return nil, nil, err
	}
	res, err := decodeYahooResult(req.Symbol, body)
	if err != nil {
		return nil, nil, err
	}
	bars := dedupSortBars(parseYahooBars(res, req.MaxDate))
	if len(bars) == 0 {
		return nil, nil, fmt.Errorf("yahoo %s yielded zero valid bars", req.Symbol)
	}
	return bars, body, nil
}

func fetchYahooBody(params YahooFetchRequest) ([]byte, error) {
	endpoint := fmt.Sprintf(
		"https://query1.finance.yahoo.com/v8/finance/chart/%s?period1=%d&period2=%d&interval=1d&events=div%%2Csplits",
		url.PathEscape(params.Symbol),
		params.StartUnix,
		params.EndUnix,
	)
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")

	resp, err := params.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("yahoo %s HTTP %d: %s", params.Symbol, resp.StatusCode, strings.TrimSpace(string(body[:min(len(body), 300)])))
	}
	return body, nil
}

func decodeYahooResult(sym string, body []byte) (yahooChartResult, error) {
	var parsed yahooChartResp
	if err := json.Unmarshal(body, &parsed); err != nil {
		return yahooChartResult{}, fmt.Errorf("yahoo %s decode json: %w", sym, err)
	}
	if parsed.Chart.Error != nil {
		return yahooChartResult{}, fmt.Errorf("yahoo %s api error %s: %s", sym, parsed.Chart.Error.Code, parsed.Chart.Error.Description)
	}
	if len(parsed.Chart.Result) == 0 {
		return yahooChartResult{}, fmt.Errorf("yahoo %s returned empty result", sym)
	}
	res := parsed.Chart.Result[0]
	if len(res.Timestamp) == 0 || len(res.Indicators.Quote) == 0 {
		return yahooChartResult{}, fmt.Errorf("yahoo %s missing timestamps or quote", sym)
	}
	return res, nil
}

func parseYahooBars(res yahooChartResult, maxDate string) []Bar {
	q := res.Indicators.Quote[0]
	var adj []*float64
	if len(res.Indicators.AdjClose) > 0 {
		adj = res.Indicators.AdjClose[0].AdjClose
	}
	loc := loadLocationOrUTC(res.Meta.ExchangeTimezoneName)
	cur := yahooBarCursor{q: q, adj: adj, loc: loc, maxDate: maxDate}
	bars := make([]Bar, 0, len(res.Timestamp))
	for i, ts := range res.Timestamp {
		b, ok := cur.barAt(i, ts)
		if ok {
			bars = append(bars, b)
		}
	}
	return bars
}

type yahooBarCursor struct {
	q       yahooQuote
	adj     []*float64
	loc     *time.Location
	maxDate string
}

func (cur yahooBarCursor) barAt(i int, ts int64) (Bar, bool) {
	c, ok := finitePosAt(cur.q.Close, i)
	if !ok {
		return Bar{}, false
	}
	d := time.Unix(ts, 0).In(cur.loc).Format("2006-01-02")
	if cur.maxDate != "" && d > cur.maxDate {
		return Bar{}, false
	}
	o := finitePosOr(cur.q.Open, i, c)
	h := finitePosOr(cur.q.High, i, math.Max(o, c))
	l := finitePosOr(cur.q.Low, i, math.Min(o, c))
	v := finiteOr(cur.q.Volume, i, 0.0)
	ac := finitePosOr(cur.adj, i, c)
	return Bar{
		Date:     d,
		Open:     o,
		High:     h,
		Low:      l,
		Close:    c,
		AdjClose: ac,
		AdjOpen:  o * (ac / c),
		Volume:   v,
	}, true
}

func loadLocationOrUTC(tz string) *time.Location {
	if tz == "" {
		return time.UTC
	}
	loaded, err := time.LoadLocation(tz)
	if err != nil {
		return time.UTC
	}
	return loaded
}

func finitePosAt(arr []*float64, i int) (float64, bool) {
	if i >= len(arr) || arr[i] == nil || !isFinitePos(*arr[i]) {
		return 0.0, false
	}
	return *arr[i], true
}

func finitePosOr(arr []*float64, i int, fallback float64) float64 {
	v, ok := finitePosAt(arr, i)
	if !ok {
		return fallback
	}
	return v
}

func finiteOr(arr []*float64, i int, fallback float64) float64 {
	if i >= len(arr) || arr[i] == nil || math.IsNaN(*arr[i]) || math.IsInf(*arr[i], 0) {
		return fallback
	}
	return *arr[i]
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

func FetchAndCacheLiveLookback(liveCacheDir string, asOfDate string, asOfUTC time.Time) (*MarketSeries, error) {
	if err := os.MkdirAll(liveCacheDir, 0o755); err != nil {
		return nil, err
	}
	client := NewReadOnlyHTTPClient(30 * time.Second)
	startUnix := asOfUTC.AddDate(0, 0, -LookbackCalDays).Unix()
	endUnix := asOfUTC.Add(24 * time.Hour).Unix()

	rawBars := make(map[string][]Bar, len(TradeSymbols))
	for _, sym := range TradeSymbols {
		req := YahooFetchRequest{Client: client, Symbol: sym, StartUnix: startUnix, EndUnix: endUnix, MaxDate: asOfDate}
		bars, err := fetchAndCacheSymbol(liveCacheDir, req)
		if err != nil {
			return nil, err
		}
		rawBars[sym] = bars
	}

	irxReq := YahooFetchRequest{Client: client, Symbol: IRXSymbol, StartUnix: startUnix, EndUnix: endUnix, MaxDate: asOfDate}
	irxBars, err := fetchAndCacheSymbol(liveCacheDir, irxReq)
	if err != nil {
		return nil, err
	}
	return AlignMarketSeries(rawBars, irxBars)
}

func fetchAndCacheSymbol(liveCacheDir string, req YahooFetchRequest) ([]Bar, error) {
	bars, rawJSON, err := FetchYahooDaily(req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", req.Symbol, err)
	}
	if err := os.WriteFile(filepath.Join(liveCacheDir, yahooCacheFileName(req.Symbol, ".json")), rawJSON, 0o644); err != nil {
		return nil, err
	}
	if err := writeBarsCSV(filepath.Join(liveCacheDir, yahooCacheFileName(req.Symbol, ".csv")), bars); err != nil {
		return nil, err
	}
	return bars, nil
}
