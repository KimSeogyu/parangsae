package secrets

import (
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/spec"
)

type CredentialSet struct {
	Name     string
	Required []Requirement
	Optional []Requirement
}

type ResolvedSet struct {
	Name   string
	Source string
	Values map[string]string
	Names  map[string]string
}

type incompleteSetError struct {
	Set     string
	Source  string
	Found   []string
	Missing []FieldStatus
}

func (e *incompleteSetError) Error() string {
	parts := make([]string, 0, len(e.Missing))
	for _, m := range e.Missing {
		parts = append(parts, fmt.Sprintf("%s (%s)", m.Label, strings.Join(m.Accepted, "|")))
	}
	return fmt.Sprintf("%s: %s from %s has %s but is missing %s; names from other sets or sources are never combined", ErrIncompleteCredentialSet.Error(), e.Set, e.Source, strings.Join(e.Found, ", "), strings.Join(parts, ", "))
}

func (*incompleteSetError) Unwrap() error {
	return ErrIncompleteCredentialSet
}

func setNames(set CredentialSet) []string {
	var out []string
	for _, req := range set.Required {
		out = append(out, req.Names...)
	}
	for _, req := range set.Optional {
		out = append(out, req.Names...)
	}
	return out
}

func acceptedAcrossSets(sets []CredentialSet, label string) []string {
	var out []string
	for _, set := range sets {
		for _, req := range set.Required {
			if req.Label == label {
				out = append(out, req.Names...)
			}
		}
	}
	return out
}

func labelsAcrossSets(sets []CredentialSet) []FieldStatus {
	if len(sets) == 0 {
		return nil
	}
	out := make([]FieldStatus, 0, len(sets[0].Required))
	for _, req := range sets[0].Required {
		out = append(out, FieldStatus{Label: req.Label, Accepted: acceptedAcrossSets(sets, req.Label)})
	}
	return out
}

func (s *Store) selectSet(sets []CredentialSet) (CredentialSet, valueSource, bool) {
	if s == nil {
		return CredentialSet{}, valueSource{}, false
	}
	sources := s.sources()
	for _, set := range sets {
		names := setNames(set)
		for _, src := range sources {
			if _, _, ok := src.first(names); ok {
				return set, src, true
			}
		}
	}
	return CredentialSet{}, valueSource{}, false
}

func (src valueSource) matchLabel(set CredentialSet, label string) (string, bool) {
	for _, req := range set.Required {
		if req.Label != label {
			continue
		}
		if _, name, ok := src.first(req.Names); ok {
			return name, true
		}
	}
	return "", false
}

func (s *Store) InspectSet(sets []CredentialSet) []FieldStatus {
	out := labelsAcrossSets(sets)
	set, src, chosen := s.selectSet(sets)
	if !chosen {
		return out
	}
	for i := range out {
		if name, ok := src.matchLabel(set, out[i].Label); ok {
			out[i].Present = true
			out[i].MatchedName = name
			out[i].Source = src.name
		}
	}
	return out
}

func resolveFromSource(set CredentialSet, src valueSource) (ResolvedSet, []string, []FieldStatus) {
	res := ResolvedSet{Name: set.Name, Source: src.name, Values: make(map[string]string), Names: make(map[string]string)}
	var found []string
	var missing []FieldStatus
	for _, req := range set.Required {
		v, name, ok := src.first(req.Names)
		if !ok {
			missing = append(missing, FieldStatus{Label: req.Label, Accepted: append([]string(nil), req.Names...)})
			continue
		}
		res.Values[req.Label] = v
		res.Names[req.Label] = name
		found = append(found, name)
	}
	for _, opt := range set.Optional {
		if v, name, ok := src.first(opt.Names); ok {
			res.Values[opt.Label] = v
			res.Names[opt.Label] = name
			found = append(found, name)
		}
	}
	return res, found, missing
}

func (s *Store) insecureFilesError() error {
	if s == nil || len(s.permWarnings) == 0 {
		return nil
	}
	return &InsecurePermissionsError{Violations: s.PermissionWarnings()}
}

func (s *Store) ResolveSet(sets []CredentialSet) (ResolvedSet, error) {
	set, src, chosen := s.selectSet(sets)
	if !chosen {
		if err := s.insecureFilesError(); err != nil {
			return ResolvedSet{}, err
		}
		return ResolvedSet{}, &MissingError{SearchedFiles: s.SearchedPaths(), Missing: labelsAcrossSets(sets)}
	}
	res, found, missing := resolveFromSource(set, src)
	envTopSet := src.name == "env" && set.Name == sets[0].Name
	if len(missing) > 0 || !envTopSet {
		if err := s.insecureFilesError(); err != nil {
			return ResolvedSet{}, err
		}
	}
	if len(missing) > 0 {
		return ResolvedSet{}, &incompleteSetError{Set: set.Name, Source: src.name, Found: found, Missing: missing}
	}
	return res, nil
}

func (s *Store) ResolveVenueCreds(realm spec.Realm, marketType spec.MarketType) (VenueCreds, error) {
	if err := realm.Validate(); err != nil {
		return VenueCreds{}, err
	}
	envTag, err := venueEnvTag(realm.Env)
	if err != nil {
		return VenueCreds{}, err
	}
	accTag, err := normalizeRealmAccount(realm.AccountID)
	if err != nil {
		return VenueCreds{}, err
	}
	switch realm.VenueID {
	case spec.VenueIDKRX:
		return s.resolveKISVenueCreds(envTag, accTag, marketType)
	case spec.VenueIDBinance:
		return s.resolveBinanceVenueCreds(envTag, accTag, marketType)
	case spec.VenueIDHyperliquid:
		return s.resolveHyperliquidVenueCreds(envTag, accTag, marketType)
	default:
		return VenueCreds{}, fmt.Errorf("secrets: unsupported venue %q", realm.VenueID)
	}
}

func venueEnvTag(env spec.Env) (string, error) {
	switch env {
	case spec.EnvPaper:
		return "PAPER", nil
	case spec.EnvLive:
		return "LIVE", nil
	default:
		return "", fmt.Errorf("secrets: unsupported realm env %q", env)
	}
}

func normalizeRealmAccount(accountID string) (string, error) {
	if accountID == "" {
		return "", errors.New("secrets: empty account id")
	}
	if accountID == "default" {
		return "", nil
	}
	upper := strings.ToUpper(accountID)
	for i := 0; i < len(upper); i++ {
		c := upper[i]
		alnum := (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !alnum && (i == 0 || c != '_') {
			return "", fmt.Errorf("secrets: invalid account id %q", accountID)
		}
	}
	return upper, nil
}

func prefixedCredentialSet(prefix string, reqs, opts [][2]string) CredentialSet {
	set := CredentialSet{
		Name:     prefix,
		Required: make([]Requirement, 0, len(reqs)),
		Optional: make([]Requirement, 0, len(opts)),
	}
	for _, r := range reqs {
		set.Required = append(set.Required, Requirement{Label: r[0], Names: []string{prefix + "_" + r[1]}})
	}
	for _, o := range opts {
		set.Optional = append(set.Optional, Requirement{Label: o[0], Names: []string{prefix + "_" + o[1]}})
	}
	return set
}

func (s *Store) resolveKISVenueCreds(envTag, accTag string, marketType spec.MarketType) (VenueCreds, error) {
	if marketType != spec.MarketEquity && marketType != spec.MarketETF {
		return VenueCreds{}, fmt.Errorf("secrets: unsupported KRX market type %q", marketType)
	}
	prefix := "KIS_" + envTag
	if accTag != "" {
		prefix += "_" + accTag
	}
	set := prefixedCredentialSet(prefix, [][2]string{{"app_key", "APP_KEY"}, {"app_secret", "APP_SECRET"}, {"account_no", "ACCOUNT_NO"}}, [][2]string{{"prod_code", "PROD_CODE"}})
	resolved, err := s.ResolveSet([]CredentialSet{set})
	if err != nil {
		return VenueCreds{}, err
	}
	prodCode := resolved.Values["prod_code"]
	if prodCode == "" {
		prodCode = "01"
	}
	return VenueCreds{KISAppKey: resolved.Values["app_key"], KISAppSecret: resolved.Values["app_secret"], KISAccountNo: resolved.Values["account_no"], KISProdCode: prodCode}, nil
}

func binanceMarketTag(marketType spec.MarketType) (string, error) {
	switch marketType {
	case spec.MarketSpot:
		return "SPOT", nil
	case spec.MarketPerp:
		return "PERP", nil
	default:
		return "", fmt.Errorf("secrets: unsupported BINANCE market type %q", marketType)
	}
}

func (s *Store) resolveBinanceVenueCreds(envTag, accTag string, marketType spec.MarketType) (VenueCreds, error) {
	marketTag, err := binanceMarketTag(marketType)
	if err != nil {
		return VenueCreds{}, err
	}
	req := [][2]string{{"api_key", "API_KEY"}, {"api_secret", "API_SECRET"}}
	sets := []CredentialSet{prefixedCredentialSet("BINANCE_"+envTag+"_ACC_"+accTag, req, nil)}
	if accTag == "" {
		sets = []CredentialSet{
			prefixedCredentialSet("BINANCE_"+envTag+"_"+marketTag, req, nil),
			prefixedCredentialSet("BINANCE_"+envTag, req, nil),
		}
	}
	resolved, err := s.ResolveSet(sets)
	if err != nil {
		return VenueCreds{}, err
	}
	return VenueCreds{BinanceAPIKey: resolved.Values["api_key"], BinanceAPISecret: resolved.Values["api_secret"]}, nil
}

func (s *Store) resolveHyperliquidVenueCreds(envTag, accTag string, marketType spec.MarketType) (VenueCreds, error) {
	if marketType != "" && marketType != spec.MarketPerp && marketType != spec.MarketSpot {
		return VenueCreds{}, fmt.Errorf("secrets: unsupported HYPERLIQUID market type %q", marketType)
	}
	prefix := "HYPERLIQUID_" + envTag
	if accTag != "" {
		prefix += "_" + accTag
	}
	set := prefixedCredentialSet(prefix, [][2]string{{"agent_private_key", "AGENT_PRIVATE_KEY"}, {"account_address", "ACCOUNT_ADDRESS"}}, [][2]string{{"vault_address", "VAULT_ADDRESS"}})
	resolved, err := s.ResolveSet([]CredentialSet{set})
	if err != nil {
		return VenueCreds{}, err
	}
	return VenueCreds{HLAgentPrivateKey: resolved.Values["agent_private_key"], HLAccountAddress: resolved.Values["account_address"], HLVaultAddress: resolved.Values["vault_address"]}, nil
}
