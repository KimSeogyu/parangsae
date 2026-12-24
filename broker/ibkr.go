package broker

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/broker/ibkr"
)

// IBKRConfig configures an Interactive Brokers Client Portal Web API trading client.
type IBKRConfig = ibkr.Config

// IBKRQuoteConfig configures a quote-only IBKR Client Portal market data client.
type IBKRQuoteConfig = ibkr.QuoteConfig

// IBKRClient executes US equities orders and queries against the IBKR Client Portal Gateway.
type IBKRClient = ibkr.Client

// IBKRQuoteClient fetches IBKR market data with order and portfolio endpoints blocked at the transport.
type IBKRQuoteClient = ibkr.QuoteClient

// IBKRQuoteSnapshot holds a point-in-time IBKR market data quote snapshot in fixed-point ticks.
type IBKRQuoteSnapshot = ibkr.QuoteSnapshot

// NewIBKRClient constructs an IBKR Client Portal trading client for ModePaper or ModeLive.
// In ModePaper no order or cancel is sent until the gateway reports that AccountID is its selected account and is a paper account.
func NewIBKRClient(cfg IBKRConfig) (*IBKRClient, error) {
	if cfg.Mode == ModeSim {
		return nil, fmt.Errorf("%w: ModeSim requires NewIBKRQuoteClient", ibkr.ErrAPIRejected)
	}
	return ibkr.NewClient(cfg)
}

// LoadIBKRConfigFromStore resolves IBKR Client Portal credentials for mode from store.
func LoadIBKRConfigFromStore(store *SecretsStore, mode Mode) (IBKRConfig, error) {
	return ibkr.LoadConfigFromStore(store, mode)
}

// NewIBKRQuoteClient constructs a quote-only IBKR client restricted to marketdata and trsrv paths.
func NewIBKRQuoteClient(cfg IBKRQuoteConfig) (*IBKRQuoteClient, error) {
	return ibkr.NewQuoteClient(cfg)
}

// LoadIBKRQuoteConfigFromStore resolves IBKR quote credentials from store.
func LoadIBKRQuoteConfigFromStore(store *SecretsStore) (IBKRQuoteConfig, error) {
	return ibkr.LoadQuoteConfigFromStore(store)
}
