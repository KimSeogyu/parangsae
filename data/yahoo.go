package data

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	intinst "github.com/KimSeogyu/parangsae/internal/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

const defaultYahooBaseURL = "https://query1.finance.yahoo.com"

// YahooFetchConfig configures zero-API-key daily bar fetching from Yahoo Finance.
type YahooFetchConfig struct {
	// Symbol is the ticker symbol to fetch (e.g., AAPL, 005930.KS).
	Symbol string

	// Market specifies the target venue rules for timestamps and JSONL encoding.
	Market instrument.Market

	// From optionally specifies the inclusive start date.
	From timeline.Date

	// To optionally specifies the inclusive end date.
	To timeline.Date

	// BaseURL overrides the Yahoo Finance endpoint base URL (defaults to query1.finance.yahoo.com).
	BaseURL string

	// Client optionally supplies a custom HTTP client.
	Client *http.Client
}

type yahooChartEnvelope struct {
	Chart struct {
		Result []yahooChartResult `json:"result"`
		Error  *yahooChartError   `json:"error"`
	} `json:"chart"`
}

type yahooChartError struct {
	Code        string `json:"code"`
	Description string `json:"description"`
}

type yahooChartResult struct {
	Timestamp  []int64 `json:"timestamp"`
	Indicators struct {
		Quote []yahooQuoteSeries `json:"quote"`
	} `json:"indicators"`
}

type yahooQuoteSeries struct {
	Open   []json.RawMessage `json:"open"`
	High   []json.RawMessage `json:"high"`
	Low    []json.RawMessage `json:"low"`
	Close  []json.RawMessage `json:"close"`
	Volume []json.RawMessage `json:"volume"`
}

// LoadYahooCSV parses a Yahoo Finance CSV stream using the Close column and not Adj Close. Yahoo adjusts
// Close for splits but not for dividends, so a split must not be added to the stream. LoadYahooCSV skips
// rows with null cells and reads times and intervals as LoadOHLCVCSV does.
func LoadYahooCSV(r io.Reader, symbol string, market instrument.Market, opts ...CSVOption) (*timeline.Stream, error) {
	o := newCSVLoadOpts(market, opts)
	o.skipNullRows = true
	return loadBarCSV(r, symbol, o)
}

// ImportYahooCSV loads a Yahoo Finance CSV file and writes a canonical JSONL stream to outputPath.
// For a file that needs WithInterval, call LoadYahooCSV and WriteStreamJSONL.
func ImportYahooCSV(inputPath, outputPath, symbol string, market instrument.Market) (*timeline.Stream, error) {
	f, err := os.Open(inputPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	stream, err := LoadYahooCSV(f, symbol, market)
	if err != nil {
		return nil, err
	}
	if err := WriteStreamJSONL(outputPath, stream); err != nil {
		return nil, err
	}
	return stream, nil
}

// FetchYahooDaily fetches daily OHLCV bars from Yahoo Finance with zero API keys. The prices are adjusted
// for splits but not for dividends, as in LoadYahooCSV.
func FetchYahooDaily(ctx context.Context, cfg YahooFetchConfig) (*timeline.Stream, error) {
	sym, err := validateSymbol(cfg.Symbol)
	if err != nil {
		return nil, err
	}
	if err := validateMarket(cfg.Market); err != nil {
		return nil, err
	}
	endpoint, err := buildYahooChartURL(cfg, sym)
	if err != nil {
		return nil, err
	}
	client := cfg.Client
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFetchFailed, err)
	}
	req.Header.Set("User-Agent", "parangsae/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFetchFailed, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: yahoo status %d", ErrFetchFailed, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxImportBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFetchFailed, err)
	}
	if int64(len(body)) > maxImportBytes {
		return nil, fmt.Errorf("%w: response exceeds size limit", ErrFetchFailed)
	}
	return parseYahooChartJSON(body, sym, cfg)
}

// ImportYahooDaily fetches Yahoo Finance daily bars and writes a canonical JSONL stream to outputPath.
func ImportYahooDaily(ctx context.Context, cfg YahooFetchConfig, outputPath string) (*timeline.Stream, error) {
	stream, err := FetchYahooDaily(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := WriteStreamJSONL(outputPath, stream); err != nil {
		return nil, err
	}
	return stream, nil
}

func buildYahooChartURL(cfg YahooFetchConfig, sym string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = defaultYahooBaseURL
	}
	p1, p2, err := yahooPeriodRange(cfg.From, cfg.To)
	if err != nil {
		return "", err
	}
	q := url.Values{}
	q.Set("period1", strconv.FormatInt(p1, 10))
	q.Set("period2", strconv.FormatInt(p2, 10))
	q.Set("interval", "1d")
	return fmt.Sprintf("%s/v8/finance/chart/%s?%s", base, url.PathEscape(sym), q.Encode()), nil
}

func yahooPeriodRange(from, to timeline.Date) (int64, int64, error) {
	p1 := int64(0)
	if !from.IsZero() {
		p1 = int64(from.KSTDayStartMicros()) / microsPerSec
	}
	p2 := time.Now().UTC().Unix()
	if !to.IsZero() {
		if !from.IsZero() && to.Before(from) {
			return 0, 0, fmt.Errorf("%w: to date %s precedes from date %s", ErrInvalidCSV, to.ISO(), from.ISO())
		}
		p2 = int64(to.AddDays(1).KSTDayStartMicros()) / microsPerSec
	}
	return p1, p2, nil
}

func parseYahooChartJSON(body []byte, sym string, cfg YahooFetchConfig) (*timeline.Stream, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var env yahooChartEnvelope
	if err := dec.Decode(&env); err != nil {
		return nil, fmt.Errorf("%w: decode json: %w", ErrFetchFailed, err)
	}
	if env.Chart.Error != nil {
		return nil, fmt.Errorf("%w: yahoo api %s: %s", ErrFetchFailed, env.Chart.Error.Code, env.Chart.Error.Description)
	}
	if len(env.Chart.Result) == 0 || len(env.Chart.Result[0].Indicators.Quote) == 0 {
		return nil, fmt.Errorf("%w: empty yahoo chart result", ErrFetchFailed)
	}
	res := env.Chart.Result[0]
	quote := res.Indicators.Quote[0]
	if !yahooLengthsMatch(len(res.Timestamp), quote) {
		return nil, fmt.Errorf("%w: mismatched yahoo series lengths", ErrFetchFailed)
	}
	rows, err := extractYahooBarRows(res.Timestamp, quote, sym, cfg)
	if err != nil {
		return nil, err
	}
	return rowsToBarStream(rows)
}

func yahooLengthsMatch(n int, q yahooQuoteSeries) bool {
	return n > 0 && len(q.Open) == n && len(q.High) == n && len(q.Low) == n && len(q.Close) == n && len(q.Volume) == n
}

func extractYahooBarRows(ts []int64, q yahooQuoteSeries, sym string, cfg YahooFetchConfig) ([]parsedBarRow, error) {
	var rows []parsedBarRow
	for i, sec := range ts {
		if sec <= 0 {
			continue
		}
		raws := [5]json.RawMessage{q.Open[i], q.High[i], q.Low[i], q.Close[i], q.Volume[i]}
		if yahooAnyNull(raws) {
			continue
		}
		us := timeline.UtcMicros(sec * microsPerSec)
		dt := intinst.DateAt(us, cfg.Market)
		if !cfg.From.IsZero() && dt.Before(cfg.From) {
			continue
		}
		if !cfg.To.IsZero() && dt.After(cfg.To) {
			continue
		}
		row, err := parseYahooBarRow(dt, sym, cfg.Market, raws)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: no valid yahoo bars in range", ErrFetchFailed)
	}
	return rows, nil
}

func yahooAnyNull(raws [5]json.RawMessage) bool {
	for _, r := range raws {
		t := bytes.TrimSpace(r)
		if len(t) == 0 || bytes.Equal(t, []byte("null")) {
			return true
		}
	}
	return false
}

func parseYahooBarRow(dt timeline.Date, sym string, mkt instrument.Market, raws [5]json.RawMessage) (parsedBarRow, error) {
	var prices [4]fixed.Price
	for i := range 4 {
		p, err := parsePriceDecimal(string(raws[i]))
		if err != nil {
			return parsedBarRow{}, fmt.Errorf("%w: price on %s: %w", ErrFetchFailed, dt.ISO(), err)
		}
		prices[i] = p
	}
	vol, err := parseQtyDecimal(string(raws[4]))
	if err != nil {
		return parsedBarRow{}, fmt.Errorf("%w: volume on %s: %w", ErrFetchFailed, dt.ISO(), err)
	}
	halted := prices[0].IsZero() || vol.IsZero()
	tsUs := instrument.DailyBarCloseMicros(dt, mkt)
	bar := intpit.MarketBar{
		Date:        dt,
		Symbol:      sym,
		Market:      mkt,
		RawOpen:     prices[0],
		RawHigh:     prices[1],
		RawLow:      prices[2],
		RawClose:    prices[3],
		Volume:      vol,
		IsHalted:    halted,
		VerifiedRaw: !halted,
	}
	if !isValidBarOHLC(bar) {
		return parsedBarRow{}, fmt.Errorf("%w: invalid OHLC bounds on %s", ErrFetchFailed, dt.ISO())
	}
	return parsedBarRow{ts: tsUs, bar: bar}, nil
}
