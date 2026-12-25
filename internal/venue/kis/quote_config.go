package kis

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

const (
	genericCredentialSet  = "KIS"
	unusedCredentialLabel = "unused"
)

var ErrQuoteServer = errors.New("kis: base URL cannot serve quotes")

type credentialProvenance struct {
	set           string
	source        string
	appKeyName    string
	appSecretName string
	accountNoName string
	prodCodeFrom  string
}

func (p credentialProvenance) String() string {
	if p.set == "" {
		return "unresolved"
	}
	return fmt.Sprintf("%s@%s{app_key=%s app_secret=%s account_no=%s prod_code=%s}", p.set, p.source, p.appKeyName, p.appSecretName, p.accountNoName, p.prodCodeFrom)
}

type QuoteConfig struct {
	Registry       *spec.Registry
	BaseURL        string
	AppKey         string
	AppSecret      string
	TokenCachePath string
	provenance     credentialProvenance
}

func (cfg QuoteConfig) String() string {
	return fmt.Sprintf("kis.QuoteConfig{BaseURL:%s AppKey:[REDACTED] AppSecret:[REDACTED] Credentials:%s}", venuehttp.URLForLog(cfg.BaseURL), cfg.provenance.String())
}

func (cfg QuoteConfig) GoString() string {
	return cfg.String()
}

func genericProdCodeNames() []string {
	return []string{"KIS_PROD_CODE", "KIS_ACNT_PRDT_CD"}
}

func prodCodeNamesForSet(set string) []string {
	if set == genericCredentialSet {
		return genericProdCodeNames()
	}
	return []string{set + "_PROD_CODE"}
}

func credentialSourceLabel(source string) string {
	if source == "env" {
		return "env"
	}
	return "file"
}

func modeCredentialSet(prefix string) secrets.CredentialSet {
	return secrets.CredentialSet{
		Name: prefix,
		Required: []secrets.Requirement{
			{Label: "app_key", Names: []string{prefix + "_APP_KEY"}},
			{Label: "app_secret", Names: []string{prefix + "_APP_SECRET"}},
			{Label: "account_no", Names: []string{prefix + "_ACCOUNT_NO"}},
		},
		Optional: []secrets.Requirement{{Label: "prod_code", Names: prodCodeNamesForSet(prefix)}},
	}
}

func credentialSetsForEnv(env spec.Env) []secrets.CredentialSet {
	generic := secrets.CredentialSet{
		Name: genericCredentialSet,
		Required: []secrets.Requirement{
			{Label: "app_key", Names: []string{"KIS_APP_KEY", "KIS_APPKEY"}},
			{Label: "app_secret", Names: []string{"KIS_APP_SECRET", "KIS_APPSECRET"}},
			{Label: "account_no", Names: []string{"KIS_ACCOUNT_NO", "KIS_CANO", "KIS_ACCOUNT"}},
		},
		Optional: []secrets.Requirement{{Label: "prod_code", Names: prodCodeNamesForSet(genericCredentialSet)}},
	}
	if env == spec.EnvLive {
		return []secrets.CredentialSet{modeCredentialSet("KIS_LIVE"), generic}
	}
	return []secrets.CredentialSet{modeCredentialSet("KIS_PAPER"), modeCredentialSet("KIS_VTS"), generic}
}

func acceptedOptionalProdNames(sets []secrets.CredentialSet) []string {
	var out []string
	for _, set := range sets {
		for _, opt := range set.Optional {
			if opt.Label == "prod_code" {
				out = append(out, opt.Names...)
			}
		}
	}
	return out
}

func matchedSetProdNames(sets []secrets.CredentialSet, statuses []secrets.FieldStatus) []string {
	for _, st := range statuses {
		if !st.Present {
			continue
		}
		for _, set := range sets {
			for _, req := range set.Required {
				if slices.Contains(req.Names, st.MatchedName) && len(set.Optional) > 0 {
					return set.Optional[0].Names
				}
			}
		}
	}
	return nil
}

func CredentialStatus(store *secrets.Store, env spec.Env) []secrets.FieldStatus {
	sets := credentialSetsForEnv(env)
	statuses := store.InspectSet(sets)
	accepted := acceptedOptionalProdNames(sets)
	prodStatus := secrets.FieldStatus{Label: "prod_code", Accepted: accepted}
	if store != nil {
		names := matchedSetProdNames(sets, statuses)
		if len(names) == 0 {
			names = accepted
		}
		inspected := store.Inspect([]secrets.Requirement{{Label: "prod_code", Names: names}})
		if len(inspected) == 1 {
			prodStatus = inspected[0]
			prodStatus.Accepted = accepted
		}
	}
	return append(statuses, prodStatus)
}

func quoteCredentialSets() []secrets.CredentialSet {
	sets := credentialSetsForEnv(spec.EnvLive)
	for i := range sets {
		sets[i].Required = slices.DeleteFunc(sets[i].Required, func(r secrets.Requirement) bool { return r.Label == "account_no" })
		sets[i].Optional = nil
	}
	return sets
}

func baseURLForSet(store *secrets.Store, set string) string {
	if res, ok := store.Lookup(set + "_BASE_URL"); ok {
		return res.Value
	}
	return BaseURLLive
}

func LoadQuoteConfigFromStore(store *secrets.Store) (QuoteConfig, error) {
	resolved, err := store.ResolveSet(quoteCredentialSets())
	if err != nil {
		return QuoteConfig{}, fmt.Errorf("%w: live quotes: %w", ErrMissingCreds, err)
	}
	return QuoteConfig{
		BaseURL:   baseURLForSet(store, resolved.Name),
		AppKey:    resolved.Values["app_key"],
		AppSecret: resolved.Values["app_secret"],
		provenance: credentialProvenance{
			set:           resolved.Name,
			source:        credentialSourceLabel(resolved.Source),
			appKeyName:    resolved.Names["app_key"],
			appSecretName: resolved.Names["app_secret"],
			accountNoName: unusedCredentialLabel,
			prodCodeFrom:  unusedCredentialLabel,
		},
	}, nil
}

func quoteServerURL(reg *spec.Registry, raw string) (*url.URL, error) {
	if strings.TrimSpace(raw) == "" {
		raw = BaseURLLive
	}
	base, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid URL %s: %w", ErrQuoteServer, venuehttp.URLForLog(raw), err)
	}
	paper, err := url.Parse(BaseURLPaper)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid paper URL", ErrQuoteServer)
	}
	if strings.EqualFold(strings.TrimSuffix(base.Hostname(), "."), paper.Hostname()) {
		return nil, fmt.Errorf("%w: %s is the KIS paper server; name the live server or leave the base URL out", ErrQuoteServer, base.Host)
	}
	if base.User != nil || base.RawQuery != "" || base.Fragment != "" || base.RawFragment != "" {
		return nil, fmt.Errorf("%w: it must not have userinfo, query, or fragment, got %s", ErrQuoteServer, venuehttp.URLForLog(raw))
	}
	if strings.Trim(base.EscapedPath(), "/") != "" {
		return nil, fmt.Errorf("%w: it must not have a path, got %s", ErrQuoteServer, venuehttp.URLForLog(raw))
	}
	server := &url.URL{Scheme: strings.ToLower(base.Scheme), Host: base.Host}
	if err := venuehttp.RequireAllowedEndpoint(reg, spec.VenueIDKRX, spec.EnvLive, server); err != nil {
		if errors.Is(err, venuehttp.ErrInsecureScheme) {
			return nil, fmt.Errorf("%w: %w", ErrInsecureBaseURL, err)
		}
		return nil, err
	}
	return server, nil
}
