package binance

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/secrets"
)

const (
	envAPIKey          = "BINANCE_API_KEY"
	envAPISecret       = "BINANCE_API_SECRET"
	envEd25519Key      = "BINANCE_ED25519_PRIVATE_KEY"
	envBaseURL         = "BINANCE_BASE_URL"
	envFapiBaseURL     = "BINANCE_FAPI_BASE_URL"
	envWSURL           = "BINANCE_WS_URL"
	unusedSecretSource = "unused"
)

type credentialProvenance struct {
	source        string
	apiKeyName    string
	authScheme    string
	authSecretKey string
}

func (p credentialProvenance) String() string {
	if p.source == "" {
		return "unresolved"
	}
	return fmt.Sprintf("BINANCE@%s{api_key=%s auth=%s(%s)}", p.source, p.apiKeyName, p.authScheme, p.authSecretKey)
}

func credentialSourceLabel(source string) string {
	if source == "env" {
		return "env"
	}
	return "file"
}

func credentialRequirements() []secrets.Requirement {
	return []secrets.Requirement{
		{Label: "api_key", Names: []string{envAPIKey}},
		{Label: "api_secret_or_ed25519", Names: []string{envAPISecret, envEd25519Key}},
	}
}

func CredentialStatus(store *secrets.Store) []secrets.FieldStatus {
	return store.Inspect(credentialRequirements())
}

func checkStoreWarnings(store *secrets.Store, needsFile bool) error {
	if !needsFile || store == nil {
		return nil
	}
	if warnings := store.PermissionWarnings(); len(warnings) > 0 {
		return &secrets.InsecurePermissionsError{Violations: warnings}
	}
	return nil
}

func missingCredsErr(store *secrets.Store, missing []secrets.FieldStatus) error {
	var searched []string
	if store != nil {
		searched = store.SearchedPaths()
	}
	return fmt.Errorf("%w: %w", ErrMissingCreds, &secrets.MissingError{
		SearchedFiles: searched,
		Missing:       missing,
	})
}

type signingMaterial struct {
	apiSecret string
	edKey     string
	source    string
	name      string
}

func resolveSigningMaterial(store *secrets.Store) (signingMaterial, error) {
	edRes, hasEd := store.Lookup(envEd25519Key)
	secRes, hasSec := store.Lookup(envAPISecret)
	if !hasEd && !hasSec {
		return signingMaterial{}, nil
	}
	if hasEd {
		if err := checkStoreWarnings(store, edRes.Source != "env"); err != nil {
			return signingMaterial{}, err
		}
		return signingMaterial{edKey: edRes.Value, source: edRes.Source, name: edRes.Name}, nil
	}
	if err := checkStoreWarnings(store, secRes.Source != "env"); err != nil {
		return signingMaterial{}, err
	}
	return signingMaterial{apiSecret: secRes.Value, source: secRes.Source, name: secRes.Name}, nil
}

func baseURLFromStore(store *secrets.Store, venue Venue, mode execution.Mode) string {
	if venue == VenuePerp {
		if res, ok := store.Lookup(envFapiBaseURL); ok {
			return strings.TrimSpace(res.Value)
		}
		return DefaultBaseURL(venue, mode)
	}
	if res, ok := store.Lookup(envBaseURL); ok {
		return strings.TrimSpace(res.Value)
	}
	return DefaultBaseURL(venue, mode)
}

func wsURLFromStore(store *secrets.Store, venue Venue, mode execution.Mode) string {
	if res, ok := store.Lookup(envWSURL); ok {
		return strings.TrimSpace(res.Value)
	}
	return DefaultWSURL(venue, mode)
}

func LoadConfigFromStore(store *secrets.Store, mode execution.Mode, venue Venue) (Config, error) {
	if venue != VenueSpot && venue != VenuePerp {
		return Config{}, fmt.Errorf("%w: unsupported venue %d", ErrInvalidConfig, venue)
	}
	keyRes, hasKey := store.Lookup(envAPIKey)
	sig, err := resolveSigningMaterial(store)
	if err != nil {
		return Config{}, fmt.Errorf("%w: %w", ErrMissingCreds, err)
	}
	var missing []secrets.FieldStatus
	if !hasKey {
		missing = append(missing, secrets.FieldStatus{Label: "api_key", Accepted: []string{envAPIKey}})
	}
	if sig.apiSecret == "" && sig.edKey == "" {
		missing = append(missing, secrets.FieldStatus{Label: "api_secret_or_ed25519", Accepted: []string{envAPISecret, envEd25519Key}})
	}
	needsFile := !hasKey || keyRes.Source != "env" || (sig.apiSecret == "" && sig.edKey == "") || sig.source != "env"
	if err := checkStoreWarnings(store, needsFile); err != nil {
		return Config{}, fmt.Errorf("%w: %w", ErrMissingCreds, err)
	}
	if len(missing) > 0 {
		return Config{}, missingCredsErr(store, missing)
	}
	scheme := "hmac_sha256"
	if sig.edKey != "" {
		scheme = "ed25519"
	}
	src := credentialSourceLabel(keyRes.Source)
	if sig.source != "env" {
		src = credentialSourceLabel(sig.source)
	}
	return Config{
		Mode:              mode,
		Venue:             venue,
		BaseURL:           baseURLFromStore(store, venue, mode),
		WSURL:             wsURLFromStore(store, venue, mode),
		APIKey:            keyRes.Value,
		APISecret:         sig.apiSecret,
		Ed25519PrivateKey: sig.edKey,
		provenance: credentialProvenance{
			source:        src,
			apiKeyName:    keyRes.Name,
			authScheme:    scheme,
			authSecretKey: sig.name,
		},
	}, nil
}

func LoadQuoteConfigFromStore(store *secrets.Store, venue Venue) (QuoteConfig, error) {
	if venue != VenueSpot && venue != VenuePerp {
		return QuoteConfig{}, fmt.Errorf("%w: unsupported venue %d", ErrInvalidConfig, venue)
	}
	if store != nil {
		if warnings := store.PermissionWarnings(); len(warnings) > 0 {
			return QuoteConfig{}, fmt.Errorf("%w: %w", ErrMissingCreds, &secrets.InsecurePermissionsError{Violations: warnings})
		}
	}
	var apiKey, keyName, src string
	if res, ok := store.Lookup(envAPIKey); ok {
		apiKey = res.Value
		keyName = res.Name
		src = credentialSourceLabel(res.Source)
	} else {
		keyName = unusedSecretSource
		src = "public"
	}
	return QuoteConfig{
		Venue:   venue,
		BaseURL: baseURLFromStore(store, venue, execution.ModeLive),
		WSURL:   wsURLFromStore(store, venue, execution.ModeLive),
		APIKey:  apiKey,
		provenance: credentialProvenance{
			source:        src,
			apiKeyName:    keyName,
			authScheme:    "none",
			authSecretKey: unusedSecretSource,
		},
	}, nil
}
