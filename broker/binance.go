// Package broker provides public constructors for brokerage execution, market-data, and feed clients.
package broker

import (
	"fmt"

	intbinance "github.com/KimSeogyu/parangsae/internal/broker/binance"
)

const (
	// BinanceSpot identifies the Binance spot exchange venue.
	BinanceSpot BinanceVenue = intbinance.VenueSpot

	// BinancePerp identifies the Binance USD-M perpetual futures venue.
	BinancePerp BinanceVenue = intbinance.VenuePerp
)

// BinanceVenue identifies a Binance spot or USD-M perpetual futures venue.
type BinanceVenue = intbinance.Venue

// BinanceConfig configures an authenticated Binance spot or perpetual execution client.
type BinanceConfig = intbinance.Config

// BinanceQuoteConfig configures a quote-only Binance market-data client for simulation mode.
type BinanceQuoteConfig = intbinance.QuoteConfig

// BinanceFeedConfig configures a Binance WebSocket market-data feed.
type BinanceFeedConfig = intbinance.FeedConfig

// BinanceClient implements execution.ExecutionPort and execution.UnattributedOrderPort for Binance.
type BinanceClient = intbinance.Client

// BinanceQuoteClient provides read-only ticker and order-book queries while refusing order and account endpoints.
type BinanceQuoteClient = intbinance.QuoteClient

// BinanceFeed streams causal TradeTick, QuoteL1, and OrderBookL2 facts from Binance WebSocket channels.
type BinanceFeed = intbinance.Feed

// LoadBinanceConfig loads Binance credentials and optional endpoint overrides from a secrets.Store.
func LoadBinanceConfig(store *SecretsStore, mode Mode, venue BinanceVenue) (BinanceConfig, error) {
	return intbinance.LoadConfigFromStore(store, mode, venue)
}

// LoadBinanceQuoteConfig loads optional Binance quote credentials and endpoint overrides from a secrets.Store.
func LoadBinanceQuoteConfig(store *SecretsStore, venue BinanceVenue) (BinanceQuoteConfig, error) {
	return intbinance.LoadQuoteConfigFromStore(store, venue)
}

// NewBinanceClient validates cfg and constructs a Binance spot or USD-M perpetual execution client.
// ModePaper refuses Binance's production hosts and ModeLive refuses its testnet and demo hosts.
func NewBinanceClient(cfg BinanceConfig) (*BinanceClient, error) {
	if cfg.Mode == ModeSim {
		return nil, fmt.Errorf("%w: ModeSim requires NewBinanceQuoteClient", intbinance.ErrAPIRejected)
	}
	return intbinance.NewClient(cfg)
}

// NewBinanceQuoteClient constructs a quote-only Binance market-data client that blocks order and account endpoints.
func NewBinanceQuoteClient(cfg BinanceQuoteConfig) (*BinanceQuoteClient, error) {
	return intbinance.NewQuoteClient(cfg)
}

// NewBinanceFeed constructs a Binance WebSocket market-data feed with snapshot-synced L2 depth support.
func NewBinanceFeed(cfg BinanceFeedConfig) (*BinanceFeed, error) {
	return intbinance.NewFeed(cfg)
}
