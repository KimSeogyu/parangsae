package report

import (
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/court"
)

func TestTearsheetShowsCodeVersionHash(t *testing.T) {
	for name, tc := range map[string]struct {
		codeVersion string
		want        string
	}{
		"hashed version shows the hash digits": {
			codeVersion: "parangsae-court/sha256:0123456789abcdef" + strings.Repeat("7", 48),
			want:        `<code title="parangsae-court/sha256:0123456789abcdef` + strings.Repeat("7", 48) + `">0123456789abcdef...</code>`,
		},
		"short version without a hash is shown whole": {
			codeVersion: "test-code-ver",
			want:        `<code title="test-code-ver">test-code-ver</code>`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			var verdict court.Verdict
			verdict.Provenance.CodeVersion = tc.codeVersion
			raw, err := RenderHTML(TearsheetInput{Verdict: verdict})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), tc.want) {
				t.Fatalf("tearsheet missing %s", tc.want)
			}
		})
	}
}

func TestTearsheetShowsFullPreregHashInTitle(t *testing.T) {
	prereg := "0123456789abcdef" + strings.Repeat("7", 48)
	raw, err := RenderHTML(TearsheetInput{Verdict: court.Verdict{PreregSHA256: prereg}})
	if err != nil {
		t.Fatal(err)
	}
	want := `<code title="` + prereg + `">0123456789abcdef...</code>`
	if !strings.Contains(string(raw), want) {
		t.Fatalf("tearsheet missing %s", want)
	}
}
