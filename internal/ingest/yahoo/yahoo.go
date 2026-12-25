package yahoo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/csv"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

const (
	defaultYahooBaseURL       = "https://query1.finance.yahoo.com"
	microsPerSec        int64 = 1_000_000
)

var ErrFetchFailed = errors.New("yahoo: fetch failed")

type FetchConfig struct {
	Venue    spec.VenueID
	Market   spec.MarketType
	Board    spec.Board
	Symbol   string
	From     timeline.Date
	To       timeline.Date
	BaseURL  string
	Client   *http.Client
	Registry *spec.Registry
	Interner spec.MutableInterner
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

type parsedYahooBar struct {
	tsUs int64
	bar  timeline.BarPayload
}

func LoadCSV(r io.Reader, req csv.BarLoadRequest) ([]timeline.Fact, string, error) {
	return csv.LoadAdjustedOHLCVCSV(r, req)
}

func resolveYahooClient(in *http.Client) *http.Client {
	if in == nil {
		return &http.Client{Timeout: 20 * time.Second, CheckRedirect: venuehttp.RefuseRedirects(ErrFetchFailed)}
	}
	cp := *in
	if cp.CheckRedirect == nil {
		cp.CheckRedirect = venuehttp.RefuseRedirects(ErrFetchFailed)
	}
	return &cp
}

func validateBaseURL(raw string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	if base == "" {
		return defaultYahooBaseURL, nil
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("%w: invalid base URL", venuehttp.ErrInsecureScheme)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "https" || (scheme == "http" && venuehttp.IsLoopbackHost(u.Hostname())) {
		return base, nil
	}
	return "", fmt.Errorf("%w: disallowed scheme or non-loopback host %q", venuehttp.ErrInsecureScheme, raw)
}

func resolveCalendarAndSym(cfg FetchConfig) (spec.Calendar, string, error) {
	if cfg.Registry == nil || cfg.Interner == nil || !cfg.Market.Valid() || (cfg.Board != "" && !cfg.Board.Valid()) {
		return nil, "", fmt.Errorf("%w: invalid fetch config", ErrFetchFailed)
	}
	sym, err := csv.ValidateSymbol(cfg.Symbol)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrFetchFailed, err)
	}
	v, err := cfg.Registry.Venue(cfg.Venue)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrFetchFailed, err)
	}
	cal, err := spec.CalendarByName(v.ExecutionCalendar)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrFetchFailed, err)
	}
	return cal, sym, nil
}

func FetchDaily(ctx context.Context, cfg FetchConfig) ([]timeline.Fact, error) {
	cal, sym, err := resolveCalendarAndSym(cfg)
	if err != nil {
		return nil, err
	}
	endpoint, err := buildYahooChartURL(cfg, sym, cal)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFetchFailed, err)
	}
	req.Header.Set("User-Agent", "parangsae/2.0")
	resp, err := resolveYahooClient(cfg.Client).Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFetchFailed, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: yahoo status %d", ErrFetchFailed, resp.StatusCode)
	}
	body, err := venuehttp.ReadBounded(resp.Body, csv.MaxCSVBytes, ErrFetchFailed)
	if err != nil {
		return nil, err
	}
	return parseYahooChartJSON(body, sym, cfg, cal)
}

func buildYahooChartURL(cfg FetchConfig, sym string, cal spec.Calendar) (string, error) {
	base, err := validateBaseURL(cfg.BaseURL)
	if err != nil {
		return "", err
	}
	p1 := int64(0)
	if !cfg.From.IsZero() {
		p1 = cal.DayStartMicros(cfg.From) / microsPerSec
	}
	p2 := time.Now().UTC().Unix()
	if !cfg.To.IsZero() {
		if !cfg.From.IsZero() && cfg.To.Before(cfg.From) {
			return "", fmt.Errorf("%w: to date %s precedes from date %s", ErrFetchFailed, cfg.To.ISO(), cfg.From.ISO())
		}
		p2 = cal.DayStartMicros(cfg.To.AddDays(1)) / microsPerSec
	}
	q := url.Values{}
	q.Set("period1", strconv.FormatInt(p1, 10))
	q.Set("period2", strconv.FormatInt(p2, 10))
	q.Set("interval", "1d")
	return fmt.Sprintf("%s/v8/finance/chart/%s?%s", base, url.PathEscape(sym), q.Encode()), nil
}

func parseYahooChartJSON(body []byte, sym string, cfg FetchConfig, cal spec.Calendar) ([]timeline.Fact, error) {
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
	n := len(res.Timestamp)
	if n == 0 || len(quote.Open) != n || len(quote.High) != n || len(quote.Low) != n || len(quote.Close) != n || len(quote.Volume) != n {
		return nil, fmt.Errorf("%w: mismatched yahoo series lengths", ErrFetchFailed)
	}
	rows, err := extractYahooBarRows(res.Timestamp, quote, cfg, cal)
	if err != nil {
		return nil, err
	}
	return buildYahooBarFacts(rows, sym, cfg)
}

func extractYahooBarRows(ts []int64, q yahooQuoteSeries, cfg FetchConfig, cal spec.Calendar) ([]parsedYahooBar, error) {
	var rows []parsedYahooBar
	for i, sec := range ts {
		if sec <= 0 {
			continue
		}
		raws := [5]json.RawMessage{q.Open[i], q.High[i], q.Low[i], q.Close[i], q.Volume[i]}
		if yahooAnyNull(raws) {
			continue
		}
		dt := cal.TradingDateAt(sec * microsPerSec)
		if (!cfg.From.IsZero() && dt.Before(cfg.From)) || (!cfg.To.IsZero() && dt.After(cfg.To)) {
			continue
		}
		row, err := parseYahooBarRow(dt, raws, cal)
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

func parseYahooDecimal(raw json.RawMessage) (fixed.Int128, error) {
	v, err := fixed.ParseQuantize(string(raw), fixed.Int128{}, fixed.RoundTrunc)
	if err != nil {
		return fixed.Int128{}, err
	}
	if v.Sign() < 0 {
		return fixed.Int128{}, fixed.ErrNegative
	}
	return v, nil
}

func parseYahooBarRow(dt timeline.Date, raws [5]json.RawMessage, cal spec.Calendar) (parsedYahooBar, error) {
	var prices [4]fixed.Int128
	for i := range 4 {
		p, err := parseYahooDecimal(raws[i])
		if err != nil {
			return parsedYahooBar{}, fmt.Errorf("%w: price on %s: %w", ErrFetchFailed, dt.ISO(), err)
		}
		prices[i] = p
	}
	vol, err := parseYahooDecimal(raws[4])
	if err != nil {
		return parsedYahooBar{}, fmt.Errorf("%w: volume on %s: %w", ErrFetchFailed, dt.ISO(), err)
	}
	var flags uint16
	if prices[0].IsZero() || vol.IsZero() {
		flags |= timeline.FactFlagBarHalted
	}
	bar := timeline.BarPayload{
		Date: dt, Open: prices[0], High: prices[1], Low: prices[2], Close: prices[3],
		Volume: vol, Flags: flags,
	}
	if !isValidOHLC(bar) {
		return parsedYahooBar{}, fmt.Errorf("%w: invalid OHLC bounds on %s", ErrFetchFailed, dt.ISO())
	}
	return parsedYahooBar{tsUs: cal.SessionCloseMicros(dt), bar: bar}, nil
}

func isValidOHLC(b timeline.BarPayload) bool {
	if b.Open.IsZero() && b.High.IsZero() && b.Low.IsZero() && b.Volume.IsZero() {
		return true
	}
	if b.Open.IsZero() || b.High.IsZero() || b.Low.IsZero() || b.Close.IsZero() {
		return false
	}
	return b.Low.Cmp(b.Open) <= 0 && b.Low.Cmp(b.Close) <= 0 && b.Open.Cmp(b.High) <= 0 && b.Close.Cmp(b.High) <= 0
}

func buildYahooBarFacts(rows []parsedYahooBar, sym string, cfg FetchConfig) ([]timeline.Fact, error) {
	sort.SliceStable(rows, func(i, j int) bool {
		return rows[i].tsUs < rows[j].tsUs
	})
	seen := make(map[int]timeline.BarPayload, len(rows))
	out := make([]timeline.Fact, 0, len(rows))
	var prevClose fixed.Int128
	id := spec.InstrumentID{VenueID: cfg.Venue, MarketType: cfg.Market, NativeSymbol: sym}
	key := cfg.Interner.Intern(id, cfg.Board)
	for _, r := range rows {
		if prev, dup := seen[r.bar.Date.Int()]; dup {
			if prev != r.bar {
				return nil, fmt.Errorf("%w: conflicting duplicate bar on %s", ErrFetchFailed, r.bar.Date.ISO())
			}
			continue
		}
		seen[r.bar.Date.Int()] = r.bar
		bar := r.bar
		bar.Symbol = sym
		bar.PrevClose = prevClose
		if !bar.Close.IsZero() {
			prevClose = bar.Close
		}
		ts := timeline.Timestamps{SourceEvent: r.tsUs, SourceAvailable: r.tsUs, LocalReceived: r.tsUs, IngestSeq: uint64(len(out) + 1)}
		out = append(out, timeline.NewBarFact(ts, key, bar))
	}
	return out, nil
}
