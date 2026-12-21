package kis

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/forward"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/secrets"
	"parangsae/internal/timeline"
)

const (
	BaseURLLive            = "https://openapi.koreainvestment.com:9443"
	BaseURLPaper           = "https://openapivts.koreainvestment.com:29443"
	MaxResponseBytes int64 = 16 << 20
)

var (
	ErrMissingCreds     = errors.New("kis: missing KIS credentials")
	ErrAPIRejected      = errors.New("kis: broker API rejected request")
	ErrResponseTooLarge = errors.New("kis: response exceeds size limit")
)

type Config struct {
	Mode           execution.Mode
	BaseURL        string
	AppKey         string
	AppSecret      string
	AccountNo      string
	ProdCode       string
	TokenCachePath string
}

type SymbolMeta struct {
	Symbol     string
	Market     instrument.Market
	StatusCode string
	IsDelisted bool
}

func readBounded(r io.Reader, maxBytes int64) ([]byte, error) {
	lr := io.LimitReader(r, maxBytes+1)
	b, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > maxBytes {
		return nil, ErrResponseTooLarge
	}
	return b, nil
}

func validateKRXSymbol(symbol string) error {
	if len(symbol) != 6 {
		return fmt.Errorf("kis: invalid KRX symbol %q", symbol)
	}
	for i := 0; i < 6; i++ {
		ch := symbol[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'A' && ch <= 'Z')) {
			return fmt.Errorf("kis: invalid KRX symbol %q", symbol)
		}
	}
	return nil
}

func requirementsForMode(mode execution.Mode) ([]secrets.Requirement, []string, []string) {
	if mode == execution.ModeLive {
		return []secrets.Requirement{
				{Label: "app_key", Names: []string{"KIS_LIVE_APP_KEY", "KIS_APP_KEY", "KIS_APPKEY"}},
				{Label: "app_secret", Names: []string{"KIS_LIVE_APP_SECRET", "KIS_APP_SECRET", "KIS_APPSECRET"}},
				{Label: "account_no", Names: []string{"KIS_LIVE_ACCOUNT_NO", "KIS_ACCOUNT_NO", "KIS_CANO", "KIS_ACCOUNT"}},
			},
			[]string{"KIS_LIVE_PROD_CODE", "KIS_PROD_CODE", "KIS_ACNT_PRDT_CD"},
			[]string{"KIS_LIVE_BASE_URL", "KIS_BASE_URL"}
	}
	return []secrets.Requirement{
			{Label: "app_key", Names: []string{"KIS_PAPER_APP_KEY", "KIS_VTS_APP_KEY", "KIS_APP_KEY", "KIS_APPKEY"}},
			{Label: "app_secret", Names: []string{"KIS_PAPER_APP_SECRET", "KIS_VTS_APP_SECRET", "KIS_APP_SECRET", "KIS_APPSECRET"}},
			{Label: "account_no", Names: []string{"KIS_PAPER_ACCOUNT_NO", "KIS_VTS_ACCOUNT_NO", "KIS_ACCOUNT_NO", "KIS_CANO", "KIS_ACCOUNT"}},
		},
		[]string{"KIS_PAPER_PROD_CODE", "KIS_VTS_PROD_CODE", "KIS_PROD_CODE", "KIS_ACNT_PRDT_CD"},
		[]string{"KIS_PAPER_BASE_URL", "KIS_VTS_BASE_URL", "KIS_BASE_URL"}
}

func CredentialStatus(store *secrets.Store, mode execution.Mode) []secrets.FieldStatus {
	reqs, _, _ := requirementsForMode(mode)
	return store.Inspect(reqs)
}

func LoadConfigFromEnv(mode execution.Mode) (Config, error) {
	return LoadConfigFromStore(secrets.Load(), mode)
}

func LoadConfigFromStore(store *secrets.Store, mode execution.Mode) (Config, error) {
	reqs, prodNames, urlNames := requirementsForMode(mode)
	resolved, resolveErr := store.Resolve(reqs)
	baseURL, _, _, _ := store.Lookup(urlNames...)
	prodCode, _, _, _ := store.Lookup(prodNames...)
	cfg := Config{
		Mode:      mode,
		BaseURL:   baseURL,
		AppKey:    resolved["app_key"],
		AppSecret: resolved["app_secret"],
		AccountNo: resolved["account_no"],
		ProdCode:  prodCode,
	}
	if strings.Contains(cfg.AccountNo, "-") {
		parts := strings.SplitN(cfg.AccountNo, "-", 2)
		cfg.AccountNo = strings.TrimSpace(parts[0])
		if cfg.ProdCode == "" && len(parts) == 2 {
			cfg.ProdCode = strings.TrimSpace(parts[1])
		}
	}
	if cfg.ProdCode == "" {
		cfg.ProdCode = "01"
	}
	if cfg.BaseURL == "" {
		if mode == execution.ModeLive {
			cfg.BaseURL = BaseURLLive
		} else {
			cfg.BaseURL = BaseURLPaper
		}
	}
	if cfg.AppKey == "" || cfg.AppSecret == "" || cfg.AccountNo == "" {
		if resolveErr != nil {
			return Config{}, fmt.Errorf("%w: %v", ErrMissingCreds, resolveErr)
		}
		return Config{}, ErrMissingCreds
	}
	return cfg, nil
}

type Client struct {
	cfg           Config
	http          *http.Client
	mu            sync.Mutex
	token         string
	expires       time.Time
	reqMu         sync.Mutex
	lastReq       time.Time
	minInterval   time.Duration
	rateRetryWait time.Duration
}

func NewClient(cfg Config) (*Client, error) {
	if cfg.BaseURL == "" {
		if cfg.Mode == execution.ModeLive {
			cfg.BaseURL = BaseURLLive
		} else {
			cfg.BaseURL = BaseURLPaper
		}
	}
	if cfg.AppKey == "" || cfg.AppSecret == "" || cfg.AccountNo == "" {
		return nil, ErrMissingCreds
	}
	if cfg.ProdCode == "" {
		cfg.ProdCode = "01"
	}
	baseTrim := strings.TrimRight(cfg.BaseURL, "/")
	if cfg.TokenCachePath == "" && (baseTrim == BaseURLPaper || baseTrim == BaseURLLive) {
		if cacheDir, err := secrets.DefaultCacheDir(); err == nil && cacheDir != "" {
			sum := sha256.Sum256([]byte(baseTrim + "|" + cfg.AppKey))
			cfg.TokenCachePath = filepath.Join(cacheDir, fmt.Sprintf("kis_token_%s_%s.json", cfg.Mode.String(), hex.EncodeToString(sum[:6])))
		}
	}
	var minInterval time.Duration
	rateRetryWait := time.Millisecond
	switch baseTrim {
	case BaseURLPaper:
		minInterval = 650 * time.Millisecond
		rateRetryWait = 1100 * time.Millisecond
	case BaseURLLive:
		minInterval = 100 * time.Millisecond
		rateRetryWait = 1100 * time.Millisecond
	}
	return &Client{
		cfg:           cfg,
		http:          &http.Client{Timeout: 20 * time.Second},
		minInterval:   minInterval,
		rateRetryWait: rateRetryWait,
	}, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) pace(ctx context.Context) error {
	if c.minInterval <= 0 {
		return nil
	}
	c.reqMu.Lock()
	var wait time.Duration
	if !c.lastReq.IsZero() {
		elapsed := time.Since(c.lastReq)
		if elapsed < c.minInterval {
			wait = c.minInterval - elapsed
		}
	}
	c.lastReq = time.Now().Add(wait)
	c.reqMu.Unlock()
	return sleepCtx(ctx, wait)
}

func isRateLimitBody(body []byte) bool {
	var parsed struct {
		ErrorCode string `json:"error_code"`
		MsgCd     string `json:"msg_cd"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return false
	}
	return strings.TrimSpace(parsed.MsgCd) == "EGW00201" || strings.TrimSpace(parsed.ErrorCode) == "EGW00201"
}

func (c *Client) doReadOnly(ctx context.Context, buildReq func() (*http.Request, error)) (int, []byte, error) {
	const maxRetries = 2
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if err := c.pace(ctx); err != nil {
			return 0, nil, err
		}
		req, err := buildReq()
		if err != nil {
			return 0, nil, err
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return 0, nil, err
		}
		body, readErr := readBounded(resp.Body, MaxResponseBytes)
		_ = resp.Body.Close()
		if readErr != nil {
			return 0, nil, readErr
		}
		if resp.StatusCode != http.StatusOK && isRateLimitBody(body) && attempt < maxRetries {
			if err := sleepCtx(ctx, c.rateRetryWait); err != nil {
				return 0, nil, err
			}
			continue
		}
		return resp.StatusCode, body, nil
	}
	return 0, nil, ErrAPIRejected
}

type cachedToken struct {
	AccessToken   string `json:"access_token"`
	ExpiresAtUnix int64  `json:"expires_at_unix"`
}

func parseAPIError(op string, statusCode int, body []byte) error {
	var parsed struct {
		ErrorCode        string `json:"error_code"`
		ErrorDescription string `json:"error_description"`
		RtCd             string `json:"rt_cd"`
		MsgCd            string `json:"msg_cd"`
		Msg1             string `json:"msg1"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil {
		code := strings.TrimSpace(parsed.MsgCd)
		if code == "" {
			code = strings.TrimSpace(parsed.ErrorCode)
		}
		msg := strings.TrimSpace(parsed.Msg1)
		if msg == "" {
			msg = strings.TrimSpace(parsed.ErrorDescription)
		}
		if code != "" || msg != "" {
			return fmt.Errorf("%w: %s status=%d code=%s msg=%s", ErrAPIRejected, op, statusCode, code, msg)
		}
	}
	return fmt.Errorf("%w: %s status=%d", ErrAPIRejected, op, statusCode)
}

func (c *Client) loadCachedToken() bool {
	if c.cfg.TokenCachePath == "" {
		return false
	}
	b, err := os.ReadFile(c.cfg.TokenCachePath)
	if err != nil {
		return false
	}
	var ct cachedToken
	if err := json.Unmarshal(b, &ct); err != nil || ct.AccessToken == "" || ct.ExpiresAtUnix <= 0 {
		return false
	}
	exp := time.Unix(ct.ExpiresAtUnix, 0)
	if !time.Now().Before(exp.Add(-5 * time.Minute)) {
		return false
	}
	c.token = ct.AccessToken
	c.expires = exp
	return true
}

func (c *Client) saveCachedToken() {
	if c.cfg.TokenCachePath == "" || c.token == "" {
		return
	}
	raw, err := json.Marshal(cachedToken{
		AccessToken:   c.token,
		ExpiresAtUnix: c.expires.Unix(),
	})
	if err != nil {
		return
	}
	_ = forward.WriteFileAtomic(c.cfg.TokenCachePath, raw, 0o600)
}

func (c *Client) Mode() execution.Mode { return c.cfg.Mode }

func (c *Client) ensureToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.expires.Add(-5*time.Minute)) {
		return c.token, nil
	}
	if c.loadCachedToken() {
		return c.token, nil
	}
	payload := map[string]string{
		"grant_type": "client_credentials",
		"appkey":     c.cfg.AppKey,
		"appsecret":  c.cfg.AppSecret,
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.cfg.BaseURL, "/")+"/oauth2/tokenP", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := readBounded(resp.Body, MaxResponseBytes)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", parseAPIError("token", resp.StatusCode, body)
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.AccessToken == "" {
		return "", fmt.Errorf("%w: invalid token payload", ErrAPIRejected)
	}
	if out.ExpiresIn <= 0 {
		out.ExpiresIn = 3600
	}
	c.token = out.AccessToken
	c.expires = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
	c.saveCachedToken()
	return c.token, nil
}

func (c *Client) setHeaders(req *http.Request, token, trID string) {
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("authorization", "Bearer "+token)
	req.Header.Set("appkey", c.cfg.AppKey)
	req.Header.Set("appsecret", c.cfg.AppSecret)
	req.Header.Set("tr_id", trID)
	req.Header.Set("custtype", "P")
}

type kisDailyResp struct {
	RtCd    string `json:"rt_cd"`
	Msg1    string `json:"msg1"`
	Output2 []struct {
		StckBsopDate string `json:"stck_bsop_date"`
		StckOprc     string `json:"stck_oprc"`
		StckHgpr     string `json:"stck_hgpr"`
		StckLwpr     string `json:"stck_lwpr"`
		StckClpr     string `json:"stck_clpr"`
		AcmlVol      string `json:"acml_vol"`
	} `json:"output2"`
}

type kisDailyRow struct {
	Date   timeline.Date
	Open   fixed.Price
	High   fixed.Price
	Low    fixed.Price
	Close  fixed.Price
	Volume fixed.Qty
}

func parseKISPrice(raw string) (fixed.Price, error) {
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return fixed.Price{}, err
	}
	return fixed.PriceFromInt(v)
}

func parseKISQty(raw string) (fixed.Qty, error) {
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return fixed.Qty{}, err
	}
	return fixed.QtyFromInt(v)
}

func (c *Client) fetchDailyChart(ctx context.Context, symbol, fromYYYYMMDD, toYYYYMMDD, adjFlag string) (*kisDailyResp, error) {
	tok, err := c.ensureToken(ctx)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("FID_COND_MRKT_DIV_CODE", "J")
	q.Set("FID_INPUT_ISCD", symbol)
	q.Set("FID_INPUT_DATE_1", fromYYYYMMDD)
	q.Set("FID_INPUT_DATE_2", toYYYYMMDD)
	q.Set("FID_PERIOD_DIV_CODE", "D")
	q.Set("FID_ORG_ADJ_PRC", adjFlag)
	u := strings.TrimRight(c.cfg.BaseURL, "/") + "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice?" + q.Encode()
	statusCode, body, err := c.doReadOnly(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		c.setHeaders(req, tok, "FHKST03010100")
		return req, nil
	})
	if err != nil {
		return nil, err
	}
	if statusCode != http.StatusOK {
		return nil, parseAPIError("chart", statusCode, body)
	}
	var out kisDailyResp
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	if out.RtCd != "0" {
		return nil, fmt.Errorf("%w: %s", ErrAPIRejected, out.Msg1)
	}
	return &out, nil
}

func (c *Client) fetchDailySeries(ctx context.Context, symbol string, queryFrom, toDate timeline.Date, adjFlag string) (map[int]kisDailyRow, error) {
	maxPages := int(toDate.DaysSince(queryFrom))/50 + 16
	if maxPages < 16 {
		maxPages = 16
	}
	rowsByDate := make(map[int]kisDailyRow)
	curEnd := toDate
	for page := 0; page < maxPages; page++ {
		if curEnd.Before(queryFrom) {
			return rowsByDate, nil
		}
		resp, err := c.fetchDailyChart(ctx, symbol, queryFrom.Compact(), curEnd.Compact(), adjFlag)
		if err != nil {
			return nil, err
		}
		nonEmpty := 0
		var minBatchDate timeline.Date
		for _, row := range resp.Output2 {
			dateStr := strings.TrimSpace(row.StckBsopDate)
			if dateStr == "" {
				continue
			}
			nonEmpty++
			dt, err := timeline.ParseDate(dateStr)
			if err != nil {
				return nil, fmt.Errorf("kis chart %s %s: %w", symbol, dateStr, err)
			}
			po, err := parseKISPrice(row.StckOprc)
			if err != nil {
				return nil, fmt.Errorf("kis chart %s %s open: %w", symbol, dateStr, err)
			}
			ph, err := parseKISPrice(row.StckHgpr)
			if err != nil {
				return nil, fmt.Errorf("kis chart %s %s high: %w", symbol, dateStr, err)
			}
			pl, err := parseKISPrice(row.StckLwpr)
			if err != nil {
				return nil, fmt.Errorf("kis chart %s %s low: %w", symbol, dateStr, err)
			}
			pc, err := parseKISPrice(row.StckClpr)
			if err != nil {
				return nil, fmt.Errorf("kis chart %s %s close: %w", symbol, dateStr, err)
			}
			qv, err := parseKISQty(row.AcmlVol)
			if err != nil {
				return nil, fmt.Errorf("kis chart %s %s volume: %w", symbol, dateStr, err)
			}
			if minBatchDate.IsZero() || dt.Before(minBatchDate) {
				minBatchDate = dt
			}
			parsed := kisDailyRow{
				Date:   dt,
				Open:   po,
				High:   ph,
				Low:    pl,
				Close:  pc,
				Volume: qv,
			}
			key := dt.Int()
			if prev, exists := rowsByDate[key]; exists {
				if prev != parsed {
					return nil, fmt.Errorf("kis chart %s %s: conflicting duplicate OHLCV row", symbol, dt.ISO())
				}
			} else {
				rowsByDate[key] = parsed
			}
		}
		if nonEmpty == 0 || nonEmpty < 100 || !minBatchDate.After(queryFrom) {
			return rowsByDate, nil
		}
		nextEnd := minBatchDate.AddDays(-1)
		if !nextEnd.Before(curEnd) {
			return nil, fmt.Errorf("kis chart %s: pagination stalled at %s", symbol, curEnd.ISO())
		}
		curEnd = nextEnd
	}
	return nil, fmt.Errorf("kis chart %s: exceeded max pagination pages (%d)", symbol, maxPages)
}

func (c *Client) FetchDailyDualOHLCV(ctx context.Context, symbol string, market instrument.Market, fromDate, toDate timeline.Date) ([]pit.MarketBar, error) {
	if err := validateKRXSymbol(symbol); err != nil {
		return nil, err
	}
	if market != instrument.MarketKRXKOSPI && market != instrument.MarketKRXKOSDAQ {
		return nil, fmt.Errorf("kis: unsupported KRX market %v", market)
	}
	if fromDate.IsZero() || toDate.IsZero() || fromDate.After(toDate) {
		return nil, fmt.Errorf("kis: invalid date range %s..%s", fromDate.ISO(), toDate.ISO())
	}
	queryFrom := instrument.AddKRXTradingDays(fromDate, -5)
	rawByDate, err := c.fetchDailySeries(ctx, symbol, queryFrom, toDate, "1")
	if err != nil {
		return nil, err
	}
	adjByDate, err := c.fetchDailySeries(ctx, symbol, queryFrom, toDate, "0")
	if err != nil {
		return nil, err
	}
	keys := make([]int, 0, len(rawByDate))
	for k := range rawByDate {
		keys = append(keys, k)
	}
	sort.Ints(keys)

	bars := make([]pit.MarketBar, 0, len(keys))
	var prevClose fixed.Price
	for _, k := range keys {
		row := rawByDate[k]
		dt := row.Date
		if dt.After(toDate) {
			continue
		}
		if dt.Before(fromDate) {
			if !row.Close.IsZero() {
				prevClose = row.Close
			}
			continue
		}
		adjRow, hasAdj := adjByDate[k]
		isHalted := row.Open.IsZero() || row.Volume.IsZero()
		ohlcValid := !row.Open.IsZero() &&
			!row.High.IsZero() &&
			!row.Low.IsZero() &&
			!row.Close.IsZero() &&
			row.Low.Ticks() <= row.Open.Ticks() &&
			row.Open.Ticks() <= row.High.Ticks() &&
			row.Low.Ticks() <= row.Close.Ticks() &&
			row.Close.Ticks() <= row.High.Ticks()
		if !isHalted && !ohlcValid {
			return nil, fmt.Errorf("kis chart %s %s: invalid OHLC bounds", symbol, dt.ISO())
		}
		bars = append(bars, pit.MarketBar{
			Date:        dt,
			Symbol:      symbol,
			Market:      market,
			RawOpen:     row.Open,
			RawHigh:     row.High,
			RawLow:      row.Low,
			RawClose:    row.Close,
			PrevClose:   prevClose,
			AdjClose:    adjRow.Close,
			Volume:      row.Volume,
			IsHalted:    isHalted,
			VerifiedRaw: hasAdj && !adjRow.Close.IsZero() && !isHalted && ohlcValid,
		})
		if !row.Close.IsZero() {
			prevClose = row.Close
		}
	}
	return bars, nil
}

func (c *Client) FetchSymbolMeta(ctx context.Context, symbol string) (SymbolMeta, error) {
	if err := validateKRXSymbol(symbol); err != nil {
		return SymbolMeta{}, err
	}
	tok, err := c.ensureToken(ctx)
	if err != nil {
		return SymbolMeta{}, err
	}
	q := url.Values{}
	q.Set("FID_COND_MRKT_DIV_CODE", "J")
	q.Set("FID_INPUT_ISCD", symbol)
	u := strings.TrimRight(c.cfg.BaseURL, "/") + "/uapi/domestic-stock/v1/quotations/inquire-price?" + q.Encode()
	statusCode, body, err := c.doReadOnly(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		c.setHeaders(req, tok, "FHKST01010100")
		return req, nil
	})
	if err != nil {
		return SymbolMeta{}, err
	}
	if statusCode != http.StatusOK {
		return SymbolMeta{}, parseAPIError("symbol_meta", statusCode, body)
	}
	var out struct {
		RtCd   string `json:"rt_cd"`
		Msg1   string `json:"msg1"`
		Output struct {
			RprsMrktKorName string `json:"rprs_mrkt_kor_name"`
			IscdStatClsCode string `json:"iscd_stat_cls_code"`
		} `json:"output"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return SymbolMeta{}, err
	}
	if out.RtCd != "0" {
		return SymbolMeta{}, fmt.Errorf("%w: %s", ErrAPIRejected, out.Msg1)
	}
	mktName := strings.TrimSpace(out.Output.RprsMrktKorName)
	mktUpper := strings.ToUpper(mktName)
	if strings.Contains(mktUpper, "KONEX") || strings.Contains(mktName, "코넥스") ||
		strings.Contains(mktUpper, "ETN") || strings.Contains(mktUpper, "ETF") || strings.Contains(mktUpper, "ELW") {
		return SymbolMeta{}, fmt.Errorf("kis symbol meta %s: unsupported market %q", symbol, mktName)
	}
	var market instrument.Market
	switch {
	case strings.HasPrefix(mktUpper, "KOSDAQ") || strings.Contains(mktName, "코스닥"):
		market = instrument.MarketKRXKOSDAQ
	case strings.HasPrefix(mktUpper, "KOSPI") || strings.Contains(mktName, "유가증권"):
		market = instrument.MarketKRXKOSPI
	default:
		return SymbolMeta{}, fmt.Errorf("kis symbol meta %s: unknown market %q", symbol, mktName)
	}
	statusStr := strings.TrimSpace(out.Output.IscdStatClsCode)
	return SymbolMeta{
		Symbol:     symbol,
		Market:     market,
		StatusCode: statusStr,
		IsDelisted: statusStr == "58",
	}, nil
}

func (c *Client) FetchCurrentPrice(ctx context.Context, symbol string) (fixed.Price, error) {
	tok, err := c.ensureToken(ctx)
	if err != nil {
		return fixed.Price{}, err
	}
	q := url.Values{}
	q.Set("FID_COND_MRKT_DIV_CODE", "J")
	q.Set("FID_INPUT_ISCD", symbol)
	u := strings.TrimRight(c.cfg.BaseURL, "/") + "/uapi/domestic-stock/v1/quotations/inquire-price?" + q.Encode()
	statusCode, body, err := c.doReadOnly(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		c.setHeaders(req, tok, "FHKST01010100")
		return req, nil
	})
	if err != nil {
		return fixed.Price{}, err
	}
	if statusCode != http.StatusOK {
		return fixed.Price{}, parseAPIError("price", statusCode, body)
	}
	var out struct {
		RtCd   string `json:"rt_cd"`
		Msg1   string `json:"msg1"`
		Output struct {
			StckPrpr string `json:"stck_prpr"`
		} `json:"output"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return fixed.Price{}, err
	}
	if out.RtCd != "0" {
		return fixed.Price{}, fmt.Errorf("%w: %s", ErrAPIRejected, out.Msg1)
	}
	v, err := strconv.ParseInt(strings.TrimSpace(out.Output.StckPrpr), 10, 64)
	if err != nil {
		return fixed.Price{}, err
	}
	return fixed.PriceFromInt(v)
}

func (c *Client) SubmitOrder(ctx context.Context, reqOrder execution.OrderRequest) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tok, err := c.ensureToken(ctx)
	if err != nil {
		return execution.OrderReport{}, err
	}
	trID := "VTTC0802U"
	if reqOrder.Side == ledger.SideSell {
		trID = "VTTC0801U"
	}
	if c.cfg.Mode == execution.ModeLive {
		if reqOrder.Side == ledger.SideBuy {
			trID = "TTTC0802U"
		} else {
			trID = "TTTC0801U"
		}
	}
	ordDvsn := "01"
	ordUnpr := "0"
	if reqOrder.Type == execution.OrderLimit {
		ordDvsn = "00"
		ordUnpr = strconv.FormatInt(reqOrder.LimitPrice.Ticks()/fixed.Scale, 10)
	}
	payload := map[string]string{
		"CANO":         c.cfg.AccountNo,
		"ACNT_PRDT_CD": c.cfg.ProdCode,
		"PDNO":         reqOrder.Symbol,
		"ORD_DVSN":     ordDvsn,
		"ORD_QTY":      strconv.FormatInt(reqOrder.Qty.WholeInt(), 10),
		"ORD_UNPR":     ordUnpr,
	}
	raw, _ := json.Marshal(payload)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.cfg.BaseURL, "/")+"/uapi/domestic-stock/v1/trading/order-cash", bytes.NewReader(raw))
	if err != nil {
		return execution.OrderReport{}, err
	}
	c.setHeaders(httpReq, tok, trID)
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return execution.OrderReport{}, err
	}
	defer resp.Body.Close()
	body, err := readBounded(resp.Body, MaxResponseBytes)
	if err != nil {
		return execution.OrderReport{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return execution.OrderReport{}, parseAPIError("order", resp.StatusCode, body)
	}
	var out struct {
		RtCd   string `json:"rt_cd"`
		Msg1   string `json:"msg1"`
		Output struct {
			Odno string `json:"ODNO"`
		} `json:"output"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return execution.OrderReport{}, err
	}
	if out.RtCd != "0" {
		return execution.OrderReport{
			ClientOrderID: reqOrder.ClientOrderID,
			State:         execution.StateRejected,
			RejectReason:  out.Msg1,
		}, fmt.Errorf("%w: %w: %s", execution.ErrOrderRejected, ErrAPIRejected, out.Msg1)
	}
	return execution.OrderReport{
		ClientOrderID: reqOrder.ClientOrderID,
		BrokerOrderID: out.Output.Odno,
		State:         execution.StateAcked,
		Timestamp:     timeline.UtcMicros(time.Now().UTC().UnixMicro()),
	}, nil
}

func (c *Client) CancelOrder(_ context.Context, req execution.CancelRequest) (execution.OrderReport, error) {
	if req.ClientOrderID == "" {
		return execution.OrderReport{}, fmt.Errorf("kis: empty order id")
	}
	return execution.OrderReport{
		ClientOrderID: req.ClientOrderID,
		BrokerOrgNo:   req.BrokerOrgNo,
		BrokerOrderID: req.BrokerOrderID,
		State:         execution.StateCanceled,
	}, nil
}

func (c *Client) QueryOrder(_ context.Context, _, _, _ string, _ timeline.Date) (execution.OrderReport, error) {
	return execution.OrderReport{}, execution.ErrOrderNotFound
}

func (c *Client) FetchAccountState(ctx context.Context) (execution.AccountState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tok, err := c.ensureToken(ctx)
	if err != nil {
		return execution.AccountState{}, err
	}
	trID := "VTTC8434R"
	if c.cfg.Mode == execution.ModeLive {
		trID = "TTTC8434R"
	}
	q := url.Values{}
	q.Set("CANO", c.cfg.AccountNo)
	q.Set("ACNT_PRDT_CD", c.cfg.ProdCode)
	q.Set("AFHR_FLPR_YN", "N")
	q.Set("OFL_YN", "")
	q.Set("INQR_DVSN", "02")
	q.Set("UNPR_DVSN", "01")
	q.Set("FUND_STTL_ICLD_YN", "N")
	q.Set("FNCG_AMT_AUTO_RDPT_YN", "N")
	q.Set("PRCS_DVSN", "00")
	q.Set("CTX_AREA_FK100", "")
	q.Set("CTX_AREA_NK100", "")
	u := strings.TrimRight(c.cfg.BaseURL, "/") + "/uapi/domestic-stock/v1/trading/inquire-balance?" + q.Encode()
	statusCode, body, err := c.doReadOnly(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		c.setHeaders(req, tok, trID)
		return req, nil
	})
	if err != nil {
		return execution.AccountState{}, err
	}
	if statusCode != http.StatusOK {
		return execution.AccountState{}, parseAPIError("balance", statusCode, body)
	}
	var out struct {
		RtCd    string `json:"rt_cd"`
		Msg1    string `json:"msg1"`
		Output1 []struct {
			Pdno    string `json:"pdno"`
			HldgQty string `json:"hldg_qty"`
		} `json:"output1"`
		Output2 []struct {
			DncaTotAmt string `json:"dnca_tot_amt"`
		} `json:"output2"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return execution.AccountState{}, err
	}
	if out.RtCd != "0" {
		return execution.AccountState{}, fmt.Errorf("%w: %s", ErrAPIRejected, out.Msg1)
	}
	var cash fixed.Cash
	if len(out.Output2) > 0 {
		v, _ := strconv.ParseInt(strings.TrimSpace(out.Output2[0].DncaTotAmt), 10, 64)
		cash, _ = fixed.CashFromInt(v)
	}
	positions := make(map[string]fixed.Qty, len(out.Output1))
	for _, p := range out.Output1 {
		v, _ := strconv.ParseInt(strings.TrimSpace(p.HldgQty), 10, 64)
		if v > 0 {
			q, _ := fixed.QtyFromInt(v)
			positions[p.Pdno] = q
		}
	}
	return execution.AccountState{
		Cash:          cash,
		SettledT2Cash: cash,
		Positions:     positions,
	}, nil
}
