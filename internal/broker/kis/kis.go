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
	maxContPages           = 50
)

var (
	ErrMissingCreds     = errors.New("kis: missing KIS credentials")
	ErrAPIRejected      = errors.New("kis: broker API rejected request")
	ErrResponseTooLarge = errors.New("kis: response exceeds size limit")
)

var (
	_ execution.ExecutionPort         = (*Client)(nil)
	_ execution.UnattributedOrderPort = (*Client)(nil)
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

type DualDailyBar struct {
	Bar      pit.MarketBar
	AdjClose fixed.Price
}

func currentKSTDate() timeline.Date {
	return timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))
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
		return ctx.Err()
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
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.minInterval <= 0 {
		return nil
	}
	c.reqMu.Lock()
	now := time.Now()
	prev := c.lastReq
	var wait time.Duration
	reserved := now
	if !prev.IsZero() {
		next := prev.Add(c.minInterval)
		if next.After(now) {
			wait = next.Sub(now)
			reserved = next
		}
	}
	c.lastReq = reserved
	c.reqMu.Unlock()

	if wait <= 0 {
		return nil
	}
	if err := sleepCtx(ctx, wait); err != nil {
		c.reqMu.Lock()
		if c.lastReq.Equal(reserved) {
			c.lastReq = prev
		}
		c.reqMu.Unlock()
		return err
	}
	return nil
}

func extractKISErrorCode(body []byte) string {
	var parsed struct {
		ErrorCode string `json:"error_code"`
		MsgCd     string `json:"msg_cd"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return ""
	}
	if code := strings.TrimSpace(parsed.MsgCd); code != "" {
		return code
	}
	return strings.TrimSpace(parsed.ErrorCode)
}

func isRateLimitBody(body []byte) bool {
	return extractKISErrorCode(body) == "EGW00201"
}

func isExpiredTokenCode(code string) bool {
	switch strings.TrimSpace(code) {
	case "EGW00121", "EGW00122", "EGW00123":
		return true
	default:
		return false
	}
}

func isExpiredTokenBody(body []byte) bool {
	return isExpiredTokenCode(extractKISErrorCode(body))
}

func (c *Client) doReadOnly(ctx context.Context, buildReq func(token string) (*http.Request, error)) (int, http.Header, []byte, error) {
	const maxRateRetries = 2
	tokenRefreshed := false
	rateRetries := 0
	for {
		tok, err := c.ensureToken(ctx)
		if err != nil {
			return 0, nil, nil, err
		}
		if err := c.pace(ctx); err != nil {
			return 0, nil, nil, err
		}
		req, err := buildReq(tok)
		if err != nil {
			return 0, nil, nil, err
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return 0, nil, nil, err
		}
		body, readErr := readBounded(resp.Body, MaxResponseBytes)
		_ = resp.Body.Close()
		if readErr != nil {
			return 0, nil, nil, readErr
		}
		if resp.StatusCode == http.StatusUnauthorized || isExpiredTokenBody(body) {
			c.invalidateToken(tok)
			if !tokenRefreshed {
				tokenRefreshed = true
				continue
			}
			return resp.StatusCode, resp.Header, body, nil
		}
		if isRateLimitBody(body) && rateRetries < maxRateRetries {
			rateRetries++
			if err := sleepCtx(ctx, c.rateRetryWait); err != nil {
				return 0, nil, nil, err
			}
			continue
		}
		return resp.StatusCode, resp.Header, body, nil
	}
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

func (c *Client) invalidateToken(failedTok string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if failedTok == "" || c.token == failedTok {
		c.token = ""
		c.expires = time.Time{}
	}
	if c.cfg.TokenCachePath == "" {
		return
	}
	if failedTok != "" {
		b, err := os.ReadFile(c.cfg.TokenCachePath)
		if err != nil {
			return
		}
		var ct cachedToken
		if json.Unmarshal(b, &ct) != nil || ct.AccessToken != failedTok {
			return
		}
	}
	_ = forward.WriteFileAtomic(c.cfg.TokenCachePath, []byte("{}"), 0o600)
}

func (c *Client) Mode() execution.Mode { return c.cfg.Mode }

func (c *Client) ensureToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if c.token != "" && time.Now().Before(c.expires.Add(-5*time.Minute)) {
		return c.token, nil
	}
	if c.loadCachedToken() {
		return c.token, nil
	}
	if err := c.pace(ctx); err != nil {
		return "", err
	}
	payload := map[string]string{
		"grant_type": "client_credentials",
		"appkey":     c.cfg.AppKey,
		"appsecret":  c.cfg.AppSecret,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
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
	q := url.Values{}
	q.Set("FID_COND_MRKT_DIV_CODE", "J")
	q.Set("FID_INPUT_ISCD", symbol)
	q.Set("FID_INPUT_DATE_1", fromYYYYMMDD)
	q.Set("FID_INPUT_DATE_2", toYYYYMMDD)
	q.Set("FID_PERIOD_DIV_CODE", "D")
	q.Set("FID_ORG_ADJ_PRC", adjFlag)
	u := strings.TrimRight(c.cfg.BaseURL, "/") + "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice?" + q.Encode()
	statusCode, _, body, err := c.doReadOnly(ctx, func(tok string) (*http.Request, error) {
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

func (c *Client) FetchDailyDualOHLCV(ctx context.Context, symbol string, market instrument.Market, fromDate, toDate timeline.Date) ([]DualDailyBar, error) {
	if ctx == nil {
		ctx = context.Background()
	}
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

	bars := make([]DualDailyBar, 0, len(keys))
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
		bars = append(bars, DualDailyBar{
			Bar: pit.MarketBar{
				Date:        dt,
				Symbol:      symbol,
				Market:      market,
				RawOpen:     row.Open,
				RawHigh:     row.High,
				RawLow:      row.Low,
				RawClose:    row.Close,
				PrevClose:   prevClose,
				Volume:      row.Volume,
				IsHalted:    isHalted,
				VerifiedRaw: hasAdj && !adjRow.Close.IsZero() && !isHalted && ohlcValid,
			},
			AdjClose: adjRow.Close,
		})
		if !row.Close.IsZero() {
			prevClose = row.Close
		}
	}
	return bars, nil
}

func (c *Client) FetchSymbolMeta(ctx context.Context, symbol string) (SymbolMeta, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateKRXSymbol(symbol); err != nil {
		return SymbolMeta{}, err
	}
	q := url.Values{}
	q.Set("FID_COND_MRKT_DIV_CODE", "J")
	q.Set("FID_INPUT_ISCD", symbol)
	u := strings.TrimRight(c.cfg.BaseURL, "/") + "/uapi/domestic-stock/v1/quotations/inquire-price?" + q.Encode()
	statusCode, _, body, err := c.doReadOnly(ctx, func(tok string) (*http.Request, error) {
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
	statusStr := strings.TrimSpace(out.Output.IscdStatClsCode)
	isDelisted := statusStr == "58"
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
		if !isDelisted {
			return SymbolMeta{}, fmt.Errorf("kis symbol meta %s: unknown market %q", symbol, mktName)
		}
	}
	return SymbolMeta{
		Symbol:     symbol,
		Market:     market,
		StatusCode: statusStr,
		IsDelisted: isDelisted,
	}, nil
}

func (c *Client) FetchCurrentPrice(ctx context.Context, symbol string) (fixed.Price, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateKRXSymbol(symbol); err != nil {
		return fixed.Price{}, err
	}
	q := url.Values{}
	q.Set("FID_COND_MRKT_DIV_CODE", "J")
	q.Set("FID_INPUT_ISCD", symbol)
	u := strings.TrimRight(c.cfg.BaseURL, "/") + "/uapi/domestic-stock/v1/quotations/inquire-price?" + q.Encode()
	statusCode, _, body, err := c.doReadOnly(ctx, func(tok string) (*http.Request, error) {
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
	if v <= 0 {
		return fixed.Price{}, fmt.Errorf("%w: non-positive current price %d", ErrAPIRejected, v)
	}
	return fixed.PriceFromInt(v)
}

func (c *Client) SubmitOrder(ctx context.Context, reqOrder execution.OrderRequest) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateKRXSymbol(reqOrder.Symbol); err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: %v", execution.ErrInvalidOrder, err)
	}
	if reqOrder.Market != 0 && reqOrder.Market != instrument.MarketKRXKOSPI && reqOrder.Market != instrument.MarketKRXKOSDAQ {
		return execution.OrderReport{}, fmt.Errorf("%w: unsupported KRX market %d", execution.ErrInvalidOrder, reqOrder.Market)
	}
	var trID string
	switch reqOrder.Side {
	case ledger.SideBuy:
		if c.cfg.Mode == execution.ModeLive {
			trID = "TTTC0802U"
		} else {
			trID = "VTTC0802U"
		}
	case ledger.SideSell:
		if c.cfg.Mode == execution.ModeLive {
			trID = "TTTC0801U"
		} else {
			trID = "VTTC0801U"
		}
	default:
		return execution.OrderReport{}, fmt.Errorf("%w: invalid order side %d", execution.ErrInvalidOrder, reqOrder.Side)
	}
	if reqOrder.Qty.Ticks() <= 0 || reqOrder.Qty.Ticks()%fixed.Scale != 0 {
		return execution.OrderReport{}, fmt.Errorf("%w: invalid KRX order qty ticks %d", execution.ErrInvalidOrder, reqOrder.Qty.Ticks())
	}
	if reqOrder.TIF == execution.TIFGTC || (reqOrder.TIF != 0 && reqOrder.TIF != execution.TIFDay) {
		return execution.OrderReport{}, fmt.Errorf("%w: unsupported time-in-force %d", execution.ErrInvalidOrder, reqOrder.TIF)
	}
	var ordDvsn, ordUnpr string
	switch reqOrder.Type {
	case execution.OrderLimit:
		if reqOrder.LimitPrice.Ticks() <= 0 || reqOrder.LimitPrice.Ticks()%fixed.Scale != 0 {
			return execution.OrderReport{}, fmt.Errorf("%w: limit order requires positive integer KRW limit price", execution.ErrInvalidOrder)
		}
		effMarket := reqOrder.Market
		if effMarket == 0 {
			effMarket = instrument.MarketKRXKOSPI
		}
		effDate := reqOrder.Date
		if effDate.IsZero() {
			effDate = currentKSTDate()
		}
		if !instrument.IsOnKRXTickGrid(reqOrder.LimitPrice, effMarket, effDate) {
			return execution.OrderReport{}, fmt.Errorf("%w: limit price %d off KRX tick grid", execution.ErrInvalidOrder, reqOrder.LimitPrice.Ticks())
		}
		ordDvsn = "00"
		ordUnpr = strconv.FormatInt(reqOrder.LimitPrice.Ticks()/fixed.Scale, 10)
	case execution.OrderMarket:
		if !reqOrder.LimitPrice.IsZero() {
			return execution.OrderReport{}, fmt.Errorf("%w: market order must not set limit price", execution.ErrInvalidOrder)
		}
		ordDvsn = "01"
		ordUnpr = "0"
	default:
		return execution.OrderReport{}, fmt.Errorf("%w: invalid order type %d", execution.ErrInvalidOrder, reqOrder.Type)
	}

	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tok, err := c.ensureToken(ctx)
	if err != nil {
		return execution.OrderReport{}, err
	}
	if err := c.pace(ctx); err != nil {
		return execution.OrderReport{}, err
	}
	payload := map[string]string{
		"CANO":         c.cfg.AccountNo,
		"ACNT_PRDT_CD": c.cfg.ProdCode,
		"PDNO":         reqOrder.Symbol,
		"ORD_DVSN":     ordDvsn,
		"ORD_QTY":      strconv.FormatInt(reqOrder.Qty.WholeInt(), 10),
		"ORD_UNPR":     ordUnpr,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return execution.OrderReport{}, err
	}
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
		if resp.StatusCode == http.StatusUnauthorized || isExpiredTokenBody(body) {
			c.invalidateToken(tok)
		}
		return execution.OrderReport{}, parseAPIError("order", resp.StatusCode, body)
	}
	var out struct {
		RtCd   string `json:"rt_cd"`
		MsgCd  string `json:"msg_cd"`
		Msg1   string `json:"msg1"`
		Output struct {
			KrxfwdgOrdOrgno string `json:"KRX_FWDG_ORD_ORGNO"`
			Odno            string `json:"ODNO"`
		} `json:"output"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return execution.OrderReport{}, err
	}
	if out.RtCd != "0" {
		if isExpiredTokenCode(out.MsgCd) || isExpiredTokenBody(body) {
			c.invalidateToken(tok)
			return execution.OrderReport{}, parseAPIError("order", resp.StatusCode, body)
		}
		reason := formatKISRejectReason(out.MsgCd, out.Msg1)
		return execution.OrderReport{
			ClientOrderID: reqOrder.ClientOrderID,
			State:         execution.StateRejected,
			RejectReason:  reason,
		}, fmt.Errorf("%w: %w: %s", execution.ErrOrderRejected, ErrAPIRejected, reason)
	}
	odno := strings.TrimSpace(out.Output.Odno)
	if odno == "" {
		return execution.OrderReport{}, fmt.Errorf("%w: empty ODNO in order response", ErrAPIRejected)
	}
	return execution.OrderReport{
		ClientOrderID: reqOrder.ClientOrderID,
		BrokerOrgNo:   strings.TrimSpace(out.Output.KrxfwdgOrdOrgno),
		BrokerOrderID: odno,
		State:         execution.StateAcked,
		Timestamp:     timeline.UtcMicros(time.Now().UTC().UnixMicro()),
	}, nil
}

func formatKISRejectReason(msgCd, msg1 string) string {
	cd := strings.TrimSpace(msgCd)
	m := strings.TrimSpace(msg1)
	if cd != "" && m != "" {
		return cd + ": " + m
	}
	if cd != "" {
		return cd
	}
	return m
}

func (c *Client) CancelOrder(ctx context.Context, req execution.CancelRequest) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(req.ClientOrderID) == "" {
		return execution.OrderReport{}, execution.ErrEmptyClientOrderID
	}
	brokerOrdID := strings.TrimSpace(req.BrokerOrderID)
	if brokerOrdID == "" {
		return execution.OrderReport{}, fmt.Errorf("%w: empty broker order id", execution.ErrInvalidOrder)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tok, err := c.ensureToken(ctx)
	if err != nil {
		return execution.OrderReport{}, err
	}
	if err := c.pace(ctx); err != nil {
		return execution.OrderReport{}, err
	}
	trID := "VTTC0803U"
	if c.cfg.Mode == execution.ModeLive {
		trID = "TTTC0803U"
	}
	orgNo := strings.TrimSpace(req.BrokerOrgNo)
	payload := map[string]string{
		"CANO":               c.cfg.AccountNo,
		"ACNT_PRDT_CD":       c.cfg.ProdCode,
		"KRX_FWDG_ORD_ORGNO": orgNo,
		"ORGN_ODNO":          brokerOrdID,
		"ORD_DVSN":           "00",
		"RVSE_CNCL_DVSN_CD":  "02",
		"ORD_QTY":            "0",
		"ORD_UNPR":           "0",
		"QTY_ALL_ORD_YN":     "Y",
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return execution.OrderReport{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.cfg.BaseURL, "/")+"/uapi/domestic-stock/v1/trading/order-rvsecncl", bytes.NewReader(raw))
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
		if resp.StatusCode == http.StatusUnauthorized || isExpiredTokenBody(body) {
			c.invalidateToken(tok)
		}
		return execution.OrderReport{}, parseAPIError("cancel", resp.StatusCode, body)
	}
	var out struct {
		RtCd   string `json:"rt_cd"`
		MsgCd  string `json:"msg_cd"`
		Msg1   string `json:"msg1"`
		Output struct {
			KrxfwdgOrdOrgno string `json:"KRX_FWDG_ORD_ORGNO"`
			Odno            string `json:"ODNO"`
		} `json:"output"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return execution.OrderReport{}, err
	}
	if out.RtCd != "0" {
		if isExpiredTokenCode(out.MsgCd) || isExpiredTokenBody(body) {
			c.invalidateToken(tok)
			return execution.OrderReport{}, parseAPIError("cancel", resp.StatusCode, body)
		}
		return execution.OrderReport{}, fmt.Errorf("%w: %s", execution.ErrCancelDenied, formatKISRejectReason(out.MsgCd, out.Msg1))
	}
	if orgNo == "" {
		orgNo = strings.TrimSpace(out.Output.KrxfwdgOrdOrgno)
	}
	qRep, qErr := c.QueryOrder(ctx, req.ClientOrderID, orgNo, brokerOrdID, req.Date)
	if qErr != nil {
		return execution.OrderReport{}, qErr
	}
	outOrg := qRep.BrokerOrgNo
	if outOrg == "" {
		outOrg = orgNo
	}
	return execution.OrderReport{
		ClientOrderID:   req.ClientOrderID,
		BrokerOrgNo:     outOrg,
		BrokerOrderID:   brokerOrdID,
		State:           qRep.State,
		FilledQty:       qRep.FilledQty,
		AvgFillPrice:    qRep.AvgFillPrice,
		CumFillNotional: qRep.CumFillNotional,
		Timestamp:       timeline.UtcMicros(time.Now().UTC().UnixMicro()),
	}, nil
}

type kisDailyCcldRow struct {
	OrdGnoBrno string `json:"ord_gno_brno"`
	Odno       string `json:"odno"`
	Pdno       string `json:"pdno"`
	SllBuyDvsn string `json:"sll_buy_dvsn_cd"`
	OrdQty     string `json:"ord_qty"`
	TotCcldQty string `json:"tot_ccld_qty"`
	TotCcldAmt string `json:"tot_ccld_amt"`
	CcldQty    string `json:"ccld_qty"`
	CcldUnpr   string `json:"ccld_unpr"`
	RmnQty     string `json:"rmn_qty"`
	CnclYn     string `json:"cncl_yn"`
	AvgPrvs    string `json:"avg_prvs"`
}

type aggregatedCcldOrder struct {
	OrgNo           string
	Odno            string
	Symbol          string
	Side            ledger.Side
	OrderQty        fixed.Qty
	FilledQty       fixed.Qty
	RemainingQty    fixed.Qty
	AvgFillPrice    fixed.Price
	CumFillNotional fixed.Notional
	IsCanceled      bool
	State           execution.OrderState
}

type ccldOrderAccumulator struct {
	orgNo                 string
	odno                  string
	symbol                string
	side                  ledger.Side
	hasOrdQty             bool
	maxOrdTicks           int64
	maxTotCcldTicks       int64
	bestTotForAmt         int64
	maxTotCcldAmtTicks    int64
	sumCcldTicks          int64
	hasRmnQty             bool
	minRmnTicks           int64
	isCanceled            bool
	bestTotForAvg         int64
	avgFromMaxTot         fixed.Price
	lastPosAvgPrvs        fixed.Price
	lastPosCcldUnpr       fixed.Price
	weightedNotionalTicks int64
	weightedQtyTicks      int64
}

func aggregateDailyCcldRows(rows []kisDailyCcldRow) ([]aggregatedCcldOrder, error) {
	var ordered []*ccldOrderAccumulator
	byOdno := make(map[string][]*ccldOrderAccumulator)

	for _, row := range rows {
		odno := strings.TrimSpace(row.Odno)
		if odno == "" {
			continue
		}
		orgNo := strings.TrimSpace(row.OrdGnoBrno)
		var acc *ccldOrderAccumulator
		for _, cand := range byOdno[odno] {
			if cand.orgNo == orgNo || cand.orgNo == "" || orgNo == "" {
				acc = cand
				if acc.orgNo == "" && orgNo != "" {
					acc.orgNo = orgNo
				}
				break
			}
		}
		if acc == nil {
			acc = &ccldOrderAccumulator{orgNo: orgNo, odno: odno}
			ordered = append(ordered, acc)
			byOdno[odno] = append(byOdno[odno], acc)
		}

		pdno := strings.TrimSpace(row.Pdno)
		if pdno != "" {
			if acc.symbol == "" {
				acc.symbol = pdno
			} else if acc.symbol != pdno {
				return nil, fmt.Errorf("%w: conflicting pdno %q vs %q on %s", execution.ErrPayloadInvalid, acc.symbol, pdno, odno)
			}
		}

		var rowSide ledger.Side
		switch strings.TrimSpace(row.SllBuyDvsn) {
		case "":
			rowSide = 0
		case "01":
			rowSide = ledger.SideSell
		case "02":
			rowSide = ledger.SideBuy
		default:
			return nil, fmt.Errorf("kis ccld order %s: invalid sll_buy_dvsn_cd %q", odno, row.SllBuyDvsn)
		}
		if rowSide != 0 {
			if acc.side == 0 {
				acc.side = rowSide
			} else if acc.side != rowSide {
				return nil, fmt.Errorf("%w: conflicting side on %s", execution.ErrPayloadInvalid, odno)
			}
		}

		var rowOrdTicks int64
		if ordRaw := strings.TrimSpace(row.OrdQty); ordRaw != "" {
			ordQty, err := parseKISQty(ordRaw)
			if err != nil {
				return nil, fmt.Errorf("kis ccld order %s ord_qty %q: %w", odno, row.OrdQty, err)
			}
			rowOrdTicks = ordQty.Ticks()
			acc.hasOrdQty = true
			if rowOrdTicks > acc.maxOrdTicks {
				acc.maxOrdTicks = rowOrdTicks
			}
		}

		var rowTotTicks int64
		if totRaw := strings.TrimSpace(row.TotCcldQty); totRaw != "" {
			totQty, err := parseKISQty(totRaw)
			if err != nil {
				return nil, fmt.Errorf("kis ccld order %s tot_ccld_qty %q: %w", odno, row.TotCcldQty, err)
			}
			rowTotTicks = totQty.Ticks()
			if rowOrdTicks > 0 && rowTotTicks > rowOrdTicks {
				return nil, fmt.Errorf("%w: inconsistent ccld quantities ord=%d filled=%d", execution.ErrPayloadInvalid, rowOrdTicks, rowTotTicks)
			}
			if rowTotTicks > acc.maxTotCcldTicks {
				acc.maxTotCcldTicks = rowTotTicks
			}
		}

		if totAmtRaw := strings.TrimSpace(row.TotCcldAmt); totAmtRaw != "" {
			amtTicks, err := fixed.ParseDecimal(totAmtRaw)
			if err != nil {
				return nil, fmt.Errorf("kis ccld order %s tot_ccld_amt %q: %w", odno, row.TotCcldAmt, err)
			}
			amtNot, err := fixed.NewNotional(amtTicks)
			if err != nil {
				return nil, fmt.Errorf("kis ccld order %s tot_ccld_amt %q: %w", odno, row.TotCcldAmt, err)
			}
			if amtNot.Ticks() > 0 && (rowTotTicks > acc.bestTotForAmt || (rowTotTicks == acc.bestTotForAmt && amtNot.Ticks() > acc.maxTotCcldAmtTicks)) {
				acc.bestTotForAmt = rowTotTicks
				acc.maxTotCcldAmtTicks = amtNot.Ticks()
			}
		}

		var rowFillQty fixed.Qty
		if ccldRaw := strings.TrimSpace(row.CcldQty); ccldRaw != "" {
			cq, err := parseKISQty(ccldRaw)
			if err != nil {
				return nil, fmt.Errorf("kis ccld order %s ccld_qty %q: %w", odno, row.CcldQty, err)
			}
			rowFillQty = cq
			sumTicks, err := fixed.CheckedAdd(acc.sumCcldTicks, cq.Ticks())
			if err != nil {
				return nil, err
			}
			acc.sumCcldTicks = sumTicks
		}

		if rmnRaw := strings.TrimSpace(row.RmnQty); rmnRaw != "" {
			rmnQty, err := parseKISQty(rmnRaw)
			if err != nil {
				return nil, fmt.Errorf("kis ccld order %s rmn_qty %q: %w", odno, row.RmnQty, err)
			}
			if rowOrdTicks > 0 && rmnQty.Ticks() > rowOrdTicks {
				return nil, fmt.Errorf("%w: inconsistent ccld quantities ord=%d rmn=%d", execution.ErrPayloadInvalid, rowOrdTicks, rmnQty.Ticks())
			}
			if !acc.hasRmnQty || rmnQty.Ticks() < acc.minRmnTicks {
				acc.minRmnTicks = rmnQty.Ticks()
				acc.hasRmnQty = true
			}
		}

		if strings.EqualFold(strings.TrimSpace(row.CnclYn), "Y") {
			acc.isCanceled = true
		}

		var rowAvgPx fixed.Price
		if avgRaw := strings.TrimSpace(row.AvgPrvs); avgRaw != "" {
			avgTicks, err := fixed.ParseDecimal(avgRaw)
			if err != nil {
				return nil, fmt.Errorf("kis ccld order %s avg_prvs %q: %w", odno, row.AvgPrvs, err)
			}
			rowAvgPx, err = fixed.NewPrice(avgTicks)
			if err != nil {
				return nil, fmt.Errorf("kis ccld order %s avg_prvs %q: %w", odno, row.AvgPrvs, err)
			}
		}
		var rowUnprPx fixed.Price
		if unprRaw := strings.TrimSpace(row.CcldUnpr); unprRaw != "" {
			unprTicks, err := fixed.ParseDecimal(unprRaw)
			if err != nil {
				return nil, fmt.Errorf("kis ccld order %s ccld_unpr %q: %w", odno, row.CcldUnpr, err)
			}
			rowUnprPx, err = fixed.NewPrice(unprTicks)
			if err != nil {
				return nil, fmt.Errorf("kis ccld order %s ccld_unpr %q: %w", odno, row.CcldUnpr, err)
			}
		}

		if rowTotTicks > acc.bestTotForAvg && rowAvgPx.Ticks() > 0 {
			acc.bestTotForAvg = rowTotTicks
			acc.avgFromMaxTot = rowAvgPx
		} else if rowTotTicks == acc.bestTotForAvg && rowTotTicks > 0 && acc.avgFromMaxTot.IsZero() && rowAvgPx.Ticks() > 0 {
			acc.avgFromMaxTot = rowAvgPx
		}
		if rowAvgPx.Ticks() > 0 {
			acc.lastPosAvgPrvs = rowAvgPx
		}
		if rowUnprPx.Ticks() > 0 {
			acc.lastPosCcldUnpr = rowUnprPx
			if rowFillQty.Ticks() > 0 {
				if notional, nErr := fixed.CalcNotional(rowUnprPx, rowFillQty); nErr == nil {
					if wNot, aErr := fixed.CheckedAdd(acc.weightedNotionalTicks, notional.Ticks()); aErr == nil {
						if wQty, qErr := fixed.CheckedAdd(acc.weightedQtyTicks, rowFillQty.Ticks()); qErr == nil {
							acc.weightedNotionalTicks = wNot
							acc.weightedQtyTicks = wQty
						}
					}
				}
			}
		}
	}

	out := make([]aggregatedCcldOrder, 0, len(ordered))
	for _, acc := range ordered {
		if !acc.hasOrdQty || acc.maxOrdTicks <= 0 {
			return nil, fmt.Errorf("%w: non-positive ord_qty on %s", execution.ErrPayloadInvalid, acc.odno)
		}
		filledTicks := acc.maxTotCcldTicks
		if filledTicks == 0 && acc.sumCcldTicks > 0 {
			filledTicks = acc.sumCcldTicks
		}
		if filledTicks > acc.maxOrdTicks {
			return nil, fmt.Errorf("%w: inconsistent ccld quantities ord=%d filled=%d on %s", execution.ErrPayloadInvalid, acc.maxOrdTicks, filledTicks, acc.odno)
		}
		isCanceled := acc.isCanceled
		if !isCanceled && filledTicks < acc.maxOrdTicks && acc.hasRmnQty && acc.minRmnTicks == 0 {
			isCanceled = true
		}
		var rmnTicks int64
		if filledTicks >= acc.maxOrdTicks || isCanceled {
			rmnTicks = 0
		} else if acc.hasRmnQty {
			rmnTicks = acc.minRmnTicks
			if maxRem := acc.maxOrdTicks - filledTicks; rmnTicks > maxRem {
				rmnTicks = maxRem
			}
		} else {
			rmnTicks = acc.maxOrdTicks - filledTicks
		}

		var state execution.OrderState
		if filledTicks >= acc.maxOrdTicks {
			filledTicks = acc.maxOrdTicks
			state = execution.StateFilled
		} else if isCanceled {
			state = execution.StateCanceled
		} else if filledTicks > 0 {
			state = execution.StatePartiallyFilled
		} else {
			state = execution.StateAcked
		}

		var avgPx fixed.Price
		if filledTicks > 0 {
			switch {
			case acc.avgFromMaxTot.Ticks() > 0:
				avgPx = acc.avgFromMaxTot
			case acc.lastPosAvgPrvs.Ticks() > 0:
				avgPx = acc.lastPosAvgPrvs
			case acc.weightedQtyTicks > 0:
				if vwapTicks, vErr := fixed.MulDivTrunc(acc.weightedNotionalTicks, fixed.Scale, acc.weightedQtyTicks); vErr == nil {
					avgPx, _ = fixed.NewPrice(vwapTicks)
				}
			case acc.lastPosCcldUnpr.Ticks() > 0:
				avgPx = acc.lastPosCcldUnpr
			case acc.maxTotCcldAmtTicks > 0 && acc.bestTotForAmt == filledTicks:
				if vwapTicks, vErr := fixed.MulDivTrunc(acc.maxTotCcldAmtTicks, fixed.Scale, filledTicks); vErr == nil {
					avgPx, _ = fixed.NewPrice(vwapTicks)
				}
			}
		}

		ordQty, err := fixed.NewQty(acc.maxOrdTicks)
		if err != nil {
			return nil, err
		}
		filledQty, err := fixed.NewQty(filledTicks)
		if err != nil {
			return nil, err
		}
		rmnQty, err := fixed.NewQty(rmnTicks)
		if err != nil {
			return nil, err
		}
		var cumNotional fixed.Notional
		if filledTicks > 0 {
			switch {
			case acc.maxTotCcldAmtTicks > 0 && acc.bestTotForAmt == filledTicks:
				cumNotional, err = fixed.NewNotional(acc.maxTotCcldAmtTicks)
				if err != nil {
					return nil, err
				}
			case acc.weightedQtyTicks == filledTicks && acc.weightedNotionalTicks > 0:
				cumNotional, err = fixed.NewNotional(acc.weightedNotionalTicks)
				if err != nil {
					return nil, err
				}
			case avgPx.Ticks() > 0:
				cumNotional, err = fixed.CalcNotional(avgPx, filledQty)
				if err != nil {
					return nil, err
				}
			}
		}
		out = append(out, aggregatedCcldOrder{
			OrgNo:           acc.orgNo,
			Odno:            acc.odno,
			Symbol:          acc.symbol,
			Side:            acc.side,
			OrderQty:        ordQty,
			FilledQty:       filledQty,
			RemainingQty:    rmnQty,
			AvgFillPrice:    avgPx,
			CumFillNotional: cumNotional,
			IsCanceled:      isCanceled,
			State:           state,
		})
	}
	return out, nil
}

func (c *Client) fetchDailyCcld(ctx context.Context, date timeline.Date, ccldDvsn, brokerOrgNo, brokerOrderID string) ([]kisDailyCcldRow, error) {
	effDate := date
	if effDate.IsZero() {
		effDate = currentKSTDate()
	}
	trID := "VTTC8001R"
	if c.cfg.Mode == execution.ModeLive {
		trID = "TTTC8001R"
	}
	dateCompact := effDate.Compact()
	var rows []kisDailyCcldRow
	fk100 := ""
	nk100 := ""
	reqTrCont := ""

	for page := 0; page < maxContPages; page++ {
		q := url.Values{}
		q.Set("CANO", c.cfg.AccountNo)
		q.Set("ACNT_PRDT_CD", c.cfg.ProdCode)
		q.Set("INQR_STRT_DT", dateCompact)
		q.Set("INQR_END_DT", dateCompact)
		q.Set("SLL_BUY_DVSN_CD", "00")
		q.Set("INQR_DVSN", "00")
		q.Set("PDNO", "")
		q.Set("CCLD_DVSN", ccldDvsn)
		q.Set("ORD_GNO_BRNO", strings.TrimSpace(brokerOrgNo))
		q.Set("ODNO", strings.TrimSpace(brokerOrderID))
		q.Set("INQR_DVSN_3", "00")
		q.Set("INQR_DVSN_1", "")
		q.Set("CTX_AREA_FK100", fk100)
		q.Set("CTX_AREA_NK100", nk100)
		u := strings.TrimRight(c.cfg.BaseURL, "/") + "/uapi/domestic-stock/v1/trading/inquire-daily-ccld?" + q.Encode()
		curTrCont := reqTrCont
		statusCode, hdr, body, err := c.doReadOnly(ctx, func(tok string) (*http.Request, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
			if err != nil {
				return nil, err
			}
			c.setHeaders(req, tok, trID)
			if curTrCont != "" {
				req.Header.Set("tr_cont", curTrCont)
			}
			return req, nil
		})
		if err != nil {
			return nil, err
		}
		if statusCode != http.StatusOK {
			return nil, parseAPIError("daily_ccld", statusCode, body)
		}
		var out struct {
			RtCd         string            `json:"rt_cd"`
			MsgCd        string            `json:"msg_cd"`
			Msg1         string            `json:"msg1"`
			CtxAreaFK100 string            `json:"ctx_area_fk100"`
			CtxAreaNK100 string            `json:"ctx_area_nk100"`
			Output1      []kisDailyCcldRow `json:"output1"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, err
		}
		if out.RtCd != "0" {
			return nil, fmt.Errorf("%w: %s", ErrAPIRejected, formatKISRejectReason(out.MsgCd, out.Msg1))
		}
		rows = append(rows, out.Output1...)

		respTrCont := ""
		if hdr != nil {
			respTrCont = strings.TrimSpace(hdr.Get("tr_cont"))
		}
		if respTrCont != "F" && respTrCont != "M" {
			return rows, nil
		}
		if (strings.TrimSpace(out.CtxAreaFK100) == "" && strings.TrimSpace(out.CtxAreaNK100) == "") ||
			(out.CtxAreaFK100 == fk100 && out.CtxAreaNK100 == nk100) {
			return nil, fmt.Errorf("kis daily_ccld: pagination stalled at page %d", page+1)
		}
		fk100 = out.CtxAreaFK100
		nk100 = out.CtxAreaNK100
		reqTrCont = "N"
	}
	return nil, fmt.Errorf("kis daily_ccld: exceeded max pagination pages (%d)", maxContPages)
}

func (c *Client) QueryOrder(ctx context.Context, clientOrderID, brokerOrgNo, brokerOrderID string, date timeline.Date) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(clientOrderID) == "" {
		return execution.OrderReport{}, execution.ErrEmptyClientOrderID
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	targetOrdID := strings.TrimSpace(brokerOrderID)
	targetOrgNo := strings.TrimSpace(brokerOrgNo)
	effDate := date
	if effDate.IsZero() {
		effDate = currentKSTDate()
	}
	rows, err := c.fetchDailyCcld(ctx, effDate, "00", targetOrgNo, targetOrdID)
	if err != nil {
		return execution.OrderReport{}, err
	}
	if targetOrdID == "" {
		if len(rows) == 0 {
			return execution.OrderReport{}, execution.ErrOrderNotFound
		}
		return execution.OrderReport{}, fmt.Errorf("%w: ambiguous order query with empty broker order id (%d rows)", ErrAPIRejected, len(rows))
	}

	aggregated, err := aggregateDailyCcldRows(rows)
	if err != nil {
		return execution.OrderReport{}, err
	}
	for _, agg := range aggregated {
		if agg.Odno != targetOrdID {
			continue
		}
		if targetOrgNo != "" && agg.OrgNo != "" && agg.OrgNo != targetOrgNo {
			continue
		}
		outOrg := agg.OrgNo
		if outOrg == "" {
			outOrg = targetOrgNo
		}
		return execution.OrderReport{
			ClientOrderID:   clientOrderID,
			BrokerOrgNo:     outOrg,
			BrokerOrderID:   agg.Odno,
			State:           agg.State,
			FilledQty:       agg.FilledQty,
			AvgFillPrice:    agg.AvgFillPrice,
			CumFillNotional: agg.CumFillNotional,
			Timestamp:       timeline.UtcMicros(time.Now().UTC().UnixMicro()),
		}, nil
	}
	return execution.OrderReport{}, execution.ErrOrderNotFound
}

func (c *Client) QueryUnattributedOrder(ctx context.Context, q execution.UnattributedOrderQuery) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cid := strings.TrimSpace(q.ClientOrderID)
	if cid == "" {
		return execution.OrderReport{}, execution.ErrEmptyClientOrderID
	}
	sym := strings.TrimSpace(q.Symbol)
	if sym == "" || (q.Side != ledger.SideBuy && q.Side != ledger.SideSell) || q.OrderQty.Ticks() <= 0 {
		return execution.OrderReport{}, execution.ErrInvalidOrder
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	effDate := q.Date
	if effDate.IsZero() && q.SentAtMicros > 0 {
		effDate = timeline.DateFromKSTMicros(q.SentAtMicros)
	}
	if effDate.IsZero() {
		effDate = currentKSTDate()
	}
	rows, err := c.fetchDailyCcld(ctx, effDate, "00", "", "")
	if err != nil {
		return execution.OrderReport{}, err
	}
	aggregated, err := aggregateDailyCcldRows(rows)
	if err != nil {
		return execution.OrderReport{}, err
	}
	var matches []aggregatedCcldOrder
	for _, agg := range aggregated {
		if q.ExcludeBrokerOrderIDs != nil && q.ExcludeBrokerOrderIDs[agg.Odno] {
			continue
		}
		if agg.Symbol == sym && agg.Side == q.Side && agg.OrderQty.Ticks() == q.OrderQty.Ticks() {
			matches = append(matches, agg)
		}
	}
	switch len(matches) {
	case 0:
		return execution.OrderReport{}, execution.ErrOrderNotFound
	case 1:
		m := matches[0]
		return execution.OrderReport{
			ClientOrderID:   cid,
			BrokerOrgNo:     m.OrgNo,
			BrokerOrderID:   m.Odno,
			State:           m.State,
			FilledQty:       m.FilledQty,
			AvgFillPrice:    m.AvgFillPrice,
			CumFillNotional: m.CumFillNotional,
			Timestamp:       timeline.UtcMicros(time.Now().UTC().UnixMicro()),
		}, nil
	default:
		return execution.OrderReport{}, fmt.Errorf("%w: %d matching unattributed orders", execution.ErrAmbiguousOrder, len(matches))
	}
}

func (c *Client) FetchAccountState(ctx context.Context) (execution.AccountState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	trID := "VTTC8434R"
	if c.cfg.Mode == execution.ModeLive {
		trID = "TTTC8434R"
	}

	positions := make(map[string]fixed.Qty)
	var cash fixed.Cash
	var settledCash fixed.Cash
	haveCash := false
	fk100 := ""
	nk100 := ""
	reqTrCont := ""
	balanceDone := false

	for page := 0; page < maxContPages; page++ {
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
		q.Set("CTX_AREA_FK100", fk100)
		q.Set("CTX_AREA_NK100", nk100)
		u := strings.TrimRight(c.cfg.BaseURL, "/") + "/uapi/domestic-stock/v1/trading/inquire-balance?" + q.Encode()
		curTrCont := reqTrCont
		statusCode, hdr, body, err := c.doReadOnly(ctx, func(tok string) (*http.Request, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
			if err != nil {
				return nil, err
			}
			c.setHeaders(req, tok, trID)
			if curTrCont != "" {
				req.Header.Set("tr_cont", curTrCont)
			}
			return req, nil
		})
		if err != nil {
			return execution.AccountState{}, err
		}
		if statusCode != http.StatusOK {
			return execution.AccountState{}, parseAPIError("balance", statusCode, body)
		}
		var out struct {
			RtCd         string `json:"rt_cd"`
			MsgCd        string `json:"msg_cd"`
			Msg1         string `json:"msg1"`
			CtxAreaFK100 string `json:"ctx_area_fk100"`
			CtxAreaNK100 string `json:"ctx_area_nk100"`
			Output1      []struct {
				Pdno    string `json:"pdno"`
				HldgQty string `json:"hldg_qty"`
			} `json:"output1"`
			Output2 []struct {
				DncaTotAmt      string `json:"dnca_tot_amt"`
				PrvsRcdlExccAmt string `json:"prvs_rcdl_excc_amt"`
			} `json:"output2"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return execution.AccountState{}, err
		}
		if out.RtCd != "0" {
			return execution.AccountState{}, fmt.Errorf("%w: %s", ErrAPIRejected, formatKISRejectReason(out.MsgCd, out.Msg1))
		}
		if len(out.Output2) > 0 {
			dncaVal, err := strconv.ParseInt(strings.TrimSpace(out.Output2[0].DncaTotAmt), 10, 64)
			if err != nil {
				return execution.AccountState{}, fmt.Errorf("kis balance dnca_tot_amt %q: %w", out.Output2[0].DncaTotAmt, err)
			}
			parsedCash, err := fixed.CashFromInt(dncaVal)
			if err != nil {
				return execution.AccountState{}, fmt.Errorf("kis balance dnca_tot_amt %q: %w", out.Output2[0].DncaTotAmt, err)
			}
			parsedSettled := parsedCash
			if prvsRaw := strings.TrimSpace(out.Output2[0].PrvsRcdlExccAmt); prvsRaw != "" {
				prvsVal, err := strconv.ParseInt(prvsRaw, 10, 64)
				if err != nil {
					return execution.AccountState{}, fmt.Errorf("kis balance prvs_rcdl_excc_amt %q: %w", out.Output2[0].PrvsRcdlExccAmt, err)
				}
				parsedSettled, err = fixed.CashFromInt(prvsVal)
				if err != nil {
					return execution.AccountState{}, fmt.Errorf("kis balance prvs_rcdl_excc_amt %q: %w", out.Output2[0].PrvsRcdlExccAmt, err)
				}
			}
			if !haveCash {
				cash = parsedCash
				settledCash = parsedSettled
				haveCash = true
			}
		}
		for _, p := range out.Output1 {
			sym := strings.TrimSpace(p.Pdno)
			if sym == "" && strings.TrimSpace(p.HldgQty) == "" {
				continue
			}
			if sym == "" {
				return execution.AccountState{}, fmt.Errorf("kis balance: empty pdno with hldg_qty %q", p.HldgQty)
			}
			qQty, err := parseKISQty(p.HldgQty)
			if err != nil {
				return execution.AccountState{}, fmt.Errorf("kis balance %s hldg_qty %q: %w", sym, p.HldgQty, err)
			}
			if qQty.Ticks() > 0 {
				sumTicks, err := fixed.CheckedAdd(positions[sym].Ticks(), qQty.Ticks())
				if err != nil {
					return execution.AccountState{}, err
				}
				sumQty, err := fixed.NewQty(sumTicks)
				if err != nil {
					return execution.AccountState{}, err
				}
				positions[sym] = sumQty
			}
		}

		respTrCont := ""
		if hdr != nil {
			respTrCont = strings.TrimSpace(hdr.Get("tr_cont"))
		}
		if respTrCont != "F" && respTrCont != "M" {
			balanceDone = true
			break
		}
		if (strings.TrimSpace(out.CtxAreaFK100) == "" && strings.TrimSpace(out.CtxAreaNK100) == "") ||
			(out.CtxAreaFK100 == fk100 && out.CtxAreaNK100 == nk100) {
			return execution.AccountState{}, fmt.Errorf("kis balance: pagination stalled at page %d", page+1)
		}
		fk100 = out.CtxAreaFK100
		nk100 = out.CtxAreaNK100
		reqTrCont = "N"
	}
	if !balanceDone {
		return execution.AccountState{}, fmt.Errorf("kis balance: exceeded max pagination pages (%d)", maxContPages)
	}
	if !haveCash {
		return execution.AccountState{}, fmt.Errorf("%w: balance response missing output2 cash summary", ErrAPIRejected)
	}

	openRows, err := c.fetchDailyCcld(ctx, currentKSTDate(), "02", "", "")
	if err != nil {
		return execution.AccountState{}, err
	}
	aggregatedOpen, err := aggregateDailyCcldRows(openRows)
	if err != nil {
		return execution.AccountState{}, err
	}
	var openOrders []execution.OpenBrokerOrder
	for _, agg := range aggregatedOpen {
		if agg.IsCanceled || agg.RemainingQty.Ticks() <= 0 || agg.FilledQty.Ticks() >= agg.OrderQty.Ticks() {
			continue
		}
		openOrders = append(openOrders, execution.OpenBrokerOrder{
			BrokerOrgNo:   agg.OrgNo,
			BrokerOrderID: agg.Odno,
			Symbol:        agg.Symbol,
			Side:          agg.Side,
			OrderQty:      agg.OrderQty,
			FilledQty:     agg.FilledQty,
			RemainingQty:  agg.RemainingQty,
		})
	}

	return execution.AccountState{
		Cash:             cash,
		SettledT2Cash:    settledCash,
		HasSettledT2Cash: true,
		Positions:        positions,
		OpenOrders:       openOrders,
	}, nil
}
