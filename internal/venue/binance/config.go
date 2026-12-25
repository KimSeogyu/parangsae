package binance

import (
	"fmt"
	"time"

	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

const (
	SpotRESTLive        = "https://api.binance.com"
	SpotRESTPaper       = "https://testnet.binance.vision"
	PerpRESTLive        = "https://fapi.binance.com"
	PerpRESTPaper       = "https://testnet.binancefuture.com"
	SpotWSLive          = "wss://stream.binance.com:9443/ws"
	SpotWSPaper         = "wss://stream.testnet.binance.vision/ws"
	SpotWSAPILive       = "wss://ws-api.binance.com:443/ws-api/v3"
	SpotWSAPIPaper      = "wss://ws-api.testnet.binance.vision/ws-api/v3"
	PerpWSLive          = "wss://fstream.binance.com/ws"
	PerpWSPaper         = "wss://stream.binancefuture.com/ws"
	MaxResponseBytes    = int64(16 << 20)
	DefaultRecvWindowMs = int64(5000)
	DefaultHTTPTimeout  = 10 * time.Second
)

type Config struct {
	Realm            spec.Realm
	MarketType       spec.MarketType
	Registry         *spec.Registry
	RESTBaseURL      string
	WSBaseURL        string
	WSAPIBaseURL     string
	Creds            Credentials
	RecvWindowMs     int64
	HTTPTimeout      time.Duration
	RegularInterval  time.Duration
	PriorityInterval time.Duration
	Universe         []spec.InstrumentID
	BarInterval      string
	EnableDepth      bool
	EnableBookTicker bool
	EnableMarkPrice  bool
}

func (c Config) String() string {
	return fmt.Sprintf(
		"binance.Config{Realm:%s Market:%s REST:%s WS:%s WSAPI:%s Creds:%s}",
		c.Realm, c.MarketType, venuehttp.URLForLog(c.RESTBaseURL), venuehttp.URLForLog(c.WSBaseURL), venuehttp.URLForLog(c.WSAPIBaseURL), c.Creds.String(),
	)
}

func (c Config) GoString() string {
	return c.String()
}

func DefaultRESTBaseURL(env spec.Env, marketType spec.MarketType) (string, error) {
	switch {
	case env == spec.EnvLive && marketType == spec.MarketSpot:
		return SpotRESTLive, nil
	case env == spec.EnvPaper && marketType == spec.MarketSpot:
		return SpotRESTPaper, nil
	case env == spec.EnvLive && marketType == spec.MarketPerp:
		return PerpRESTLive, nil
	case env == spec.EnvPaper && marketType == spec.MarketPerp:
		return PerpRESTPaper, nil
	default:
		return "", fmt.Errorf("%w: no default REST endpoint for env=%q market=%q", ErrInvalidConfig, env, marketType)
	}
}

func DefaultWSBaseURL(env spec.Env, marketType spec.MarketType) (string, error) {
	switch {
	case env == spec.EnvLive && marketType == spec.MarketSpot:
		return SpotWSLive, nil
	case env == spec.EnvPaper && marketType == spec.MarketSpot:
		return SpotWSPaper, nil
	case env == spec.EnvLive && marketType == spec.MarketPerp:
		return PerpWSLive, nil
	case env == spec.EnvPaper && marketType == spec.MarketPerp:
		return PerpWSPaper, nil
	default:
		return "", fmt.Errorf("%w: no default WS endpoint for env=%q market=%q", ErrInvalidConfig, env, marketType)
	}
}

func DefaultWSAPIBaseURL(env spec.Env) (string, error) {
	switch env {
	case spec.EnvLive:
		return SpotWSAPILive, nil
	case spec.EnvPaper:
		return SpotWSAPIPaper, nil
	default:
		return "", fmt.Errorf("%w: no default WS API endpoint for env=%q", ErrInvalidConfig, env)
	}
}

func LoadConfigFromStore(store *secrets.Store, realm spec.Realm, marketType spec.MarketType, reg *spec.Registry) (Config, error) {
	creds, err := LoadCredentials(store, realm, marketType)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		Realm:        realm,
		MarketType:   marketType,
		Registry:     reg,
		Creds:        creds,
		RecvWindowMs: DefaultRecvWindowMs,
		HTTPTimeout:  DefaultHTTPTimeout,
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
	if err := c.populateDefaultEndpoints(); err != nil {
		return err
	}
	return c.validateAllowedEndpoints()
}

func (c *Config) validateCoreFields() error {
	if err := c.Realm.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	if c.Realm.VenueID != spec.VenueIDBinance {
		return fmt.Errorf("%w: unsupported venue %q", ErrInvalidConfig, c.Realm.VenueID)
	}
	if c.Realm.Env != spec.EnvPaper && c.Realm.Env != spec.EnvLive {
		return fmt.Errorf("%w: unsupported env %q", ErrInvalidConfig, c.Realm.Env)
	}
	if c.MarketType != spec.MarketSpot && c.MarketType != spec.MarketPerp {
		return fmt.Errorf("%w: unsupported market type %q", ErrInvalidConfig, c.MarketType)
	}
	if c.Registry == nil {
		return fmt.Errorf("%w: nil registry", ErrInvalidConfig)
	}
	if c.Creds.APIKey == "" || c.Creds.APISecret == "" {
		return ErrMissingCreds
	}
	if c.RecvWindowMs <= 0 {
		c.RecvWindowMs = DefaultRecvWindowMs
	}
	if c.HTTPTimeout <= 0 {
		c.HTTPTimeout = DefaultHTTPTimeout
	}
	if c.BarInterval == "" {
		c.BarInterval = "1m"
	}
	return nil
}

func (c *Config) populateDefaultEndpoints() error {
	var err error
	if c.RESTBaseURL == "" {
		c.RESTBaseURL, err = DefaultRESTBaseURL(c.Realm.Env, c.MarketType)
		if err != nil {
			return err
		}
	}
	if c.WSBaseURL == "" {
		c.WSBaseURL, err = DefaultWSBaseURL(c.Realm.Env, c.MarketType)
		if err != nil {
			return err
		}
	}
	if c.MarketType == spec.MarketSpot && c.WSAPIBaseURL == "" {
		c.WSAPIBaseURL, err = DefaultWSAPIBaseURL(c.Realm.Env)
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *Config) validateAllowedEndpoints() error {
	if _, err := venuehttp.ParseAllowedEndpoint(c.Registry, spec.VenueIDBinance, c.Realm.Env, c.RESTBaseURL); err != nil {
		return err
	}
	if _, err := venuehttp.ParseAllowedEndpoint(c.Registry, spec.VenueIDBinance, c.Realm.Env, c.WSBaseURL); err != nil {
		return err
	}
	if c.WSAPIBaseURL != "" {
		if _, err := venuehttp.ParseAllowedEndpoint(c.Registry, spec.VenueIDBinance, c.Realm.Env, c.WSAPIBaseURL); err != nil {
			return err
		}
	}
	return nil
}
