package kis

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/secrets"
)

const unusedCredentialNameLabel = "unused"

var ErrQuoteServer = errors.New("kis: base URL cannot serve quotes")

type QuoteConfig struct {
	BaseURL        string
	AppKey         string
	AppSecret      string
	TokenCachePath string
	provenance     credentialProvenance
}

func (cfg QuoteConfig) String() string {
	return fmt.Sprintf("kis.QuoteConfig{BaseURL:%s AppKey:[REDACTED] AppSecret:[REDACTED] Credentials:%s}", sanitizeBaseURLForLog(cfg.BaseURL), cfg.provenance.String())
}

func (cfg QuoteConfig) GoString() string {
	return cfg.String()
}

func quoteCredentialSets() []secrets.CredentialSet {
	sets := credentialSetsForMode(execution.ModeLive)
	for i := range sets {
		sets[i].Required = slices.DeleteFunc(sets[i].Required, func(r secrets.Requirement) bool { return r.Label == "account_no" })
		sets[i].Optional = nil
	}
	return sets
}

func LoadQuoteConfigFromStore(store *secrets.Store) (QuoteConfig, error) {
	resolved, err := store.ResolveSet(quoteCredentialSets())
	if err != nil {
		return QuoteConfig{}, fmt.Errorf("%w: live quotes: %w", ErrMissingCreds, err)
	}
	return QuoteConfig{
		BaseURL:   baseURLForSet(store, resolved.Name, execution.ModeLive),
		AppKey:    resolved.Values["app_key"],
		AppSecret: resolved.Values["app_secret"],
		provenance: credentialProvenance{
			set:           resolved.Name,
			source:        credentialSourceLabel(resolved.Source),
			appKeyName:    resolved.Names["app_key"],
			appSecretName: resolved.Names["app_secret"],
			accountNoName: unusedCredentialNameLabel,
			prodCodeFrom:  unusedCredentialNameLabel,
		},
	}, nil
}

func quoteServerURL(raw string) (*url.URL, error) {
	if raw == "" {
		raw = defaultBaseURL(execution.ModeLive)
	}
	if err := validateBaseURL(execution.ModeLive, raw); err != nil {
		return nil, err
	}
	base, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid URL", ErrQuoteServer)
	}
	paper, err := url.Parse(BaseURLPaper)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid paper URL", ErrQuoteServer)
	}
	if strings.EqualFold(strings.TrimSuffix(base.Hostname(), "."), paper.Hostname()) {
		return nil, fmt.Errorf("%w: %s is the KIS paper server; name the live server or leave the base URL out", ErrQuoteServer, base.Host)
	}
	if strings.Trim(base.EscapedPath(), "/") != "" {
		return nil, fmt.Errorf("%w: it must not have a path, got %s", ErrQuoteServer, sanitizeBaseURLForLog(raw))
	}
	return &url.URL{Scheme: base.Scheme, Host: base.Host}, nil
}
