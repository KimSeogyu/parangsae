package broker

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/broker/alpaca"
)

// AlpacaConfig configures an Alpaca US equities trading client.
type AlpacaConfig = alpaca.Config

// AlpacaQuoteConfig configures a quote-only Alpaca market data client.
type AlpacaQuoteConfig = alpaca.QuoteConfig

// AlpacaClient executes US equities orders and queries against Alpaca Trading API v2.
type AlpacaClient = alpaca.Client

// AlpacaQuoteClient fetches Alpaca market data with trading endpoints blocked at the transport.
type AlpacaQuoteClient = alpaca.QuoteClient

// AlpacaQuote represents a US equity NBBO quote in fixed-point ticks.
type AlpacaQuote = alpaca.Quote

// AlpacaTrade represents a US equity trade print in fixed-point ticks.
type AlpacaTrade = alpaca.Trade

// NewAlpacaClient constructs an Alpaca trading client for ModePaper or ModeLive.
// ModePaper refuses Alpaca's production host and ModeLive refuses its sandbox hosts.
func NewAlpacaClient(cfg AlpacaConfig) (*AlpacaClient, error) {
	if cfg.Mode == ModeSim {
		return nil, fmt.Errorf("%w: ModeSim requires NewAlpacaQuoteClient", alpaca.ErrAPIRejected)
	}
	return alpaca.NewClient(cfg)
}

// LoadAlpacaConfigFromStore resolves Alpaca trading credentials for mode from store.
func LoadAlpacaConfigFromStore(store *SecretsStore, mode Mode) (AlpacaConfig, error) {
	return alpaca.LoadConfigFromStore(store, mode)
}

// NewAlpacaQuoteClient constructs a quote-only Alpaca client refusing order and account endpoints.
func NewAlpacaQuoteClient(cfg AlpacaQuoteConfig) (*AlpacaQuoteClient, error) {
	return alpaca.NewQuoteClient(cfg)
}

// LoadAlpacaQuoteConfigFromStore resolves Alpaca quote credentials from store.
func LoadAlpacaQuoteConfigFromStore(store *SecretsStore) (AlpacaQuoteConfig, error) {
	return alpaca.LoadQuoteConfigFromStore(store)
}
