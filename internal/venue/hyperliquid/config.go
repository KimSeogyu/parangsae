package hyperliquid

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

const (
	RESTLive              = "https://api.hyperliquid.xyz"
	RESTPaper             = "https://api.hyperliquid-testnet.xyz"
	WSLive                = "wss://api.hyperliquid.xyz/ws"
	WSPaper               = "wss://api.hyperliquid-testnet.xyz/ws"
	DefaultHTTPTimeout    = 10 * time.Second
	MaxResponseBytes      = int64(16 << 20)
	DefaultMaxSlippageBps = int64(50)
)

type Config struct {
	Realm            spec.Realm
	MarketType       spec.MarketType
	Registry         *spec.Registry
	RESTBaseURL      string
	WSBaseURL        string
	Creds            Credentials
	HTTPTimeout      time.Duration
	RegularInterval  time.Duration
	PriorityInterval time.Duration
	Universe         []spec.InstrumentID
	BarInterval      string
	EnableL2Book     bool
	HIP3Dex          string
	DexByInstrument  map[spec.InstrumentID]string
	MaxSlippageBps   fixed.Bps
}

func (c Config) String() string {
	return fmt.Sprintf(
		"hyperliquid.Config{Realm:%s Market:%s REST:%s WS:%s Creds:%s}",
		c.Realm, c.MarketType, venuehttp.URLForLog(c.RESTBaseURL), venuehttp.URLForLog(c.WSBaseURL), c.Creds.String(),
	)
}

func (c Config) GoString() string {
	return c.String()
}

func DefaultRESTBaseURL(env spec.Env) (string, error) {
	switch env {
	case spec.EnvLive:
		return RESTLive, nil
	case spec.EnvPaper:
		return RESTPaper, nil
	default:
		return "", fmt.Errorf("%w: no default REST endpoint for env=%q", ErrInvalidConfig, env)
	}
}

func DefaultWSBaseURL(env spec.Env) (string, error) {
	switch env {
	case spec.EnvLive:
		return WSLive, nil
	case spec.EnvPaper:
		return WSPaper, nil
	default:
		return "", fmt.Errorf("%w: no default WS endpoint for env=%q", ErrInvalidConfig, env)
	}
}

func LoadConfigFromStore(store *secrets.Store, realm spec.Realm, marketType spec.MarketType, reg *spec.Registry) (Config, error) {
	if marketType == "" {
		marketType = spec.MarketPerp
	}
	creds, err := LoadCredentials(store, realm, marketType)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		Realm:          realm,
		MarketType:     marketType,
		Registry:       reg,
		Creds:          creds,
		HTTPTimeout:    DefaultHTTPTimeout,
		MaxSlippageBps: fixed.MustBps(DefaultMaxSlippageBps),
	}
	if err := cfg.ValidateAndNormalize(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c *Config) ValidateAndNormalize() error {
	if err := c.validateCoreFields(); err != nil {
		return err
	}
	if err := c.populateDefaults(); err != nil {
		return err
	}
	return c.validateEndpoints()
}

func (c *Config) validateCoreFields() error {
	if err := c.Realm.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	if c.Realm.VenueID != spec.VenueIDHyperliquid {
		return fmt.Errorf("%w: unsupported venue %q", ErrInvalidConfig, c.Realm.VenueID)
	}
	if c.Realm.Env != spec.EnvPaper && c.Realm.Env != spec.EnvLive {
		return fmt.Errorf("%w: unsupported env %q", ErrInvalidConfig, c.Realm.Env)
	}
	if c.MarketType == "" {
		c.MarketType = spec.MarketPerp
	}
	if c.MarketType != spec.MarketPerp {
		return fmt.Errorf("%w: unsupported market type %q", ErrInvalidConfig, c.MarketType)
	}
	if c.Registry == nil {
		return fmt.Errorf("%w: nil registry", ErrInvalidConfig)
	}
	if err := c.Creds.Validate(); err != nil {
		return err
	}
	if c.HTTPTimeout <= 0 {
		c.HTTPTimeout = DefaultHTTPTimeout
	}
	if c.BarInterval == "" {
		c.BarInterval = "1m"
	}
	if c.MaxSlippageBps.Int64() <= 0 {
		c.MaxSlippageBps = fixed.MustBps(DefaultMaxSlippageBps)
	}
	return nil
}

func (c *Config) populateDefaults() error {
	var err error
	if c.RESTBaseURL == "" {
		c.RESTBaseURL, err = DefaultRESTBaseURL(c.Realm.Env)
		if err != nil {
			return err
		}
	}
	if c.WSBaseURL == "" {
		c.WSBaseURL, err = DefaultWSBaseURL(c.Realm.Env)
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *Config) validateEndpoints() error {
	if _, err := venuehttp.ParseAllowedEndpoint(c.Registry, spec.VenueIDHyperliquid, c.Realm.Env, c.RESTBaseURL); err != nil {
		return err
	}
	if _, err := venuehttp.ParseAllowedEndpoint(c.Registry, spec.VenueIDHyperliquid, c.Realm.Env, c.WSBaseURL); err != nil {
		return err
	}
	return nil
}

func infoEndpointSpec(rawREST string) (spec.EndpointSpec, error) {
	u, err := url.Parse(strings.TrimSpace(rawREST))
	if err != nil {
		return spec.EndpointSpec{}, err
	}
	basePath := strings.TrimRight(u.Path, "/")
	return spec.EndpointSpec{
		Scheme: strings.ToLower(u.Scheme),
		Host:   u.Host,
		Path:   basePath + "/info",
	}, nil
}
