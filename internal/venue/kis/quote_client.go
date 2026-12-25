package kis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

const (
	tokenIssuePath       = "/oauth2/tokenP"
	quotationsPathPrefix = "/uapi/domestic-stock/v1/quotations/"
	statusNotTradable    = "58"
)

var ErrQuoteOnly = errors.New("kis: quote-only client refuses any request except token issuance and quotations")

type QuoteClient struct {
	inner *client
}

func NewQuoteClient(cfg QuoteConfig) (*QuoteClient, error) {
	server, err := quoteServerURL(cfg.Registry, cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	if cfg.AppKey == "" || cfg.AppSecret == "" {
		return nil, ErrMissingCreds
	}
	inner := newPacedClient(clientConfig{
		env:            spec.EnvLive,
		registry:       cfg.Registry,
		baseURL:        server.String(),
		appKey:         cfg.AppKey,
		appSecret:      cfg.AppSecret,
		tokenCachePath: cfg.TokenCachePath,
		provenance:     cfg.provenance,
	})
	inner.http.Transport = venuehttp.QuoteOnlyTransport{
		Next:    http.DefaultTransport,
		Server:  server,
		Allows:  allowsQuoteRequest,
		Refused: ErrQuoteOnly,
	}
	return &QuoteClient{inner: inner}, nil
}

func allowsQuoteRequest(method, path string) bool {
	switch method {
	case http.MethodPost:
		return path == tokenIssuePath
	case http.MethodGet:
		return strings.HasPrefix(path, quotationsPathPrefix)
	default:
		return false
	}
}

func (q *QuoteClient) FetchSymbolMeta(ctx context.Context, symbol string) (SymbolMeta, error) {
	return q.inner.fetchSymbolMeta(ctx, symbol)
}

func (q *QuoteClient) FetchDailyDualOHLCV(ctx context.Context, req DualOHLCVRequest) ([]DualDailyBar, error) {
	return q.inner.fetchDailyDualOHLCV(ctx, req)
}

func (c *client) fetchInquirePrice(ctx context.Context, symbol, op string) (httpResult, error) {
	if err := validateKRXSymbol(symbol); err != nil {
		return httpResult{}, err
	}
	q := url.Values{}
	q.Set("FID_COND_MRKT_DIV_CODE", "J")
	q.Set("FID_INPUT_ISCD", symbol)
	u := strings.TrimRight(c.cfg.baseURL, "/") + quotationsPathPrefix + "inquire-price?" + q.Encode()
	res, err := c.getReadOnly(ctx, u, "FHKST01010100", "")
	if err != nil {
		return httpResult{}, err
	}
	if res.statusCode != http.StatusOK {
		return httpResult{}, c.apiErrorWithToken(op, res)
	}
	return res, nil
}

func classifySymbolMarket(symbol, rawMarket string, isDelisted bool) (spec.Board, error) {
	mktName := strings.TrimSpace(rawMarket)
	mktUpper := strings.ToUpper(mktName)
	if strings.Contains(mktUpper, "KONEX") || strings.Contains(mktName, "코넥스") ||
		strings.Contains(mktUpper, "ETN") || strings.Contains(mktUpper, "ETF") || strings.Contains(mktUpper, "ELW") {
		return "", fmt.Errorf("kis symbol meta %s: unsupported market %q", symbol, mktName)
	}
	switch {
	case strings.HasPrefix(mktUpper, "KOSDAQ") || strings.Contains(mktName, "코스닥"):
		return spec.BoardKOSDAQ, nil
	case strings.HasPrefix(mktUpper, "KOSPI") || strings.Contains(mktName, "유가증권"):
		return spec.BoardKOSPI, nil
	case isDelisted:
		return "", nil
	default:
		return "", fmt.Errorf("kis symbol meta %s: unknown market %q", symbol, mktName)
	}
}

func (c *client) fetchSymbolMeta(ctx context.Context, symbol string) (SymbolMeta, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	res, err := c.fetchInquirePrice(ctx, symbol, "symbol_meta")
	if err != nil {
		return SymbolMeta{}, err
	}
	var out struct {
		RtCd   string `json:"rt_cd"`
		Msg1   string `json:"msg1"`
		Output struct {
			RprsMrktKorName string `json:"rprs_mrkt_kor_name"`
			IscdStatClsCode string `json:"iscd_stat_cls_code"`
		} `json:"output"`
	}
	if err := json.Unmarshal(res.body, &out); err != nil {
		return SymbolMeta{}, err
	}
	if out.RtCd != "0" {
		return SymbolMeta{}, fmt.Errorf("%w: %s", ErrAPIRejected, c.scrubWithToken(out.Msg1, res.token))
	}
	statusStr := strings.TrimSpace(out.Output.IscdStatClsCode)
	isDelisted := statusStr == statusNotTradable
	board, err := classifySymbolMarket(symbol, out.Output.RprsMrktKorName, isDelisted)
	if err != nil {
		return SymbolMeta{}, err
	}
	return SymbolMeta{
		Symbol:     symbol,
		Board:      board,
		StatusCode: statusStr,
		IsDelisted: isDelisted,
	}, nil
}
