package binance

import (
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

var (
	ErrMissingCreds     = errors.New("binance: missing binance credentials")
	ErrAPIRejected      = errors.New("binance: api rejected request")
	ErrResponseTooLarge = errors.New("binance: response exceeds size limit")
	ErrInvalidConfig    = errors.New("binance: invalid configuration")
)

type Credentials struct {
	APIKey    string
	APISecret string
}

func (c Credentials) String() string {
	return fmt.Sprintf("binance.Credentials{APIKey:%s APISecret:%s}", secrets.Redact(c.APIKey), secrets.Redact(c.APISecret))
}

func (c Credentials) GoString() string {
	return c.String()
}

func LoadCredentials(store *secrets.Store, realm spec.Realm, marketType spec.MarketType) (Credentials, error) {
	if store == nil {
		return Credentials{}, ErrMissingCreds
	}
	if realm.VenueID != spec.VenueIDBinance {
		return Credentials{}, fmt.Errorf("%w: unsupported venue %q", ErrInvalidConfig, realm.VenueID)
	}
	vc, err := store.ResolveVenueCreds(realm, marketType)
	if err != nil {
		return Credentials{}, err
	}
	if vc.BinanceAPIKey == "" || vc.BinanceAPISecret == "" {
		return Credentials{}, ErrMissingCreds
	}
	return Credentials{
		APIKey:    vc.BinanceAPIKey,
		APISecret: vc.BinanceAPISecret,
	}, nil
}
