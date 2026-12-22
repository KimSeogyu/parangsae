package kis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
)

const (
	tokenIssuePath            = "/oauth2/tokenP"
	quotationsPathPrefix      = "/uapi/domestic-stock/v1/quotations/"
	unusedCredentialNameLabel = "unused"
)

var ErrQuoteOnly = errors.New("kis: quote-only client refuses any request except token issuance and quotations")

type SessionQuote struct {
	Symbol     string
	Price      fixed.Price
	UpperLimit fixed.Price
	LowerLimit fixed.Price
	Volume     fixed.Qty
}

type QuoteClient struct {
	inner *Client
}

func NewQuoteClient(cfg Config) (*QuoteClient, error) {
	if cfg.Mode != execution.ModeLive {
		return nil, fmt.Errorf("%w: quotes need the live credential set, got mode %s", ErrMissingCreds, cfg.Mode.String())
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = defaultBaseURL(cfg.Mode)
	}
	if err := validateBaseURL(cfg.Mode, cfg.BaseURL); err != nil {
		return nil, err
	}
	if cfg.AppKey == "" || cfg.AppSecret == "" {
		return nil, ErrMissingCreds
	}
	base, err := url.Parse(strings.TrimSpace(cfg.BaseURL))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid base URL", ErrInsecureBaseURL)
	}
	cfg.AccountNo, cfg.ProdCode = "", ""
	cfg.provenance.accountNoName, cfg.provenance.prodCodeFrom = unusedCredentialNameLabel, unusedCredentialNameLabel
	inner := newPacedClient(cfg)
	inner.http.Transport = quoteOnlyTransport{
		next:       http.DefaultTransport,
		scheme:     base.Scheme,
		host:       base.Host,
		pathPrefix: strings.TrimRight(base.Path, "/"),
	}
	return &QuoteClient{inner: inner}, nil
}

type quoteOnlyTransport struct {
	next       http.RoundTripper
	scheme     string
	host       string
	pathPrefix string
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
	rest, ok := strings.CutPrefix(u.Path, t.pathPrefix)
	if !ok || u.RawPath != "" || path.Clean(u.Path) != u.Path {
		return false
	}
	switch req.Method {
	case http.MethodPost:
		return rest == tokenIssuePath
	case http.MethodGet:
		return strings.HasPrefix(rest, quotationsPathPrefix)
	default:
		return false
	}
}

func (q *QuoteClient) FetchSymbolMeta(ctx context.Context, symbol string) (SymbolMeta, error) {
	return q.inner.FetchSymbolMeta(ctx, symbol)
}

func (q *QuoteClient) FetchCurrentPrice(ctx context.Context, symbol string) (fixed.Price, error) {
	return q.inner.FetchCurrentPrice(ctx, symbol)
}

func (q *QuoteClient) FetchDailyDualOHLCV(ctx context.Context, req DualOHLCVRequest) ([]DualDailyBar, error) {
	return q.inner.FetchDailyDualOHLCV(ctx, req)
}

func (q *QuoteClient) FetchSessionQuote(ctx context.Context, symbol string) (SessionQuote, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	res, err := q.inner.fetchInquirePrice(ctx, symbol, "session_quote")
	if err != nil {
		return SessionQuote{}, err
	}
	var out sessionQuoteResp
	if err := json.Unmarshal(res.body, &out); err != nil {
		return SessionQuote{}, err
	}
	if out.RtCd != "0" {
		return SessionQuote{}, fmt.Errorf("%w: %s", ErrAPIRejected, q.inner.scrubWithToken(out.Msg1, res.token))
	}
	return out.quote(symbol)
}

type sessionQuoteResp struct {
	RtCd   string `json:"rt_cd"`
	Msg1   string `json:"msg1"`
	Output struct {
		StckPrpr string `json:"stck_prpr"`
		StckMxpr string `json:"stck_mxpr"`
		StckLlam string `json:"stck_llam"`
		AcmlVol  string `json:"acml_vol"`
	} `json:"output"`
}

func (r sessionQuoteResp) quote(symbol string) (SessionQuote, error) {
	price, err := parseKISPrice(r.Output.StckPrpr)
	if err != nil {
		return SessionQuote{}, fmt.Errorf("kis session quote %s stck_prpr %q: %w", symbol, r.Output.StckPrpr, err)
	}
	upper, err := parseKISPrice(r.Output.StckMxpr)
	if err != nil {
		return SessionQuote{}, fmt.Errorf("kis session quote %s stck_mxpr %q: %w", symbol, r.Output.StckMxpr, err)
	}
	lower, err := parseKISPrice(r.Output.StckLlam)
	if err != nil {
		return SessionQuote{}, fmt.Errorf("kis session quote %s stck_llam %q: %w", symbol, r.Output.StckLlam, err)
	}
	volume, err := parseKISQty(r.Output.AcmlVol)
	if err != nil {
		return SessionQuote{}, fmt.Errorf("kis session quote %s acml_vol %q: %w", symbol, r.Output.AcmlVol, err)
	}
	if lower.Ticks() <= 0 || price.Ticks() < lower.Ticks() || price.Ticks() > upper.Ticks() {
		return SessionQuote{}, fmt.Errorf("%w: session quote %s price %s is outside its limits %s..%s", ErrAPIRejected, symbol, r.Output.StckPrpr, r.Output.StckLlam, r.Output.StckMxpr)
	}
	return SessionQuote{Symbol: symbol, Price: price, UpperLimit: upper, LowerLimit: lower, Volume: volume}, nil
}
