package binance

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

type Venue uint8

const (
	VenueSpot Venue = iota + 1
	VenuePerp
)

func (v Venue) String() string {
	switch v {
	case VenueSpot:
		return "spot"
	case VenuePerp:
		return "perp"
	default:
		return "unknown"
	}
}

const (
	SpotBaseURLLive     = "https://api.binance.com"
	SpotBaseURLPaper    = "https://testnet.binance.vision"
	SpotWSURLLive       = "wss://stream.binance.com:9443/ws"
	SpotWSURLPaper      = "wss://stream.testnet.binance.vision/ws"
	PerpBaseURLLive     = "https://fapi.binance.com"
	PerpBaseURLPaper    = "https://testnet.binancefuture.com"
	PerpWSURLLive       = "wss://fstream.binance.com/ws"
	PerpWSURLPaper      = "wss://stream.binancefuture.com/ws"
	MaxResponseBytes    = int64(16 << 20)
	DefaultRecvWindowMs = int64(5000)
	MaxRecvWindowMs     = int64(60000)
	defaultBanDuration  = 2 * time.Minute
)

var (
	ErrMissingCreds     = errors.New("binance: missing credentials")
	ErrAPIRejected      = errors.New("binance: broker API rejected request")
	ErrOrderTimeout     = errors.New("binance: order request status unknown after timeout")
	ErrRateLimited      = errors.New("binance: rate limited")
	ErrIPBanned         = errors.New("binance: ip banned by exchange")
	ErrResponseTooLarge = errors.New("binance: response exceeds size limit")
	ErrInsecureBaseURL  = errors.New("binance: live mode requires https base URL")
	ErrInvalidConfig    = errors.New("binance: invalid configuration")
	ErrFeedIdle         = errors.New("binance: websocket feed sent no market data")
)

var (
	_ execution.ExecutionPort         = (*Client)(nil)
	_ execution.UnattributedOrderPort = (*Client)(nil)
	_ execution.OrderValidator        = (*Client)(nil)
)

type Config struct {
	Mode              execution.Mode
	Venue             Venue
	BaseURL           string
	WSURL             string
	APIKey            string
	APISecret         string
	Ed25519PrivateKey string
	RecvWindowMs      int64
	TimeOffsetMs      int64
	QuoteCurrency     ledger.Currency
	SpotAssetSymbols  map[string]string
	provenance        credentialProvenance
}

func (cfg Config) String() string {
	return fmt.Sprintf(
		"binance.Config{Mode:%s Venue:%s BaseURL:%s WSURL:%s APIKey:[REDACTED] APISecret:[REDACTED] Ed25519Key:[REDACTED] Credentials:%s}",
		cfg.Mode.String(),
		cfg.Venue.String(),
		sanitizeURLForLog(cfg.BaseURL),
		sanitizeURLForLog(cfg.WSURL),
		cfg.provenance.String(),
	)
}

func (cfg Config) GoString() string {
	return cfg.String()
}

type Client struct {
	cfg          Config
	http         *http.Client
	edKey        ed25519.PrivateKey
	timeOffsetMs atomic.Int64
	banMu        sync.Mutex
	bannedUntil  time.Time
	banReason    string
	nowFn        func() time.Time
	symMu        sync.RWMutex
	orderSymbols map[string]string
	assetSymbols map[string]string
}

func (c *Client) Mode() execution.Mode {
	return c.cfg.Mode
}

func (c *Client) Venue() Venue {
	return c.cfg.Venue
}

func DefaultBaseURL(venue Venue, mode execution.Mode) string {
	if venue == VenuePerp {
		if mode == execution.ModeLive {
			return PerpBaseURLLive
		}
		return PerpBaseURLPaper
	}
	if mode == execution.ModeLive {
		return SpotBaseURLLive
	}
	return SpotBaseURLPaper
}

func DefaultWSURL(venue Venue, mode execution.Mode) string {
	if venue == VenuePerp {
		if mode == execution.ModeLive {
			return PerpWSURLLive
		}
		return PerpWSURLPaper
	}
	if mode == execution.ModeLive {
		return SpotWSURLLive
	}
	return SpotWSURLPaper
}

func sanitizeURLForLog(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "[INVALID_URL]"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func validateClientConfig(cfg *Config) (ed25519.PrivateKey, error) {
	if cfg.Mode != execution.ModePaper && cfg.Mode != execution.ModeLive {
		return nil, fmt.Errorf("%w: unsupported execution mode %s", ErrInvalidConfig, cfg.Mode.String())
	}
	if cfg.Venue != VenueSpot && cfg.Venue != VenuePerp {
		return nil, fmt.Errorf("%w: unsupported venue %d", ErrInvalidConfig, cfg.Venue)
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL(cfg.Venue, cfg.Mode)
	}
	if cfg.WSURL == "" {
		cfg.WSURL = DefaultWSURL(cfg.Venue, cfg.Mode)
	}
	if err := validateBaseURL(cfg.Mode, cfg.BaseURL); err != nil {
		return nil, err
	}
	if cfg.RecvWindowMs == 0 {
		cfg.RecvWindowMs = DefaultRecvWindowMs
	}
	if cfg.RecvWindowMs < 1 || cfg.RecvWindowMs > MaxRecvWindowMs {
		return nil, fmt.Errorf("%w: recvWindow must be in 1..%d", ErrInvalidConfig, MaxRecvWindowMs)
	}
	if cfg.QuoteCurrency == "" {
		cfg.QuoteCurrency = ledger.CurrencyUSDT
	}
	if !ledger.ValidCurrency(cfg.QuoteCurrency) {
		return nil, fmt.Errorf("%w: invalid quote currency %q", ErrInvalidConfig, cfg.QuoteCurrency)
	}
	return validateClientCredentials(cfg)
}

func validateClientCredentials(cfg *Config) (ed25519.PrivateKey, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, ErrMissingCreds
	}
	hasSecret := strings.TrimSpace(cfg.APISecret) != ""
	hasEd := strings.TrimSpace(cfg.Ed25519PrivateKey) != ""
	if !hasSecret && !hasEd {
		return nil, ErrMissingCreds
	}
	if !hasEd {
		return nil, nil
	}
	edKey, err := parseEd25519PrivateKey(cfg.Ed25519PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	return edKey, nil
}

func NewClient(cfg Config) (*Client, error) {
	edKey, err := validateClientConfig(&cfg)
	if err != nil {
		return nil, err
	}
	assetSyms := make(map[string]string, len(cfg.SpotAssetSymbols))
	for asset, sym := range cfg.SpotAssetSymbols {
		assetSyms[strings.ToUpper(strings.TrimSpace(asset))] = strings.ToUpper(strings.TrimSpace(sym))
	}
	c := &Client{
		cfg:   cfg,
		edKey: edKey,
		http: &http.Client{
			Timeout: 20 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return fmt.Errorf("%w: HTTP redirects are forbidden", ErrAPIRejected)
			},
		},
		nowFn:        time.Now,
		orderSymbols: make(map[string]string),
		assetSymbols: assetSyms,
	}
	c.timeOffsetMs.Store(cfg.TimeOffsetMs)
	return c, nil
}

func (c *Client) SetNowFn(fn func() time.Time) {
	if fn == nil {
		c.nowFn = time.Now
		return
	}
	c.nowFn = fn
}

func (c *Client) now() time.Time {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}
