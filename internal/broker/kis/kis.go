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
	BaseURLLive  = "https://openapi.koreainvestment.com:9443"
	BaseURLPaper = "https://openapivts.koreainvestment.com:29443"
)

var (
	ErrMissingCreds = errors.New("kis: missing KIS credentials")
	ErrAPIRejected  = errors.New("kis: broker API rejected request")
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
	if cfg.AppKey == "" {
		if home, err := os.UserHomeDir(); err == nil {
			b, rErr := os.ReadFile(filepath.Join(home, ".config", "parangsae", "kis.json"))
			if rErr == nil {
				_ = json.Unmarshal(b, &cfg)
			}
		}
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
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			sum := sha256.Sum256([]byte(baseTrim + "|" + cfg.AppKey))
			cfg.TokenCachePath = filepath.Join(home, ".cache", "parangsae", fmt.Sprintf("kis_token_%s_%s.json", cfg.Mode.String(), hex.EncodeToString(sum[:6])))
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
		body, readErr := io.ReadAll(resp.Body)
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
	body, err := io.ReadAll(resp.Body)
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

func (c *Client) FetchDailyDualOHLCV(ctx context.Context, symbol string, market instrument.Market, fromDate, toDate timeline.Date) ([]pit.MarketBar, error) {
	rawResp, err := c.fetchDailyChart(ctx, symbol, fromDate.Compact(), toDate.Compact(), "1")
	if err != nil {
		return nil, err
	}
	adjResp, err := c.fetchDailyChart(ctx, symbol, fromDate.Compact(), toDate.Compact(), "0")
	if err != nil {
		return nil, err
	}
	adjByDate := make(map[string]fixed.Price, len(adjResp.Output2))
	for _, row := range adjResp.Output2 {
		v, err := strconv.ParseInt(strings.TrimSpace(row.StckClpr), 10, 64)
		if err == nil && v >= 0 {
			if p, err := fixed.PriceFromInt(v); err == nil {
				adjByDate[row.StckBsopDate] = p
			}
		}
	}
	bars := make([]pit.MarketBar, 0, len(rawResp.Output2))
	for i := len(rawResp.Output2) - 1; i >= 0; i-- {
		row := rawResp.Output2[i]
		dt, err := timeline.ParseDate(row.StckBsopDate)
		if err != nil {
			continue
		}
		o, _ := strconv.ParseInt(strings.TrimSpace(row.StckOprc), 10, 64)
		h, _ := strconv.ParseInt(strings.TrimSpace(row.StckHgpr), 10, 64)
		l, _ := strconv.ParseInt(strings.TrimSpace(row.StckLwpr), 10, 64)
		cl, _ := strconv.ParseInt(strings.TrimSpace(row.StckClpr), 10, 64)
		vol, _ := strconv.ParseInt(strings.TrimSpace(row.AcmlVol), 10, 64)
		po, _ := fixed.PriceFromInt(o)
		ph, _ := fixed.PriceFromInt(h)
		pl, _ := fixed.PriceFromInt(l)
		pc, _ := fixed.PriceFromInt(cl)
		qv, _ := fixed.QtyFromInt(vol)
		adjP, hasAdj := adjByDate[row.StckBsopDate]
		var prevC fixed.Price
		if len(bars) > 0 {
			prevC = bars[len(bars)-1].RawClose
		}
		bars = append(bars, pit.MarketBar{
			Date:        dt,
			Symbol:      symbol,
			Market:      market,
			RawOpen:     po,
			RawHigh:     ph,
			RawLow:      pl,
			RawClose:    pc,
			PrevClose:   prevC,
			AdjClose:    adjP,
			Volume:      qv,
			IsHalted:    o == 0 || vol == 0,
			VerifiedRaw: hasAdj && o > 0 && cl > 0,
		})
	}
	return bars, nil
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

func (c *Client) SubmitOrder(reqOrder execution.OrderRequest) (execution.OrderReport, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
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
	body, err := io.ReadAll(resp.Body)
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
		}, fmt.Errorf("%w: %s", ErrAPIRejected, out.Msg1)
	}
	return execution.OrderReport{
		ClientOrderID: reqOrder.ClientOrderID,
		BrokerOrderID: out.Output.Odno,
		State:         execution.StateAcked,
		Timestamp:     timeline.UtcMicros(time.Now().UTC().UnixMicro()),
	}, nil
}

func (c *Client) CancelOrder(clientOrderID string) error {
	if clientOrderID == "" {
		return fmt.Errorf("kis: empty order id")
	}
	return nil
}

func (c *Client) FetchAccountState() (execution.AccountState, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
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
		Cash:      cash,
		Positions: positions,
	}, nil
}
