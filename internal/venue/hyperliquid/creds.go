package hyperliquid

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

var (
	ErrMissingCreds     = errors.New("hyperliquid: missing credentials")
	ErrAPIRejected      = errors.New("hyperliquid: api rejected request")
	ErrResponseTooLarge = errors.New("hyperliquid: response exceeds size limit")
	ErrInvalidConfig    = errors.New("hyperliquid: invalid configuration")
)

type Credentials struct {
	AgentPrivateKey string
	AccountAddress  string
	VaultAddress    string
}

func (c Credentials) String() string {
	return fmt.Sprintf(
		"hyperliquid.Credentials{AgentPrivateKey:%s AccountAddress:%s VaultAddress:%s}",
		secrets.Redact(c.AgentPrivateKey), secrets.Redact(c.AccountAddress), secrets.Redact(c.VaultAddress),
	)
}

func (c Credentials) GoString() string {
	return c.String()
}

func (c Credentials) TradingAddress() string {
	if c.VaultAddress != "" {
		return strings.ToLower(c.VaultAddress)
	}
	return strings.ToLower(c.AccountAddress)
}

func (c Credentials) Validate() error {
	if _, err := parsePrivateKeyHex(c.AgentPrivateKey); err != nil {
		return err
	}
	if _, err := parseAddressHex(c.AccountAddress); err != nil {
		return fmt.Errorf("%w: invalid account address: %w", ErrInvalidConfig, err)
	}
	if c.VaultAddress != "" {
		if _, err := parseAddressHex(c.VaultAddress); err != nil {
			return fmt.Errorf("%w: invalid vault address: %w", ErrInvalidConfig, err)
		}
	}
	return nil
}

func (c Credentials) VaultBytes() ([]byte, error) {
	if c.VaultAddress == "" {
		return nil, nil
	}
	return parseAddressHex(c.VaultAddress)
}

func LoadCredentials(store *secrets.Store, realm spec.Realm, marketType spec.MarketType) (Credentials, error) {
	if store == nil {
		return Credentials{}, ErrMissingCreds
	}
	if realm.VenueID != spec.VenueIDHyperliquid {
		return Credentials{}, fmt.Errorf("%w: unsupported venue %q", ErrInvalidConfig, realm.VenueID)
	}
	vc, err := store.ResolveVenueCreds(realm, marketType)
	if err != nil {
		return Credentials{}, err
	}
	creds := Credentials{
		AgentPrivateKey: strings.TrimSpace(vc.HLAgentPrivateKey),
		AccountAddress:  strings.TrimSpace(vc.HLAccountAddress),
		VaultAddress:    strings.TrimSpace(vc.HLVaultAddress),
	}
	if creds.AgentPrivateKey == "" || creds.AccountAddress == "" {
		return Credentials{}, ErrMissingCreds
	}
	if err := creds.Validate(); err != nil {
		return Credentials{}, err
	}
	return creds, nil
}

func parsePrivateKeyHex(raw string) ([]byte, error) {
	h := strip0x(strings.TrimSpace(raw))
	if len(h) != 64 {
		return nil, fmt.Errorf("%w: agent private key must be 32-byte hex", ErrInvalidConfig)
	}
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != 32 {
		return nil, fmt.Errorf("%w: invalid agent private key hex", ErrInvalidConfig)
	}
	allZero := true
	for _, v := range b {
		if v != 0 {
			allZero = false
			break
		}
	}
	if allZero {
		return nil, fmt.Errorf("%w: zero agent private key", ErrInvalidConfig)
	}
	return b, nil
}

func parseAddressHex(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if len(s) != 42 || (s[:2] != "0x" && s[:2] != "0X") {
		return nil, fmt.Errorf("address must be 0x-prefixed 20-byte hex")
	}
	b, err := hex.DecodeString(s[2:])
	if err != nil || len(b) != 20 {
		return nil, fmt.Errorf("invalid address hex")
	}
	return b, nil
}

func strip0x(s string) string {
	if len(s) >= 2 && (s[:2] == "0x" || s[:2] == "0X") {
		return s[2:]
	}
	return s
}
