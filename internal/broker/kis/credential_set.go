package kis

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/secrets"
)

const (
	genericCredentialSet  = "KIS"
	prodCodeFromSuffix    = "account_suffix"
	prodCodeFromDefault01 = "default_01"
)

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

func credentialSetsForMode(mode execution.Mode) []secrets.CredentialSet {
	generic := secrets.CredentialSet{
		Name: genericCredentialSet,
		Required: []secrets.Requirement{
			{Label: "app_key", Names: []string{"KIS_APP_KEY", "KIS_APPKEY"}},
			{Label: "app_secret", Names: []string{"KIS_APP_SECRET", "KIS_APPSECRET"}},
			{Label: "account_no", Names: []string{"KIS_ACCOUNT_NO", "KIS_CANO", "KIS_ACCOUNT"}},
		},
		Optional: []secrets.Requirement{{Label: "prod_code", Names: prodCodeNamesForSet(genericCredentialSet)}},
	}
	if mode == execution.ModeLive {
		return []secrets.CredentialSet{modeCredentialSet("KIS_LIVE"), generic}
	}
	return []secrets.CredentialSet{modeCredentialSet("KIS_PAPER"), modeCredentialSet("KIS_VTS"), generic}
}

func CredentialStatus(store *secrets.Store, mode execution.Mode) []secrets.FieldStatus {
	return store.InspectSet(credentialSetsForMode(mode))
}

func isASCIIDigitsN(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func splitAccountNo(raw string) (string, string, bool) {
	if cano, prod, hyphen := strings.Cut(raw, "-"); hyphen {
		if !isASCIIDigitsN(cano, 8) || !isASCIIDigitsN(prod, 2) {
			return "", "", false
		}
		return cano, prod, true
	}
	switch {
	case isASCIIDigitsN(raw, 8):
		return raw, "", true
	case isASCIIDigitsN(raw, 10):
		return raw[:8], raw[8:], true
	default:
		return "", "", false
	}
}

func selectProdCode(resolved secrets.ResolvedSet, suffix, source string) (string, string, error) {
	explicitName := resolved.Names["prod_code"]
	if explicitName == "" {
		if suffix == "" {
			return "01", prodCodeFromDefault01, nil
		}
		return suffix, prodCodeFromSuffix, nil
	}
	explicit := resolved.Values["prod_code"]
	if !isASCIIDigitsN(explicit, 2) {
		return "", "", fmt.Errorf("%w: %s from %s must be 2 digits (value redacted)", ErrMissingCreds, explicitName, source)
	}
	if resolved.Name == genericCredentialSet && suffix != "" && explicit != suffix {
		return "", "", fmt.Errorf("%w: %s from %s disagrees with the product code embedded in %s; remove one of them", ErrMissingCreds, explicitName, source, resolved.Names["account_no"])
	}
	return explicit, explicitName, nil
}

func checkProdCodeAgreement(store *secrets.Store, resolved secrets.ResolvedSet, prodCode, prodCodeFrom string) error {
	if skipped := store.PermissionWarnings(); prodCodeFrom == prodCodeFromDefault01 && len(skipped) > 0 {
		return fmt.Errorf("%w: %s sets no product code and a skipped secrets file may define it: %w", ErrMissingCreds, resolved.Name, &secrets.InsecurePermissionsError{Violations: skipped})
	}
	agreeNames := prodCodeNamesForSet(resolved.Name)
	if resolved.Name != genericCredentialSet && resolved.Names["prod_code"] == "" {
		agreeNames = append(agreeNames, genericProdCodeNames()...)
	}
	for _, name := range agreeNames {
		if other, has := store.Lookup(name); has && other.Value != prodCode {
			return fmt.Errorf("%w: %s from %s disagrees with the %s product code taken from %s; make them agree or remove %s", ErrMissingCreds, name, credentialSourceLabel(other.Source), resolved.Name, prodCodeFrom, name)
		}
	}
	return nil
}

func baseURLForSet(store *secrets.Store, set string, mode execution.Mode) string {
	if res, ok := store.Lookup(set + "_BASE_URL"); ok {
		return res.Value
	}
	return defaultBaseURL(mode)
}

func LoadConfigFromStore(store *secrets.Store, mode execution.Mode) (Config, error) {
	resolved, err := store.ResolveSet(credentialSetsForMode(mode))
	if err != nil {
		return Config{}, fmt.Errorf("%w: %s mode: %w", ErrMissingCreds, mode.String(), err)
	}
	prov := credentialProvenance{
		set:           resolved.Name,
		source:        credentialSourceLabel(resolved.Source),
		appKeyName:    resolved.Names["app_key"],
		appSecretName: resolved.Names["app_secret"],
		accountNoName: resolved.Names["account_no"],
	}
	cano, suffix, ok := splitAccountNo(resolved.Values["account_no"])
	if !ok {
		return Config{}, fmt.Errorf("%w: %s from %s must be 8 digits, 10 digits, or 8 digits-2 digits (value redacted)", ErrMissingCreds, prov.accountNoName, prov.source)
	}
	prodCode, prodCodeFrom, err := selectProdCode(resolved, suffix, prov.source)
	if err != nil {
		return Config{}, err
	}
	prov.prodCodeFrom = prodCodeFrom
	if err := checkProdCodeAgreement(store, resolved, prodCode, prodCodeFrom); err != nil {
		return Config{}, err
	}
	return Config{
		Mode:       mode,
		BaseURL:    baseURLForSet(store, resolved.Name, mode),
		AppKey:     resolved.Values["app_key"],
		AppSecret:  resolved.Values["app_secret"],
		AccountNo:  cano,
		ProdCode:   prodCode,
		provenance: prov,
	}, nil
}
