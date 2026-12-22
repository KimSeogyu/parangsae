package kis

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/pit"
	"parangsae/internal/secrets"
	"parangsae/internal/timeline"
)

const (
	BaseURLLive                    = "https://openapi.koreainvestment.com:9443"
	BaseURLPaper                   = "https://openapivts.koreainvestment.com:29443"
	MaxResponseBytes         int64 = 16 << 20
	maxContPages                   = 50
	maxTokenCacheBytes       int64 = 64 * 1024
	maxTokenExpiresInSec     int64 = 30 * 24 * 3600
	unattributedSkewBeforeUs int64 = 10 * 1_000_000
	unattributedSkewAfterUs  int64 = 60 * 1_000_000
)

var (
	ErrMissingCreds     = errors.New("kis: missing KIS credentials")
	ErrAPIRejected      = errors.New("kis: broker API rejected request")
	ErrResponseTooLarge = errors.New("kis: response exceeds size limit")
	ErrInsecureBaseURL  = errors.New("kis: live mode requires https base URL")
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

func (cfg Config) String() string {
	return fmt.Sprintf("kis.Config{Mode:%s BaseURL:%s AppKey:[REDACTED] AppSecret:[REDACTED] AccountNo:[REDACTED] ProdCode:[REDACTED]}", cfg.Mode.String(), sanitizeBaseURLForLog(cfg.BaseURL))
}

func (cfg Config) GoString() string {
	return cfg.String()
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

type DualOHLCVRequest struct {
	Symbol   string
	Market   instrument.Market
	FromDate timeline.Date
	ToDate   timeline.Date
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

func (c *Client) Mode() execution.Mode { return c.cfg.Mode }

func sanitizeBaseURLForLog(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "[INVALID_URL]"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func validateBaseURL(mode execution.Mode, rawURL string) error {
	trimmed := strings.TrimSpace(rawURL)
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return fmt.Errorf("%w: invalid base URL", ErrInsecureBaseURL)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%w: base URL must not contain userinfo, query, or fragment", ErrInsecureBaseURL)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if mode == execution.ModeLive && !isLoopbackHost(u.Hostname()) {
			return fmt.Errorf("%w: got %s", ErrInsecureBaseURL, sanitizeBaseURLForLog(trimmed))
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported scheme %q", ErrInsecureBaseURL, u.Scheme)
	}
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
		if (ch < '0' || ch > '9') && (ch < 'A' || ch > 'Z') {
			return fmt.Errorf("kis: invalid KRX symbol %q", symbol)
		}
	}
	return nil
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

func defaultBaseURL(mode execution.Mode) string {
	if mode == execution.ModeLive {
		return BaseURLLive
	}
	return BaseURLPaper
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

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func splitAccountNo(accountNo, prodCode string) (string, string) {
	if head, tail, ok := strings.Cut(accountNo, "-"); ok {
		if prodCode == "" {
			prodCode = strings.TrimSpace(tail)
		}
		return strings.TrimSpace(head), prodCode
	}
	if len(accountNo) == 10 && isASCIIDigits(accountNo) {
		if prodCode == "" {
			prodCode = accountNo[8:]
		}
		return accountNo[:8], prodCode
	}
	return accountNo, prodCode
}

func LoadConfigFromStore(store *secrets.Store, mode execution.Mode) (Config, error) {
	reqs, prodNames, urlNames := requirementsForMode(mode)
	resolved, resolveErr := store.Resolve(reqs)
	baseRes, _ := store.Lookup(urlNames...)
	prodRes, _ := store.Lookup(prodNames...)
	cfg := Config{
		Mode:      mode,
		BaseURL:   baseRes.Value,
		AppKey:    resolved["app_key"],
		AppSecret: resolved["app_secret"],
		AccountNo: resolved["account_no"],
		ProdCode:  prodRes.Value,
	}
	cfg.AccountNo, cfg.ProdCode = splitAccountNo(cfg.AccountNo, cfg.ProdCode)
	if cfg.ProdCode == "" {
		cfg.ProdCode = "01"
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = defaultBaseURL(mode)
	}
	if cfg.AppKey == "" || cfg.AppSecret == "" || cfg.AccountNo == "" {
		if resolveErr != nil {
			return Config{}, fmt.Errorf("%w: %w", ErrMissingCreds, resolveErr)
		}
		return Config{}, ErrMissingCreds
	}
	return cfg, nil
}

func NewClient(cfg Config) (*Client, error) {
	if cfg.BaseURL == "" {
		cfg.BaseURL = defaultBaseURL(cfg.Mode)
	}
	if err := validateBaseURL(cfg.Mode, cfg.BaseURL); err != nil {
		return nil, err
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
		cfg: cfg,
		http: &http.Client{
			Timeout: 20 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return fmt.Errorf("%w: HTTP redirects are forbidden", ErrAPIRejected)
			},
		},
		minInterval:   minInterval,
		rateRetryWait: rateRetryWait,
	}, nil
}
