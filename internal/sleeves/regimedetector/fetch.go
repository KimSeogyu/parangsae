package regimedetector

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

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

type YahooFetchRequest struct {
	Symbol    string
	StartUnix int64
	EndUnix   int64
	DevMode   bool
}

func fetchYahooChart(client *http.Client, in YahooFetchRequest) (yahooChartResponse, error) {
	endpoint := fmt.Sprintf(
		"https://query1.finance.yahoo.com/v8/finance/chart/%s?period1=%d&period2=%d&interval=1d",
		url.PathEscape(in.Symbol),
		in.StartUnix,
		in.EndUnix,
	)
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return yahooChartResponse{}, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")

	resp, err := client.Do(req)
	if err != nil {
		return yahooChartResponse{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return yahooChartResponse{}, fmt.Errorf("yahoo %s HTTP %d: %s", in.Symbol, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	body, err := readBounded(resp.Body)
	if err != nil {
		return yahooChartResponse{}, fmt.Errorf("read yahoo %s: %w", in.Symbol, err)
	}
	var parsed yahooChartResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return yahooChartResponse{}, fmt.Errorf("decode yahoo %s: %w", in.Symbol, err)
	}
	if parsed.Chart.Error != nil {
		return yahooChartResponse{}, fmt.Errorf("yahoo %s error: %s %s", in.Symbol, parsed.Chart.Error.Code, parsed.Chart.Error.Description)
	}
	if len(parsed.Chart.Result) == 0 || len(parsed.Chart.Result[0].Indicators.Quote) == 0 {
		return yahooChartResponse{}, fmt.Errorf("yahoo %s empty result", in.Symbol)
	}
	return parsed, nil
}

func parseYahooBars(parsed yahooChartResponse, in YahooFetchRequest) ([]DailyBar, error) {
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
		if in.DevMode {
			if err := ValidateDevDate(date); err != nil {
				return nil, fmt.Errorf("yahoo %s bar %s: %w", in.Symbol, date, err)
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
		bars = append(bars, DailyBar{
			Date:     date,
			Open:     derefOr(q.Open, i, closeVal),
			High:     derefOr(q.High, i, closeVal),
			Low:      derefOr(q.Low, i, closeVal),
			Close:    closeVal,
			AdjClose: adjVal,
			Volume:   derefOr(q.Volume, i, 0),
		})
	}
	return sortBarsCopy(bars), nil
}

func FetchYahooDaily(client *http.Client, in YahooFetchRequest) ([]DailyBar, error) {
	if in.DevMode {
		if err := ValidateDevUnixSec(in.EndUnix - 1); err != nil {
			return nil, err
		}
	}
	parsed, err := fetchYahooChart(client, in)
	if err != nil {
		return nil, err
	}
	return parseYahooBars(parsed, in)
}

func derefOr(slice []*float64, idx int, fallback float64) float64 {
	if idx < len(slice) && slice[idx] != nil {
		return *slice[idx]
	}
	return fallback
}

type BinanceFundingRequest struct {
	Symbol  string
	StartMS int64
	EndMS   int64
	DevMode bool
}

func fetchFundingBatch(client *http.Client, symbol string, cursor, endMS int64) ([]binanceFundingRaw, error) {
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
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("binance funding %s HTTP %d: %s", symbol, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	body, err := readBounded(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read binance funding %s: %w", symbol, err)
	}
	var batch []binanceFundingRaw
	if err := json.Unmarshal(body, &batch); err != nil {
		return nil, fmt.Errorf("decode binance funding %s: %w", symbol, err)
	}
	return batch, nil
}

func convertFundingBatch(batch []binanceFundingRaw, in BinanceFundingRequest) ([]FundingPoint, int64, error) {
	pts := make([]FundingPoint, 0, len(batch))
	var lastTS int64
	for _, item := range batch {
		if in.DevMode {
			if err := ValidateDevUnixMS(item.FundingTime); err != nil {
				return nil, 0, fmt.Errorf("binance funding %s: %w", in.Symbol, err)
			}
		}
		rate, err := strconv.ParseFloat(item.FundingRate, 64)
		if err != nil {
			continue
		}
		mark, _ := strconv.ParseFloat(item.MarkPrice, 64)
		date := time.UnixMilli(item.FundingTime).UTC().Format("2006-01-02")
		if in.DevMode {
			if err := ValidateDevDate(date); err != nil {
				return nil, 0, fmt.Errorf("binance funding %s date %s: %w", in.Symbol, date, err)
			}
		}
		pts = append(pts, FundingPoint{
			Symbol:    in.Symbol,
			TimeMS:    item.FundingTime,
			Date:      date,
			Rate:      rate,
			MarkPrice: mark,
		})
		if item.FundingTime > lastTS {
			lastTS = item.FundingTime
		}
	}
	return pts, lastTS, nil
}

func FetchBinanceFundingRange(client *http.Client, in BinanceFundingRequest) ([]FundingPoint, error) {
	if in.DevMode {
		if err := ValidateDevUnixMS(in.EndMS); err != nil {
			return nil, err
		}
	}

	var all []FundingPoint
	cursor := in.StartMS
	for cursor <= in.EndMS {
		batch, err := fetchFundingBatch(client, in.Symbol, cursor, in.EndMS)
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		pts, lastTS, err := convertFundingBatch(batch, in)
		if err != nil {
			return nil, err
		}
		all = append(all, pts...)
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
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return LiveBasisPoint{}, fmt.Errorf("binance premiumIndex %s HTTP %d: %s", symbol, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	body, err := readBounded(resp.Body)
	if err != nil {
		return LiveBasisPoint{}, fmt.Errorf("read binance premiumIndex %s: %w", symbol, err)
	}
	var raw binancePremiumRaw
	if err := json.Unmarshal(body, &raw); err != nil {
		return LiveBasisPoint{}, fmt.Errorf("decode binance premiumIndex %s: %w", symbol, err)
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
