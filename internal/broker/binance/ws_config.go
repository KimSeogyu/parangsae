package binance

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/venuehttp"
	"github.com/KimSeogyu/parangsae/internal/execution"
)

const (
	defaultWSInitialBackoff = 200 * time.Millisecond
	defaultWSMaxBackoff     = 30 * time.Second
	defaultWSIdleTimeout    = time.Minute
	defaultDepthLimit       = 100
	maxWSMessageBytes       = int64(4 << 20)
)

type FeedConfig struct {
	Venue               Venue
	WSURL               string
	RESTBaseURL         string
	Symbols             []string
	SubscribeTrades     bool
	SubscribeBookTicker bool
	SubscribeDepth      bool
	DepthLimit          int
	InitialBackoff      time.Duration
	MaxBackoff          time.Duration
	IdleTimeout         time.Duration
}

func validateFeedConfig(cfg *FeedConfig) error {
	if cfg.Venue != VenueSpot && cfg.Venue != VenuePerp {
		return fmt.Errorf("%w: unsupported venue %d", ErrInvalidConfig, cfg.Venue)
	}
	if len(cfg.Symbols) == 0 {
		return fmt.Errorf("%w: at least one symbol required for feed", ErrInvalidConfig)
	}
	norm := make([]string, 0, len(cfg.Symbols))
	for _, s := range cfg.Symbols {
		sym := strings.ToUpper(strings.TrimSpace(s))
		if err := validateBinanceSymbol(sym); err != nil {
			return err
		}
		norm = append(norm, sym)
	}
	cfg.Symbols = norm
	if !cfg.SubscribeTrades && !cfg.SubscribeBookTicker && !cfg.SubscribeDepth {
		cfg.SubscribeTrades = true
		cfg.SubscribeBookTicker = true
	}
	if cfg.DepthLimit <= 0 {
		cfg.DepthLimit = defaultDepthLimit
	}
	if cfg.InitialBackoff <= 0 {
		cfg.InitialBackoff = defaultWSInitialBackoff
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = defaultWSMaxBackoff
	}
	if cfg.MaxBackoff < cfg.InitialBackoff {
		cfg.MaxBackoff = cfg.InitialBackoff
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = defaultWSIdleTimeout
	}
	if strings.TrimSpace(cfg.WSURL) == "" {
		cfg.WSURL = DefaultWSURL(cfg.Venue, execution.ModeLive)
	}
	return validateWSURL(cfg.WSURL)
}

func validateWSURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return fmt.Errorf("%w: invalid websocket URL", ErrInsecureBaseURL)
	}
	switch strings.ToLower(u.Scheme) {
	case "wss":
		return nil
	case "ws":
		if !venuehttp.IsLoopbackHost(u.Hostname()) {
			return fmt.Errorf("%w: non-loopback ws:// URL forbidden", ErrInsecureBaseURL)
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported websocket scheme %q", ErrInsecureBaseURL, u.Scheme)
	}
}
