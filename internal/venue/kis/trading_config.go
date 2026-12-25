package kis

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

type TradingConfig struct {
	Realm          spec.Realm
	Registry       *spec.Registry
	BaseURL        string
	AppKey         string
	AppSecret      string
	AccountNo      string
	ProdCode       string
	TokenCachePath string
	HTTPTimeout    time.Duration
	PollInterval   time.Duration
	Once           bool
	Universe       []spec.InstrumentID
	Boards         map[spec.InstrumentID]spec.Board
	provenance     credentialProvenance
}

func (cfg TradingConfig) String() string {
	return fmt.Sprintf("kis.TradingConfig{Realm:%s BaseURL:%s AppKey:[REDACTED] AppSecret:[REDACTED] AccountNo:[REDACTED] ProdCode:[REDACTED] Credentials:%s}", cfg.Realm, venuehttp.URLForLog(cfg.BaseURL), cfg.provenance.String())
}

func (cfg TradingConfig) GoString() string {
	return cfg.String()
}

func isASCIIDigitsN(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < n; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func splitAccountNo(raw string) (string, string, bool) {
	s := strings.TrimSpace(raw)
	if cano, prod, hyphen := strings.Cut(s, "-"); hyphen {
		if !isASCIIDigitsN(cano, 8) || !isASCIIDigitsN(prod, 2) {
			return "", "", false
		}
		return cano, prod, true
	}
	switch {
	case isASCIIDigitsN(s, 8):
		return s, "", true
	case isASCIIDigitsN(s, 10):
		return s[:8], s[8:], true
	default:
		return "", "", false
	}
}

func tradingPrefix(realm spec.Realm) (string, error) {
	if err := realm.Validate(); err != nil {
		return "", fmt.Errorf("%w: %w", ErrMissingCreds, err)
	}
	if realm.VenueID != spec.VenueIDKRX || (realm.Env != spec.EnvPaper && realm.Env != spec.EnvLive) {
		return "", fmt.Errorf("%w: unsupported KIS realm %s", ErrMissingCreds, realm)
	}
	envTag := "PAPER"
	if realm.Env == spec.EnvLive {
		envTag = "LIVE"
	}
	if realm.AccountID == "default" {
		return "KIS_" + envTag, nil
	}
	return "KIS_" + envTag + "_" + strings.ToUpper(realm.AccountID), nil
}

func LoadTradingConfigFromStore(store *secrets.Store, realm spec.Realm) (TradingConfig, error) {
	prefix, err := tradingPrefix(realm)
	if err != nil {
		return TradingConfig{}, err
	}
	creds, err := store.ResolveVenueCreds(realm, spec.MarketEquity)
	if err != nil {
		return TradingConfig{}, fmt.Errorf("%w: %s: %w", ErrMissingCreds, realm, err)
	}
	cano, suffix, ok := splitAccountNo(creds.KISAccountNo)
	if !ok {
		return TradingConfig{}, fmt.Errorf("%w: %s_ACCOUNT_NO must be 8 digits, 10 digits, or 8-2 digits (value redacted)", ErrMissingCreds, prefix)
	}
	prodCode, prodFrom, err := resolveTradingProdCode(store, prefix, creds.KISProdCode, suffix)
	if err != nil {
		return TradingConfig{}, err
	}
	baseURL := defaultBaseURL(realm.Env)
	if res, ok := store.Lookup(prefix + "_BASE_URL"); ok {
		baseURL = res.Value
	}
	return TradingConfig{
		Realm:     realm,
		BaseURL:   baseURL,
		AppKey:    creds.KISAppKey,
		AppSecret: creds.KISAppSecret,
		AccountNo: cano,
		ProdCode:  prodCode,
		provenance: credentialProvenance{
			set:           prefix,
			source:        "store",
			appKeyName:    prefix + "_APP_KEY",
			appSecretName: prefix + "_APP_SECRET",
			accountNoName: prefix + "_ACCOUNT_NO",
			prodCodeFrom:  prodFrom,
		},
	}, nil
}

func resolveTradingProdCode(store *secrets.Store, prefix, resolvedProd, suffix string) (string, string, error) {
	prodName := prefix + "_PROD_CODE"
	if res, has := store.Lookup(prodName); has {
		if !isASCIIDigitsN(res.Value, 2) {
			return "", "", fmt.Errorf("%w: %s must be 2 digits (value redacted)", ErrMissingCreds, prodName)
		}
		if suffix != "" && res.Value != suffix {
			return "", "", fmt.Errorf("%w: %s disagrees with account suffix", ErrMissingCreds, prodName)
		}
		return res.Value, prodName, nil
	}
	if suffix != "" {
		return suffix, "account_suffix", nil
	}
	if !isASCIIDigitsN(resolvedProd, 2) {
		return "01", "default_01", nil
	}
	return resolvedProd, "default_01", nil
}

type validatedTradingParams struct {
	baseURL string
	cano    string
	prod    string
}

func validateTradingConfig(cfg TradingConfig) (validatedTradingParams, error) {
	if _, err := tradingPrefix(cfg.Realm); err != nil {
		return validatedTradingParams{}, err
	}
	baseRaw := strings.TrimSpace(cfg.BaseURL)
	if baseRaw == "" {
		baseRaw = defaultBaseURL(cfg.Realm.Env)
	}
	server, err := venuehttp.ParseAllowedEndpoint(cfg.Registry, spec.VenueIDKRX, cfg.Realm.Env, baseRaw)
	if err != nil {
		if errors.Is(err, venuehttp.ErrInsecureScheme) {
			return validatedTradingParams{}, fmt.Errorf("%w: %w", ErrInsecureBaseURL, err)
		}
		return validatedTradingParams{}, err
	}
	if strings.TrimSpace(cfg.AppKey) == "" || strings.TrimSpace(cfg.AppSecret) == "" || strings.TrimSpace(cfg.AccountNo) == "" {
		return validatedTradingParams{}, ErrMissingCreds
	}
	cano, suffix, ok := splitAccountNo(cfg.AccountNo)
	if !ok {
		return validatedTradingParams{}, fmt.Errorf("%w: invalid account number format (value redacted)", ErrMissingCreds)
	}
	prod := strings.TrimSpace(cfg.ProdCode)
	if prod == "" {
		prod = suffix
	}
	if prod == "" {
		prod = "01"
	}
	if !isASCIIDigitsN(prod, 2) || (suffix != "" && cfg.ProdCode != "" && prod != suffix) {
		return validatedTradingParams{}, fmt.Errorf("%w: invalid prod_code (value redacted)", ErrMissingCreds)
	}
	return validatedTradingParams{baseURL: strings.TrimRight(server.String(), "/"), cano: cano, prod: prod}, nil
}

func NewClient(cfg TradingConfig) (*Client, error) {
	params, err := validateTradingConfig(cfg)
	if err != nil {
		return nil, err
	}
	bySymbol := make(map[string]spec.InstrumentID, len(cfg.Universe))
	for _, id := range cfg.Universe {
		if id.VenueID == spec.VenueIDKRX && id.NativeSymbol != "" {
			bySymbol[id.NativeSymbol] = id
		}
	}
	prov := cfg.provenance
	if prov.set == "" {
		prov = credentialProvenance{set: "direct", source: "config"}
	}
	poll := cfg.PollInterval
	if poll <= 0 {
		poll = 2 * time.Second
	}
	return newPacedClient(clientConfig{
		env:            cfg.Realm.Env,
		registry:       cfg.Registry,
		baseURL:        params.baseURL,
		appKey:         cfg.AppKey,
		appSecret:      cfg.AppSecret,
		accountNo:      params.cano,
		prodCode:       params.prod,
		tokenCachePath: cfg.TokenCachePath,
		httpTimeout:    cfg.HTTPTimeout,
		pollInterval:   poll,
		once:           cfg.Once,
		universe:       slices.Clone(cfg.Universe),
		boards:         maps.Clone(cfg.Boards),
		bySymbol:       bySymbol,
		provenance:     prov,
	}), nil
}
