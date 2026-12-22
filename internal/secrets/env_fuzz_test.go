package secrets

import (
	"strings"
	"testing"
)

func FuzzParseEnvBytes(f *testing.F) {
	for _, seed := range []string{
		"OPENDART_API_KEY=abc\nexport KIS_APP_KEY='x y' # note\nKIS_APP_SECRET=\"a\\\"b\\n\"\n",
		"# comment\n\nKEY = value # trailing\nBROKEN\n=novalue\n",
		"K=\"unterminated\nK2='also\r\n",
		"",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		for k, v := range ParseEnvBytes(data) {
			if k == "" || k != strings.TrimSpace(k) || strings.ContainsAny(k, "=\n") {
				t.Fatalf("parsed invalid key %q", k)
			}
			if v == "" {
				t.Fatalf("parsed empty value for key %q", k)
			}
		}
	})
}
