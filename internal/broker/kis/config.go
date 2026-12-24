package kis

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/venuehttp"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/timeline"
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

var tradingHosts = venuehttp.VenueHosts{
	Production: []string{"openapi.koreainvestment.com"},
	Sandbox:    []string{"openapivts.koreainvestment.com"},
}

var (
	_ execution.ExecutionPort         = (*Client)(nil)
	_ execution.UnattributedOrderPort = (*Client)(nil)
	_ execution.OrderValidator        = (*Client)(nil)
)

type Config struct {
	Mode           execution.Mode
	BaseURL        string
	AppKey         string
	AppSecret      string
	AccountNo      string
	ProdCode       string
	TokenCachePath string
	provenance     credentialProvenance
}

func (cfg Config) String() string {
	return fmt.Sprintf("kis.Config{Mode:%s BaseURL:%s AppKey:[REDACTED] AppSecret:[REDACTED] AccountNo:[REDACTED] ProdCode:[REDACTED] Credentials:%s}", cfg.Mode.String(), venuehttp.URLForLog(cfg.BaseURL), cfg.provenance.String())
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

const DailyRowFinalAfterClose = 150 * time.Minute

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

func currentKSTDate() timeline.Date {
	return timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))
}

func readBounded(r io.Reader, maxBytes int64) ([]byte, error) {
	return venuehttp.ReadBounded(r, maxBytes, ErrResponseTooLarge)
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

func NewClient(cfg Config) (*Client, error) {
	if cfg.BaseURL == "" {
		cfg.BaseURL = defaultBaseURL(cfg.Mode)
	}
	server, err := venuehttp.ParseBaseURL(cfg.Mode, cfg.BaseURL, ErrInsecureBaseURL)
	if err != nil {
		return nil, err
	}
	if err := tradingHosts.RequireModeHost(cfg.Mode, server); err != nil {
		return nil, fmt.Errorf("kis: %w", err)
	}
	if cfg.AppKey == "" || cfg.AppSecret == "" || cfg.AccountNo == "" {
		return nil, ErrMissingCreds
	}
	if cfg.ProdCode == "" {
		cfg.ProdCode = "01"
	}
	return newPacedClient(cfg), nil
}

func newPacedClient(cfg Config) *Client {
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
			Timeout:       20 * time.Second,
			CheckRedirect: venuehttp.RefuseRedirects(ErrAPIRejected),
		},
		minInterval:   minInterval,
		rateRetryWait: rateRetryWait,
	}
}
