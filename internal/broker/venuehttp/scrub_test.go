package venuehttp

import (
	"strings"
	"testing"
)

func TestNamedValuesAreRedactedAfterTextThatChangesLengthInLowerCase(t *testing.T) {
	scrubber := Scrubber{Names: []string{"signature", "apiKey"}}
	for _, tc := range []struct{ name, before string }{
		{"letters that grow", strings.Repeat("\u023a", 9)},
		{"letters that shrink", strings.Repeat("\u212a", 9)},
		{"bytes that are not UTF-8", strings.Repeat("\xb0", 9)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := tc.before + " apikey=z&a=1 APIKEY=y" + tc.before + " signature=x"
			want := tc.before + " apikey=[REDACTED]&a=1 APIKEY=[REDACTED] signature=[REDACTED]"
			if got := scrubber.Text(text); got != want {
				t.Fatalf("got  %q\nwant %q", got, want)
			}
		})
	}
}

func TestNamesSpelledWithUnicodeCaseVariantsAreRedacted(t *testing.T) {
	scrubber := Scrubber{Names: []string{"apiKey"}}
	if got := scrubber.Text("api\u212aey=z"); got != "api\u212aey=[REDACTED]" {
		t.Fatalf("got %q", got)
	}
}
