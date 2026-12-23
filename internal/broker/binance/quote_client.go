package binance

import (
	"context"
	"encoding/json"
	"errors"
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

var (
	ErrQuoteOnly   = errors.New("binance: quote-only client refuses any request except market-data ticker and depth")
	ErrQuoteServer = errors.New("binance: base URL cannot serve quotes")
)

type QuoteConfig struct {
	Venue      Venue
	BaseURL    string
	WSURL      string
	APIKey     string
	provenance credentialProvenance
}

func (cfg QuoteConfig) String() string {
	return fmt.Sprintf(
		"binance.QuoteConfig{Venue:%s BaseURL:%s WSURL:%s APIKey:[REDACTED] Credentials:%s}",
		cfg.Venue.String(),
		sanitizeURLForLog(cfg.BaseURL),
		sanitizeURLForLog(cfg.WSURL),
		cfg.provenance.String(),
	)
}

func (cfg QuoteConfig) GoString() string {
	return cfg.String()
}

type QuoteClient struct {
	inner *Client
}

func quoteServerURL(venue Venue, raw string) (*url.URL, error) {
	if strings.TrimSpace(raw) == "" {
		raw = DefaultBaseURL(venue, execution.ModeLive)
	}
	if err := validateBaseURL(execution.ModeLive, raw); err != nil {
		return nil, err
	}
	base, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid URL", ErrQuoteServer)
	}
	if strings.Trim(base.EscapedPath(), "/") != "" {
		return nil, fmt.Errorf("%w: base URL must not have a path, got %s", ErrQuoteServer, sanitizeURLForLog(raw))
	}
	return &url.URL{Scheme: base.Scheme, Host: base.Host}, nil
}

func NewQuoteClient(cfg QuoteConfig) (*QuoteClient, error) {
	if cfg.Venue != VenueSpot && cfg.Venue != VenuePerp {
		return nil, fmt.Errorf("%w: unsupported venue %d", ErrInvalidConfig, cfg.Venue)
	}
	server, err := quoteServerURL(cfg.Venue, cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	wsURL := cfg.WSURL
	if wsURL == "" {
		wsURL = DefaultWSURL(cfg.Venue, execution.ModeLive)
	}
	inner := &Client{
		cfg: Config{
			Mode:       execution.ModeLive,
			Venue:      cfg.Venue,
			BaseURL:    server.String(),
			WSURL:      wsURL,
			APIKey:     cfg.APIKey,
			provenance: cfg.provenance,
		},
		http: &http.Client{
			Timeout: 15 * time.Second,
			Transport: quoteOnlyTransport{
				next:   http.DefaultTransport,
				scheme: server.Scheme,
				host:   server.Host,
			},
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return fmt.Errorf("%w: HTTP redirects are forbidden", ErrAPIRejected)
			},
		},
		nowFn:        time.Now,
		orderSymbols: make(map[string]string),
		assetSymbols: make(map[string]string),
	}
	return &QuoteClient{inner: inner}, nil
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
	if req == nil || req.URL == nil || req.Method != http.MethodGet {
		return false
	}
	u := req.URL
	if u.Scheme != t.scheme || u.Host != t.host || u.User != nil || (req.Host != "" && req.Host != t.host) {
		return false
	}
	if u.RawPath != "" || path.Clean(u.Path) != u.Path {
		return false
	}
	return isAllowedQuotePath(u.Path)
}

func isAllowedQuotePath(p string) bool {
	if p == "/api/v3/depth" || p == "/fapi/v1/depth" {
		return true
	}
	if rest, ok := strings.CutPrefix(p, "/api/v3/ticker/"); ok && rest != "" && !strings.Contains(rest, "/") {
		return true
	}
	if rest, ok := strings.CutPrefix(p, "/fapi/v1/ticker/"); ok && rest != "" && !strings.Contains(rest, "/") {
		return true
	}
	return false
}

func (q *QuoteClient) Venue() Venue {
	return q.inner.cfg.Venue
}

func (q *QuoteClient) market() instrument.Market {
	if q.inner.cfg.Venue == VenuePerp {
		return instrument.MarketCryptoPerp
	}
	return instrument.MarketCryptoSpot
}

func (q *QuoteClient) FetchPrice(ctx context.Context, symbol string) (fixed.Price, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateBinanceSymbol(symbol); err != nil {
		return fixed.Price{}, err
	}
	endpoint := "/api/v3/ticker/price"
	if q.inner.cfg.Venue == VenuePerp {
		endpoint = "/fapi/v1/ticker/price"
	}
	params := url.Values{}
	params.Set("symbol", symbol)
	res, err := q.inner.getPublic(ctx, endpoint, params)
	if err != nil {
		return fixed.Price{}, err
	}
	if res.statusCode != http.StatusOK {
		return fixed.Price{}, q.inner.apiError("ticker_price", res)
	}
	var out struct {
		Price string `json:"price"`
	}
	if err := json.Unmarshal(res.body, &out); err != nil {
		return fixed.Price{}, fmt.Errorf("%w: decode ticker price: %w", execution.ErrPayloadInvalid, err)
	}
	ticks, err := parseBinanceDecimal(out.Price)
	if err != nil {
		return fixed.Price{}, fmt.Errorf("%w: ticker price %q: %w", execution.ErrPayloadInvalid, out.Price, err)
	}
	return fixed.NewPrice(ticks)
}

func (q *QuoteClient) FetchQuoteL1(ctx context.Context, symbol string) (pit.QuoteL1, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateBinanceSymbol(symbol); err != nil {
		return pit.QuoteL1{}, err
	}
	endpoint := "/api/v3/ticker/bookTicker"
	if q.inner.cfg.Venue == VenuePerp {
		endpoint = "/fapi/v1/ticker/bookTicker"
	}
	params := url.Values{}
	params.Set("symbol", symbol)
	res, err := q.inner.getPublic(ctx, endpoint, params)
	if err != nil {
		return pit.QuoteL1{}, err
	}
	if res.statusCode != http.StatusOK {
		return pit.QuoteL1{}, q.inner.apiError("book_ticker", res)
	}
	return parseRESTBookTicker(symbol, q.market(), q.inner.now(), res.body)
}

func parseRESTBookTicker(symbol string, market instrument.Market, now time.Time, body []byte) (pit.QuoteL1, error) {
	var out struct {
		Symbol   string `json:"symbol"`
		BidPrice string `json:"bidPrice"`
		BidQty   string `json:"bidQty"`
		AskPrice string `json:"askPrice"`
		AskQty   string `json:"askQty"`
		Time     int64  `json:"time"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return pit.QuoteL1{}, fmt.Errorf("%w: decode bookTicker: %w", execution.ErrPayloadInvalid, err)
	}
	bidPx, bidQty, err := parsePriceQtyPair(out.BidPrice, out.BidQty)
	if err != nil {
		return pit.QuoteL1{}, err
	}
	askPx, askQty, err := parsePriceQtyPair(out.AskPrice, out.AskQty)
	if err != nil {
		return pit.QuoteL1{}, err
	}
	tsUs := timeline.UtcMicros(now.UTC().UnixMicro())
	if out.Time > 0 {
		tsUs = timeline.UtcMicros(out.Time * 1000)
	}
	return pit.QuoteL1{
		Symbol:      symbol,
		Market:      market,
		BidPrice:    bidPx,
		BidQty:      bidQty,
		AskPrice:    askPx,
		AskQty:      askQty,
		TimestampUs: tsUs,
	}, nil
}

func (q *QuoteClient) FetchDepthSnapshot(ctx context.Context, symbol string, limit int) (pit.OrderBookL2, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateBinanceSymbol(symbol); err != nil {
		return pit.OrderBookL2{}, err
	}
	if limit <= 0 {
		limit = 100
	}
	endpoint := "/api/v3/depth"
	if q.inner.cfg.Venue == VenuePerp {
		endpoint = "/fapi/v1/depth"
	}
	params := url.Values{}
	params.Set("symbol", symbol)
	params.Set("limit", strconv.Itoa(limit))
	res, err := q.inner.getPublic(ctx, endpoint, params)
	if err != nil {
		return pit.OrderBookL2{}, err
	}
	if res.statusCode != http.StatusOK {
		return pit.OrderBookL2{}, q.inner.apiError("depth_snapshot", res)
	}
	ob, _, err := parseRESTDepthSnapshot(symbol, q.market(), q.inner.now(), res.body)
	return ob, err
}
