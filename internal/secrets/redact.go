package secrets

import (
	"fmt"
	"sort"
	"strings"
)

type VenueCreds struct {
	KISAppKey         string
	KISAppSecret      string
	KISAccountNo      string
	KISProdCode       string
	BinanceAPIKey     string
	BinanceAPISecret  string
	HLAgentPrivateKey string
	HLAccountAddress  string
	HLVaultAddress    string
}

func Redact(v string) string {
	if v == "" {
		return ""
	}
	return "[REDACTED]"
}

func appendRedactedField(parts *[]string, name, val string) {
	if val == "" {
		return
	}
	*parts = append(*parts, name+":"+Redact(val))
}

func (c VenueCreds) String() string {
	var parts []string
	appendRedactedField(&parts, "KISAppKey", c.KISAppKey)
	appendRedactedField(&parts, "KISAppSecret", c.KISAppSecret)
	appendRedactedField(&parts, "KISAccountNo", c.KISAccountNo)
	appendRedactedField(&parts, "KISProdCode", c.KISProdCode)
	appendRedactedField(&parts, "BinanceAPIKey", c.BinanceAPIKey)
	appendRedactedField(&parts, "BinanceAPISecret", c.BinanceAPISecret)
	appendRedactedField(&parts, "HLAgentPrivateKey", c.HLAgentPrivateKey)
	appendRedactedField(&parts, "HLAccountAddress", c.HLAccountAddress)
	appendRedactedField(&parts, "HLVaultAddress", c.HLVaultAddress)
	return fmt.Sprintf("secrets.VenueCreds{%s}", strings.Join(parts, " "))
}

func (c VenueCreds) GoString() string {
	return c.String()
}

func (r LookupResult) String() string {
	return fmt.Sprintf("secrets.LookupResult{Name:%q, Source:%q, Value:%s}", r.Name, r.Source, Redact(r.Value))
}

func (r LookupResult) GoString() string {
	return r.String()
}

func redactValueKeys(values map[string]string) string {
	if len(values) == 0 {
		return "{}"
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s:%s", k, Redact(values[k])))
	}
	return "{" + strings.Join(parts, " ") + "}"
}

func (r ResolvedSet) String() string {
	return fmt.Sprintf("secrets.ResolvedSet{Name:%q, Source:%q, Values:%s}", r.Name, r.Source, redactValueKeys(r.Values))
}

func (r ResolvedSet) GoString() string {
	return r.String()
}
