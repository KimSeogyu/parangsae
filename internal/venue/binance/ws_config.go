package binance

import (
	"fmt"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/spec"
)

const (
	defaultListenKeyKeepalive = 30 * time.Minute
	defaultReconnectBaseDelay = 250 * time.Millisecond
	defaultReconnectMaxDelay  = 15 * time.Second
)

type WSConfig struct {
	Realm              spec.Realm
	MarketType         spec.MarketType
	StreamBaseURL      string
	WSAPIBaseURL       string
	Universe           []spec.InstrumentID
	BarInterval        string
	EnableDepth        bool
	EnableBookTicker   bool
	EnableMarkPrice    bool
	KeepaliveInterval  time.Duration
	ReconnectBaseDelay time.Duration
	ReconnectMaxDelay  time.Duration
}

func WSConfigFromConfig(cfg Config) WSConfig {
	barIV := cfg.BarInterval
	if barIV == "" {
		barIV = "1m"
	}
	return WSConfig{
		Realm:              cfg.Realm,
		MarketType:         cfg.MarketType,
		StreamBaseURL:      cfg.WSBaseURL,
		WSAPIBaseURL:       cfg.WSAPIBaseURL,
		Universe:           cfg.Universe,
		BarInterval:        barIV,
		EnableDepth:        cfg.EnableDepth,
		EnableBookTicker:   cfg.EnableBookTicker,
		EnableMarkPrice:    cfg.EnableMarkPrice || cfg.MarketType == spec.MarketPerp,
		KeepaliveInterval:  defaultListenKeyKeepalive,
		ReconnectBaseDelay: defaultReconnectBaseDelay,
		ReconnectMaxDelay:  defaultReconnectMaxDelay,
	}
}

func (w *WSConfig) normalize() {
	if w.BarInterval == "" {
		w.BarInterval = "1m"
	}
	if w.KeepaliveInterval <= 0 {
		w.KeepaliveInterval = defaultListenKeyKeepalive
	}
	if w.ReconnectBaseDelay <= 0 {
		w.ReconnectBaseDelay = defaultReconnectBaseDelay
	}
	if w.ReconnectMaxDelay <= 0 {
		w.ReconnectMaxDelay = defaultReconnectMaxDelay
	}
}

func marketStreamTopics(w WSConfig) []string {
	var topics []string
	for _, id := range w.Universe {
		if id.VenueID != spec.VenueIDBinance || id.MarketType != w.MarketType {
			continue
		}
		sym := strings.ToLower(id.NativeSymbol)
		topics = append(topics, fmt.Sprintf("%s@kline_%s", sym, w.BarInterval))
		if w.EnableBookTicker {
			topics = append(topics, sym+"@bookTicker")
		}
		if w.EnableDepth {
			topics = append(topics, sym+"@depth@100ms")
		}
		if w.MarketType == spec.MarketPerp && w.EnableMarkPrice {
			topics = append(topics, sym+"@markPrice@1s")
		}
	}
	return topics
}
