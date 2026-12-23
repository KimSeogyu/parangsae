package ibkr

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
	"sync"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/secrets"
)

const (
	BaseURLDefault              = "https://localhost:5000"
	MaxResponseBytes      int64 = 16 << 20
	DefaultMaxConfirmIter       = 3
	maxPositionPages            = 20
)

var (
	ErrMissingCreds     = errors.New("ibkr: missing IBKR credentials")
	ErrAPIRejected      = errors.New("ibkr: broker API rejected request")
	ErrResponseTooLarge = errors.New("ibkr: response exceeds size limit")
	ErrInsecureBaseURL  = errors.New("ibkr: live mode requires https and verified TLS")
	ErrConfirmRefused   = errors.New("ibkr: order confirmation refused")
	ErrQuoteOnly        = errors.New("ibkr: quote-only client refuses trading and account endpoints")
	ErrQuoteServer      = errors.New("ibkr: invalid quote server URL")
)

var (
	_ execution.ExecutionPort         = (*Client)(nil)
	_ execution.UnattributedOrderPort = (*Client)(nil)
	_ execution.OrderValidator        = (*Client)(nil)
)

type Config struct {
	Mode                      execution.Mode
	BaseURL                   string
	AccountID                 string
	SessionCookie             string
	Token                     string
	InsecureSkipVerify        bool
	RootCAs                   *x509.CertPool
	ConIDs                    map[string]int64
	ApprovedConfirmMessageIDs []string
	MaxConfirmIterations      int
	provenance                string
}

func (cfg Config) String() string {
	return fmt.Sprintf("ibkr.Config{Mode:%s BaseURL:%s AccountID:[REDACTED] SessionCookie:[REDACTED] Token:[REDACTED] InsecureSkipVerify:%t Source:%s}", cfg.Mode.String(), sanitizeBaseURL(cfg.BaseURL), cfg.InsecureSkipVerify, cfg.provenance)
}

func (cfg Config) GoString() string {
	return cfg.String()
}

type QuoteConfig struct {
	BaseURL            string
	SessionCookie      string
	Token              string
	InsecureSkipVerify bool
	RootCAs            *x509.CertPool
	provenance         string
}

func (cfg QuoteConfig) String() string {
	return fmt.Sprintf("ibkr.QuoteConfig{BaseURL:%s SessionCookie:[REDACTED] Token:[REDACTED] InsecureSkipVerify:%t Source:%s}", sanitizeBaseURL(cfg.BaseURL), cfg.InsecureSkipVerify, cfg.provenance)
}

func (cfg QuoteConfig) GoString() string {
	return cfg.String()
}

type Client struct {
	cfg            Config
	http           *http.Client
	conMu          sync.Mutex
	conIDs         map[string]int64
	approvedMsgs   map[string]bool
	maxConfirmIter int
}

func (c *Client) Mode() execution.Mode {
	return c.cfg.Mode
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

func validateBaseURL(mode execution.Mode, rawURL string, insecureSkipVerify bool) error {
	trimmed := strings.TrimSpace(rawURL)
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return fmt.Errorf("%w: invalid base URL", ErrInsecureBaseURL)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%w: base URL must not contain userinfo, query, or fragment", ErrInsecureBaseURL)
	}
	if insecureSkipVerify && mode == execution.ModeLive && !isLoopbackHost(u.Hostname()) {
		return fmt.Errorf("%w: InsecureSkipVerify forbidden on remote live URL %s", ErrInsecureBaseURL, sanitizeBaseURL(trimmed))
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
		{Label: "account_id", Names: []string{"IBKR_ACCOUNT_ID"}},
		{Label: "auth", Names: []string{"IBKR_SESSION_COOKIE", "IBKR_TOKEN"}},
	}
}

func quoteCredentialRequirements() []secrets.Requirement {
	return []secrets.Requirement{
		{Label: "auth", Names: []string{"IBKR_SESSION_COOKIE", "IBKR_TOKEN"}},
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
	baseURL := BaseURLDefault
	if res, ok := store.Lookup("IBKR_BASE_URL"); ok {
		baseURL = res.Value
	}
	var cookie, token string
	if res, ok := store.Lookup("IBKR_SESSION_COOKIE"); ok {
		cookie = res.Value
	}
	if res, ok := store.Lookup("IBKR_TOKEN"); ok {
		token = res.Value
	}
	return Config{
		Mode:          mode,
		BaseURL:       baseURL,
		AccountID:     vals["account_id"],
		SessionCookie: cookie,
		Token:         token,
		provenance:    "secrets.Store",
	}, nil
}

func LoadQuoteConfigFromStore(store *secrets.Store) (QuoteConfig, error) {
	if _, err := store.Resolve(quoteCredentialRequirements()); err != nil {
		return QuoteConfig{}, fmt.Errorf("%w: quotes: %w", ErrMissingCreds, err)
	}
	baseURL := BaseURLDefault
	if res, ok := store.Lookup("IBKR_BASE_URL"); ok {
		baseURL = res.Value
	}
	var cookie, token string
	if res, ok := store.Lookup("IBKR_SESSION_COOKIE"); ok {
		cookie = res.Value
	}
	if res, ok := store.Lookup("IBKR_TOKEN"); ok {
		token = res.Value
	}
	return QuoteConfig{
		BaseURL:       baseURL,
		SessionCookie: cookie,
		Token:         token,
		provenance:    "secrets.Store",
	}, nil
}

func buildHTTPClient(rootCAs *x509.CertPool, insecureSkipVerify bool) *http.Client {
	transport := http.DefaultTransport
	if rootCAs != nil || insecureSkipVerify {
		transport = &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion:         tls.VersionTLS12,
				RootCAs:            rootCAs,
				InsecureSkipVerify: insecureSkipVerify,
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

func cloneConIDs(src map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(src))
	for k, v := range src {
		if k != "" && v > 0 {
			out[strings.ToUpper(strings.TrimSpace(k))] = v
		}
	}
	return out
}

func NewClient(cfg Config) (*Client, error) {
	if cfg.Mode != execution.ModePaper && cfg.Mode != execution.ModeLive {
		return nil, fmt.Errorf("%w: mode must be paper or live, got %s", ErrAPIRejected, cfg.Mode.String())
	}
	if strings.TrimSpace(cfg.BaseURL) == "" {
		cfg.BaseURL = BaseURLDefault
	}
	if err := validateBaseURL(cfg.Mode, cfg.BaseURL, cfg.InsecureSkipVerify); err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.AccountID) == "" || (strings.TrimSpace(cfg.SessionCookie) == "" && strings.TrimSpace(cfg.Token) == "") {
		return nil, ErrMissingCreds
	}
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	maxIter := cfg.MaxConfirmIterations
	if maxIter <= 0 {
		maxIter = DefaultMaxConfirmIter
	}
	return &Client{
		cfg:            cfg,
		http:           buildHTTPClient(cfg.RootCAs, cfg.InsecureSkipVerify),
		conIDs:         cloneConIDs(cfg.ConIDs),
		approvedMsgs:   buildApprovedConfirmSet(cfg.ApprovedConfirmMessageIDs),
		maxConfirmIter: maxIter,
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

func (d *decimalTicks) UnmarshalJSON(raw []byte) error {
	decoded, err := decodeDecimalTicks(raw, fixed.ParseDecimal)
	if err != nil {
		return err
	}
	*d = decoded
	return nil
}

func decodeDecimalTicks(raw []byte, parse func(string) (int64, error)) (decimalTicks, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return decimalTicks{}, nil
	}
	s := string(trimmed)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return decimalTicks{}, nil
	}
	t, err := parse(s)
	if err != nil {
		return decimalTicks{}, err
	}
	return decimalTicks{ticks: t, set: true}, nil
}
