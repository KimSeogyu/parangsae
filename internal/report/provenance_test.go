package report

import (
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/forward"
)

func TestTearsheetShowsCodeVersionHash(t *testing.T) {
	for name, tc := range map[string]struct {
		codeVersion string
		want        string
	}{
		"hashed 64-hex version shows the first 16 hex digits": {
			codeVersion: "0123456789abcdef" + strings.Repeat("7", 48),
			want:        `<code title="0123456789abcdef` + strings.Repeat("7", 48) + `">0123456789abcdef...</code>`,
		},
		"short version without a hash is shown whole": {
			codeVersion: "test-code-ver",
			want:        `<code title="test-code-ver">test-code-ver</code>`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			verdict := court.Verdict{
				Receipt: &forward.SignedReceiptV2{
					SchemaVersion: 2,
					Payload: forward.ReceiptPayloadV2{
						CourtCodeVersion: tc.codeVersion,
					},
				},
			}
			raw, err := RenderInternalHTML(verdict, nil, nil)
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
	verdict := court.Verdict{
		Receipt: &forward.SignedReceiptV2{
			SchemaVersion: 2,
			Payload: forward.ReceiptPayloadV2{
				PreregSHA256: prereg,
			},
		},
	}
	raw, err := RenderInternalHTML(verdict, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := `<code title="` + prereg + `">0123456789abcdef...</code>`
	if !strings.Contains(string(raw), want) {
		t.Fatalf("tearsheet missing %s", want)
	}
}
