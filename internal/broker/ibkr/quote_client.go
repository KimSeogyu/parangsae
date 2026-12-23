package ibkr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

const (
	marketDataPathPrefix = "/v1/api/iserver/marketdata/"
	trsrvPathPrefix      = "/v1/api/trsrv/"
)

type QuoteSnapshot struct {
	ConID     int64
	LastPrice fixed.Price
	BidPrice  fixed.Price
	AskPrice  fixed.Price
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
	return strings.HasPrefix(u.Path, marketDataPathPrefix) || strings.HasPrefix(u.Path, trsrvPathPrefix)
}

func quoteServerURL(raw string, insecureSkipVerify bool) (*url.URL, error) {
	if strings.TrimSpace(raw) == "" {
		raw = BaseURLDefault
	}
	if err := validateBaseURL(execution.ModeLive, raw, insecureSkipVerify); err != nil {
		return nil, err
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid URL", ErrQuoteServer)
	}
	if strings.Trim(u.EscapedPath(), "/") != "" {
		return nil, fmt.Errorf("%w: base URL must not have a path, got %s", ErrQuoteServer, sanitizeBaseURL(raw))
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

func NewQuoteClient(cfg QuoteConfig) (*QuoteClient, error) {
	server, err := quoteServerURL(cfg.BaseURL, cfg.InsecureSkipVerify)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.SessionCookie) == "" && strings.TrimSpace(cfg.Token) == "" {
		return nil, ErrMissingCreds
	}
	httpClient := buildHTTPClient(cfg.RootCAs, cfg.InsecureSkipVerify)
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
			Mode:               execution.ModePaper,
			BaseURL:            server.String(),
			SessionCookie:      cfg.SessionCookie,
			Token:              cfg.Token,
			InsecureSkipVerify: cfg.InsecureSkipVerify,
			RootCAs:            cfg.RootCAs,
			provenance:         cfg.provenance,
		},
		http:   httpClient,
		conIDs: make(map[string]int64),
	}
	return &QuoteClient{inner: inner}, nil
}

var errSeveralUSContracts = fmt.Errorf("%w: several US contracts", execution.ErrInvalidOrder)

type trsrvStockEntry struct {
	Contracts []struct {
		ConID int64 `json:"conid"`
		IsUS  bool  `json:"isUS"`
	} `json:"contracts"`
}

func (c *Client) resolveConID(ctx context.Context, symbol string) (int64, error) {
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	c.conMu.Lock()
	if id, ok := c.conIDs[sym]; ok && id > 0 {
		c.conMu.Unlock()
		return id, nil
	}
	c.conMu.Unlock()

	id, err := c.fetchContractID(ctx, sym)
	if err != nil {
		return 0, err
	}
	c.conMu.Lock()
	c.conIDs[sym] = id
	c.conMu.Unlock()
	return id, nil
}

func (c *Client) fetchContractID(ctx context.Context, symbol string) (int64, error) {
	u := c.cfg.BaseURL + "/v1/api/trsrv/stocks?symbols=" + url.QueryEscape(symbol)
	res, err := c.doGet(ctx, u)
	if err != nil {
		return 0, err
	}
	if res.statusCode != http.StatusOK {
		return 0, c.apiError("trsrv_stocks", res.statusCode, res.body)
	}
	var parsed map[string][]trsrvStockEntry
	if err := json.Unmarshal(res.body, &parsed); err != nil {
		return 0, fmt.Errorf("%w: decode trsrv/stocks: %w", execution.ErrPayloadInvalid, err)
	}
	return uniqueUSContractID(symbol, parsed[symbol])
}

func uniqueUSContractID(symbol string, entries []trsrvStockEntry) (int64, error) {
	var found int64
	for _, entry := range entries {
		for _, ctr := range entry.Contracts {
			if !ctr.IsUS || ctr.ConID <= 0 || ctr.ConID == found {
				continue
			}
			if found != 0 {
				return 0, fmt.Errorf("%w for symbol %s (%d, %d)", errSeveralUSContracts, symbol, found, ctr.ConID)
			}
			found = ctr.ConID
		}
	}
	if found == 0 {
		return 0, fmt.Errorf("%w: no US contract for symbol %s", execution.ErrInvalidOrder, symbol)
	}
	return found, nil
}

func (q *QuoteClient) FetchContractID(ctx context.Context, symbol string) (int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateSymbol(symbol); err != nil {
		return 0, err
	}
	return q.inner.resolveConID(ctx, symbol)
}

type ibkrSnapshotRow struct {
	ConID int64        `json:"conid"`
	Last  decimalTicks `json:"31"`
	Bid   decimalTicks `json:"84"`
	Ask   decimalTicks `json:"86"`
}

func (q *QuoteClient) FetchMarketDataSnapshot(ctx context.Context, conID int64) (QuoteSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if conID <= 0 {
		return QuoteSnapshot{}, fmt.Errorf("%w: non-positive conid %d", execution.ErrInvalidOrder, conID)
	}
	params := url.Values{}
	params.Set("conids", strconv.FormatInt(conID, 10))
	params.Set("fields", "31,84,86")
	u := q.inner.cfg.BaseURL + "/v1/api/iserver/marketdata/snapshot?" + params.Encode()
	res, err := q.inner.doGet(ctx, u)
	if err != nil {
		return QuoteSnapshot{}, err
	}
	if res.statusCode != http.StatusOK {
		return QuoteSnapshot{}, q.inner.apiError("marketdata_snapshot", res.statusCode, res.body)
	}
	var rows []ibkrSnapshotRow
	if err := json.Unmarshal(res.body, &rows); err != nil {
		return QuoteSnapshot{}, fmt.Errorf("%w: decode snapshot: %w", execution.ErrPayloadInvalid, err)
	}
	if len(rows) == 0 {
		return QuoteSnapshot{}, fmt.Errorf("%w: empty snapshot for conid %d", ErrAPIRejected, conID)
	}
	return snapshotFromRow(conID, rows[0])
}

func snapshotFromRow(conID int64, r ibkrSnapshotRow) (QuoteSnapshot, error) {
	lastPx, err := fixed.NewPrice(r.Last.ticks)
	if err != nil {
		return QuoteSnapshot{}, err
	}
	bidPx, err := fixed.NewPrice(r.Bid.ticks)
	if err != nil {
		return QuoteSnapshot{}, err
	}
	askPx, err := fixed.NewPrice(r.Ask.ticks)
	if err != nil {
		return QuoteSnapshot{}, err
	}
	return QuoteSnapshot{
		ConID:     conID,
		LastPrice: lastPx,
		BidPrice:  bidPx,
		AskPrice:  askPx,
	}, nil
}
