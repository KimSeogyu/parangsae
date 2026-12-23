package alpaca

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	stocksDataPathPrefix = "/v2/stocks/"
	maxDailyBars         = 10_000
)

type Quote struct {
	Symbol    string
	BidPrice  fixed.Price
	BidSize   fixed.Qty
	AskPrice  fixed.Price
	AskSize   fixed.Qty
	Timestamp timeline.UtcMicros
}

type Trade struct {
	Symbol    string
	Price     fixed.Price
	Size      fixed.Qty
	Timestamp timeline.UtcMicros
}

type QuoteClient struct {
	inner *Client
}

type quoteOnlyTransport struct {
	next   http.RoundTripper
	scheme string
	host   string
}

func (t quoteOnlyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !t.allows(req) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, fmt.Errorf("%w: %s %s", ErrQuoteOnly, req.Method, req.URL.Path)
	}
	return t.next.RoundTrip(req)
}

func (t quoteOnlyTransport) allows(req *http.Request) bool {
	u := req.URL
	if u.Scheme != t.scheme || u.Host != t.host || u.User != nil || (req.Host != "" && req.Host != t.host) {
		return false
	}
	if u.RawPath != "" || path.Clean(u.Path) != u.Path {
		return false
	}
	if req.Method != http.MethodGet {
		return false
	}
	return strings.HasPrefix(u.Path, stocksDataPathPrefix)
}

func quoteDataURL(raw string) (*url.URL, error) {
	if strings.TrimSpace(raw) == "" {
		raw = BaseURLData
	}
	if err := validateBaseURL(execution.ModeLive, raw); err != nil {
		return nil, err
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid URL", ErrQuoteServer)
	}
	if strings.Trim(u.EscapedPath(), "/") != "" {
		return nil, fmt.Errorf("%w: data URL must not have a path, got %s", ErrQuoteServer, sanitizeBaseURL(raw))
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

func NewQuoteClient(cfg QuoteConfig) (*QuoteClient, error) {
	server, err := quoteDataURL(cfg.DataURL)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.APIKey) == "" || strings.TrimSpace(cfg.APISecret) == "" {
		return nil, ErrMissingCreds
	}
	httpClient := buildHTTPClient(cfg.RootCAs)
	baseTransport := httpClient.Transport
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	httpClient.Transport = quoteOnlyTransport{
		next:   baseTransport,
		scheme: server.Scheme,
		host:   server.Host,
	}
	inner := &Client{
		cfg: Config{
			Mode:       execution.ModePaper,
			BaseURL:    server.String(),
			DataURL:    server.String(),
			APIKey:     cfg.APIKey,
			APISecret:  cfg.APISecret,
			RootCAs:    cfg.RootCAs,
			provenance: cfg.provenance,
		},
		http: httpClient,
	}
	return &QuoteClient{inner: inner}, nil
}

type latestQuoteResp struct {
	Quote struct {
		BidPrice  decimalTicks `json:"bp"`
		BidSize   decimalTicks `json:"bs"`
		AskPrice  decimalTicks `json:"ap"`
		AskSize   decimalTicks `json:"as"`
		Timestamp string       `json:"t"`
	} `json:"quote"`
}

func (q *QuoteClient) FetchLatestQuote(ctx context.Context, symbol string) (Quote, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateSymbol(symbol); err != nil {
		return Quote{}, err
	}
	u := fmt.Sprintf("%s/v2/stocks/%s/quotes/latest", q.inner.cfg.DataURL, url.PathEscape(symbol))
	res, err := q.inner.doGet(ctx, u)
	if err != nil {
		return Quote{}, err
	}
	if res.statusCode != http.StatusOK {
		return Quote{}, q.inner.apiError("latest_quote", res.statusCode, res.body)
	}
	var out latestQuoteResp
	if err := json.Unmarshal(res.body, &out); err != nil {
		return Quote{}, fmt.Errorf("%w: decode quote: %w", execution.ErrPayloadInvalid, err)
	}
	bidPx, err := fixed.NewPrice(out.Quote.BidPrice.ticks)
	if err != nil {
		return Quote{}, err
	}
	askPx, err := fixed.NewPrice(out.Quote.AskPrice.ticks)
	if err != nil {
		return Quote{}, err
	}
	bidSz, err := fixed.NewQty(out.Quote.BidSize.ticks)
	if err != nil {
		return Quote{}, err
	}
	askSz, err := fixed.NewQty(out.Quote.AskSize.ticks)
	if err != nil {
		return Quote{}, err
	}
	return Quote{
		Symbol:    symbol,
		BidPrice:  bidPx,
		BidSize:   bidSz,
		AskPrice:  askPx,
		AskSize:   askSz,
		Timestamp: parseAlpacaOrderTime(out.Quote.Timestamp),
	}, nil
}

type latestTradeResp struct {
	Trade struct {
		Price     decimalTicks `json:"p"`
		Size      decimalTicks `json:"s"`
		Timestamp string       `json:"t"`
	} `json:"trade"`
}

func (q *QuoteClient) FetchLatestTrade(ctx context.Context, symbol string) (Trade, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateSymbol(symbol); err != nil {
		return Trade{}, err
	}
	u := fmt.Sprintf("%s/v2/stocks/%s/trades/latest", q.inner.cfg.DataURL, url.PathEscape(symbol))
	res, err := q.inner.doGet(ctx, u)
	if err != nil {
		return Trade{}, err
	}
	if res.statusCode != http.StatusOK {
		return Trade{}, q.inner.apiError("latest_trade", res.statusCode, res.body)
	}
	var out latestTradeResp
	if err := json.Unmarshal(res.body, &out); err != nil {
		return Trade{}, fmt.Errorf("%w: decode trade: %w", execution.ErrPayloadInvalid, err)
	}
	px, err := fixed.NewPrice(out.Trade.Price.ticks)
	if err != nil {
		return Trade{}, err
	}
	sz, err := fixed.NewQty(out.Trade.Size.ticks)
	if err != nil {
		return Trade{}, err
	}
	return Trade{
		Symbol:    symbol,
		Price:     px,
		Size:      sz,
		Timestamp: parseAlpacaOrderTime(out.Trade.Timestamp),
	}, nil
}

type alpacaBarRow struct {
	T string       `json:"t"`
	O decimalTicks `json:"o"`
	H decimalTicks `json:"h"`
	L decimalTicks `json:"l"`
	C decimalTicks `json:"c"`
	V decimalTicks `json:"v"`
}

type barsResp struct {
	Bars          []alpacaBarRow `json:"bars"`
	NextPageToken string         `json:"next_page_token"`
}

func (q *QuoteClient) FetchDailyBars(ctx context.Context, symbol string, from, to timeline.Date) ([]pit.MarketBar, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateSymbol(symbol); err != nil {
		return nil, err
	}
	params := url.Values{}
	params.Set("timeframe", "1Day")
	params.Set("limit", strconv.Itoa(maxDailyBars))
	if !from.IsZero() {
		params.Set("start", from.ISO())
	}
	if !to.IsZero() {
		params.Set("end", to.ISO())
	}
	u := fmt.Sprintf("%s/v2/stocks/%s/bars?%s", q.inner.cfg.DataURL, url.PathEscape(symbol), params.Encode())
	res, err := q.inner.doGet(ctx, u)
	if err != nil {
		return nil, err
	}
	if res.statusCode != http.StatusOK {
		return nil, q.inner.apiError("daily_bars", res.statusCode, res.body)
	}
	var out barsResp
	if err := json.Unmarshal(res.body, &out); err != nil {
		return nil, fmt.Errorf("%w: decode bars: %w", execution.ErrPayloadInvalid, err)
	}
	if out.NextPageToken != "" {
		return nil, fmt.Errorf("%w: daily bars of %s do not fit in one page of %d; request a shorter date range", ErrResponseTooLarge, symbol, maxDailyBars)
	}
	bars := make([]pit.MarketBar, 0, len(out.Bars))
	for _, b := range out.Bars {
		bar, err := marketBarFromAlpaca(symbol, b)
		if err != nil {
			return nil, err
		}
		bars = append(bars, bar)
	}
	return bars, nil
}

func marketBarFromAlpaca(symbol string, row alpacaBarRow) (pit.MarketBar, error) {
	ts, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(row.T))
	if err != nil {
		return pit.MarketBar{}, fmt.Errorf("%w: invalid bar timestamp %q", execution.ErrPayloadInvalid, row.T)
	}
	op, err := fixed.NewPrice(row.O.ticks)
	if err != nil {
		return pit.MarketBar{}, err
	}
	hp, err := fixed.NewPrice(row.H.ticks)
	if err != nil {
		return pit.MarketBar{}, err
	}
	lp, err := fixed.NewPrice(row.L.ticks)
	if err != nil {
		return pit.MarketBar{}, err
	}
	cp, err := fixed.NewPrice(row.C.ticks)
	if err != nil {
		return pit.MarketBar{}, err
	}
	vol, err := fixed.NewQty(row.V.ticks)
	if err != nil {
		return pit.MarketBar{}, err
	}
	return pit.MarketBar{
		Date:        timeline.DateFromNYMicros(timeline.UtcMicros(ts.UTC().UnixMicro())),
		Symbol:      symbol,
		Market:      instrument.MarketUS,
		RawOpen:     op,
		RawHigh:     hp,
		RawLow:      lp,
		RawClose:    cp,
		Volume:      vol,
		VerifiedRaw: true,
	}, nil
}
