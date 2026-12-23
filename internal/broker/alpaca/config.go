package alpaca

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/secrets"
)

const (
	BaseURLLive            = "https://api.alpaca.markets"
	BaseURLPaper           = "https://paper-api.alpaca.markets"
	BaseURLData            = "https://data.alpaca.markets"
	MaxResponseBytes int64 = 16 << 20
	maxOpenOrders          = 500
)

var (
	ErrMissingCreds     = errors.New("alpaca: missing Alpaca credentials")
	ErrAPIRejected      = errors.New("alpaca: broker API rejected request")
	ErrResponseTooLarge = errors.New("alpaca: response exceeds size limit")
	ErrInsecureBaseURL  = errors.New("alpaca: live mode requires https base URL")
	ErrQuoteOnly        = errors.New("alpaca: quote-only client refuses trading and account endpoints")
	ErrQuoteServer      = errors.New("alpaca: invalid quote data server URL")
)

var (
	_ execution.ExecutionPort         = (*Client)(nil)
	_ execution.UnattributedOrderPort = (*Client)(nil)
	_ execution.OrderValidator        = (*Client)(nil)
)

type Config struct {
	Mode       execution.Mode
	BaseURL    string
	DataURL    string
	APIKey     string
	APISecret  string
	RootCAs    *x509.CertPool
	provenance string
}

func (cfg Config) String() string {
	return fmt.Sprintf("alpaca.Config{Mode:%s BaseURL:%s DataURL:%s APIKey:[REDACTED] APISecret:[REDACTED] Source:%s}", cfg.Mode.String(), sanitizeBaseURL(cfg.BaseURL), sanitizeBaseURL(cfg.DataURL), cfg.provenance)
}

func (cfg Config) GoString() string {
	return cfg.String()
}

type QuoteConfig struct {
	DataURL    string
	APIKey     string
	APISecret  string
	RootCAs    *x509.CertPool
	provenance string
}

func (cfg QuoteConfig) String() string {
	return fmt.Sprintf("alpaca.QuoteConfig{DataURL:%s APIKey:[REDACTED] APISecret:[REDACTED] Source:%s}", sanitizeBaseURL(cfg.DataURL), cfg.provenance)
}

func (cfg QuoteConfig) GoString() string {
	return cfg.String()
}

type Client struct {
	cfg  Config
	http *http.Client
}

func (c *Client) Mode() execution.Mode {
	return c.cfg.Mode
}

func defaultBaseURL(mode execution.Mode) string {
	if mode == execution.ModeLive {
		return BaseURLLive
	}
	return BaseURLPaper
}

func sanitizeBaseURL(raw string) string {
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
			return fmt.Errorf("%w: got %s", ErrInsecureBaseURL, sanitizeBaseURL(trimmed))
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported scheme %q", ErrInsecureBaseURL, u.Scheme)
	}
}

func credentialRequirements() []secrets.Requirement {
	return []secrets.Requirement{
		{Label: "api_key", Names: []string{"ALPACA_API_KEY"}},
		{Label: "api_secret", Names: []string{"ALPACA_API_SECRET"}},
	}
}

func CredentialStatus(store *secrets.Store) []secrets.FieldStatus {
	return store.Inspect(credentialRequirements())
}

func LoadConfigFromStore(store *secrets.Store, mode execution.Mode) (Config, error) {
	if mode != execution.ModePaper && mode != execution.ModeLive {
		return Config{}, fmt.Errorf("%w: unsupported mode %s", ErrMissingCreds, mode.String())
	}
	vals, err := store.Resolve(credentialRequirements())
	if err != nil {
		return Config{}, fmt.Errorf("%w: %s mode: %w", ErrMissingCreds, mode.String(), err)
	}
	baseURL := defaultBaseURL(mode)
	if res, ok := store.Lookup("ALPACA_BASE_URL"); ok {
		baseURL = res.Value
	}
	dataURL := BaseURLData
	if res, ok := store.Lookup("ALPACA_DATA_URL"); ok {
		dataURL = res.Value
	}
	return Config{
		Mode:       mode,
		BaseURL:    baseURL,
		DataURL:    dataURL,
		APIKey:     vals["api_key"],
		APISecret:  vals["api_secret"],
		provenance: "secrets.Store",
	}, nil
}

func LoadQuoteConfigFromStore(store *secrets.Store) (QuoteConfig, error) {
	vals, err := store.Resolve(credentialRequirements())
	if err != nil {
		return QuoteConfig{}, fmt.Errorf("%w: quotes: %w", ErrMissingCreds, err)
	}
	dataURL := BaseURLData
	if res, ok := store.Lookup("ALPACA_DATA_URL"); ok {
		dataURL = res.Value
	}
	return QuoteConfig{
		DataURL:    dataURL,
		APIKey:     vals["api_key"],
		APISecret:  vals["api_secret"],
		provenance: "secrets.Store",
	}, nil
}

func buildHTTPClient(rootCAs *x509.CertPool) *http.Client {
	transport := http.DefaultTransport
	if rootCAs != nil {
		transport = &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
				RootCAs:    rootCAs,
			},
		}
	}
	return &http.Client{
		Timeout:   20 * time.Second,
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return fmt.Errorf("%w: HTTP redirects are forbidden", ErrAPIRejected)
		},
	}
}

func NewClient(cfg Config) (*Client, error) {
	if cfg.Mode != execution.ModePaper && cfg.Mode != execution.ModeLive {
		return nil, fmt.Errorf("%w: mode must be paper or live, got %s", ErrAPIRejected, cfg.Mode.String())
	}
	if strings.TrimSpace(cfg.BaseURL) == "" {
		cfg.BaseURL = defaultBaseURL(cfg.Mode)
	}
	if strings.TrimSpace(cfg.DataURL) == "" {
		cfg.DataURL = BaseURLData
	}
	if err := validateBaseURL(cfg.Mode, cfg.BaseURL); err != nil {
		return nil, err
	}
	if err := validateBaseURL(cfg.Mode, cfg.DataURL); err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.APIKey) == "" || strings.TrimSpace(cfg.APISecret) == "" {
		return nil, ErrMissingCreds
	}
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.DataURL = strings.TrimRight(strings.TrimSpace(cfg.DataURL), "/")
	return &Client{
		cfg:  cfg,
		http: buildHTTPClient(cfg.RootCAs),
	}, nil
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

type decimalTicks struct {
	ticks int64
	set   bool
}

func decimalText(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	s := string(trimmed)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	return strings.TrimSpace(s)
}

func (d *decimalTicks) UnmarshalJSON(raw []byte) error {
	s := decimalText(raw)
	if s == "" {
		*d = decimalTicks{}
		return nil
	}
	t, err := fixed.ParseDecimal(s)
	if err != nil {
		return err
	}
	*d = decimalTicks{ticks: t, set: true}
	return nil
}
