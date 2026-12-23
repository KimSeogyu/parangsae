package lftqvqm

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"time"
)

type yahooSplitEntry struct {
	Date        int64   `json:"date"`
	Numerator   float64 `json:"numerator"`
	Denominator float64 `json:"denominator"`
}

type yahooQuoteSeries struct {
	Open   []*float64 `json:"open"`
	High   []*float64 `json:"high"`
	Low    []*float64 `json:"low"`
	Close  []*float64 `json:"close"`
	Volume []*float64 `json:"volume"`
}

type yahooChartResult struct {
	Timestamp  []int64 `json:"timestamp"`
	Indicators struct {
		Quote    []yahooQuoteSeries `json:"quote"`
		AdjClose []struct {
			AdjClose []*float64 `json:"adjclose"`
		} `json:"adjclose"`
	} `json:"indicators"`
	Events *struct {
		Splits map[string]yahooSplitEntry `json:"splits"`
	} `json:"events"`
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

func positiveAt(vals []*float64, i int, fallback float64) float64 {
	if i < len(vals) && vals[i] != nil && *vals[i] > 0 && !math.IsNaN(*vals[i]) && !math.IsInf(*vals[i], 0) {
		return *vals[i]
	}
	return fallback
}

func parseYahooBars(res yahooChartResult) []DailyBar {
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
		vol := 0.0
		if i < len(q.Volume) && q.Volume[i] != nil && *q.Volume[i] >= 0 {
			vol = *q.Volume[i]
		}
		bars = append(bars, DailyBar{
			Date:     time.Unix(ts, 0).UTC().Format("2006-01-02"),
			Open:     positiveAt(q.Open, i, c),
			High:     positiveAt(q.High, i, c),
			Low:      positiveAt(q.Low, i, c),
			Close:    c,
			AdjClose: positiveAt(adj, i, c),
			Volume:   vol,
		})
	}
	return bars
}

func parseYahooSplits(res yahooChartResult) []SplitEvent {
	if res.Events == nil || len(res.Events.Splits) == 0 {
		return nil
	}
	splits := make([]SplitEvent, 0, len(res.Events.Splits))
	for _, sp := range res.Events.Splits {
		if sp.Numerator > 0 && sp.Denominator > 0 && sp.Date > 0 {
			splits = append(splits, SplitEvent{
				Date:        time.Unix(sp.Date, 0).UTC().Format("2006-01-02"),
				Numerator:   sp.Numerator,
				Denominator: sp.Denominator,
			})
		}
	}
	return splits
}

func decodeYahooBody(ySym string, body []byte) (yahooChartResult, bool, error) {
	var payload yahooChartResp
	if err := json.Unmarshal(body, &payload); err != nil {
		return yahooChartResult{}, true, fmt.Errorf("yahoo %s json decode: %w", ySym, err)
	}
	if payload.Chart.Error != nil {
		return yahooChartResult{}, false, fmt.Errorf("yahoo %s error %s: %s", ySym, payload.Chart.Error.Code, payload.Chart.Error.Description)
	}
	if len(payload.Chart.Result) == 0 {
		return yahooChartResult{}, false, fmt.Errorf("yahoo %s empty chart result", ySym)
	}
	res := payload.Chart.Result[0]
	if len(res.Timestamp) == 0 || len(res.Indicators.Quote) == 0 {
		return yahooChartResult{}, false, fmt.Errorf("yahoo %s missing quote series", ySym)
	}
	return res, false, nil
}

func (p *YahooPriceProvider) doYahooRequest(ySym, host string, period1, period2 int64) ([]byte, int, error) {
	endpoint := fmt.Sprintf(
		"https://%s/v8/finance/chart/%s?period1=%d&period2=%d&interval=1d&events=div%%2Csplit",
		host, url.PathEscape(ySym), period1, period2,
	)
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", defaultBrowserUA)
	req.Header.Set("Accept", "application/json")

	resp, err := p.HTTPClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	body, readErr := readBounded(resp.Body, maxHTTPResponseBytes)
	_ = resp.Body.Close()
	if readErr != nil {
		return nil, 0, readErr
	}
	return body, resp.StatusCode, nil
}

type yahooFetchResult struct {
	bars      []DailyBar
	splits    []SplitEvent
	retryable bool
}

func (p *YahooPriceProvider) attemptYahooFetch(ySym, host string, period1, period2 int64) (yahooFetchResult, error) {
	body, status, err := p.doYahooRequest(ySym, host, period1, period2)
	if errors.Is(err, ErrResponseTooLarge) {
		return yahooFetchResult{}, fmt.Errorf("yahoo %s: %w", ySym, err)
	}
	if err != nil {
		return yahooFetchResult{retryable: true}, err
	}
	if status == http.StatusTooManyRequests || status >= 500 {
		return yahooFetchResult{retryable: true}, fmt.Errorf("yahoo %s HTTP %d", ySym, status)
	}
	if status != http.StatusOK {
		return yahooFetchResult{}, fmt.Errorf("yahoo %s HTTP %d", ySym, status)
	}
	res, retryable, err := decodeYahooBody(ySym, body)
	if err != nil {
		return yahooFetchResult{retryable: retryable}, err
	}
	bars := parseYahooBars(res)
	if len(bars) == 0 {
		return yahooFetchResult{}, fmt.Errorf("yahoo %s zero valid bars", ySym)
	}
	return yahooFetchResult{bars: bars, splits: parseYahooSplits(res)}, nil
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
			time.Sleep(time.Duration(500*(1<<uint(attempt-1))) * time.Millisecond)
		}
		p.Limiter.Wait()
		out, err := p.attemptYahooFetch(ySym, hosts[attempt%len(hosts)], period1, period2)
		if err == nil {
			return out.bars, out.splits, nil
		}
		if !out.retryable {
			return nil, nil, err
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("yahoo fetch failed")
	}
	return nil, nil, lastErr
}
