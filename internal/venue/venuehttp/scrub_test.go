package venuehttp_test

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

func TestNamedValuesAreRedactedAfterTextThatChangesLengthInLowerCase(t *testing.T) {
	scrubber := venuehttp.Scrubber{Names: []string{"", "signature", "apiKey"}}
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
	scrubber := venuehttp.Scrubber{Names: []string{"apiKey"}}
	if got := scrubber.Text("api\u212aey=z"); got != "api\u212aey=[REDACTED]" {
		t.Fatalf("got %q", got)
	}
}

func TestScrubberSecretsAndErrors(t *testing.T) {
	scrubber := venuehttp.Scrubber{
		Names:   []string{"apiKey"},
		Secrets: []string{"", "s3cr3t+val"},
	}
	if scrubber.Error(nil) != nil {
		t.Fatalf("expected nil for nil error")
	}
	plain := errors.New("plain error")
	if got := scrubber.Error(plain); !errors.Is(got, plain) || got.Error() != plain.Error() {
		t.Fatalf("unchanged error should be returned directly, got %v", got)
	}
	secretErr := errors.New("failed with s3cr3t%2Bval and s3cr3t+val")
	if got := scrubber.Error(secretErr); got == nil || strings.Contains(got.Error(), "s3cr3t") || got.Error() != "failed with [REDACTED] and [REDACTED]" {
		t.Fatalf("unexpected scrubbed error: %v", got)
	}

	urlErr := &url.Error{
		Op:  "Get",
		URL: "https://user:pass@api.binance.com/api/v3/account?apiKey=mysecret&foo=bar",
		Err: errors.New("timeout with s3cr3t+val"),
	}
	scrubbed := scrubber.Error(urlErr)
	var gotURLErr *url.Error
	if !errors.As(scrubbed, &gotURLErr) {
		t.Fatalf("expected *url.Error, got %T", scrubbed)
	}
	if strings.Contains(gotURLErr.URL, "user") || strings.Contains(gotURLErr.URL, "pass") || strings.Contains(gotURLErr.URL, "mysecret") {
		t.Fatalf("URL not scrubbed: %s", gotURLErr.URL)
	}
	if gotURLErr.Err == nil || strings.Contains(gotURLErr.Err.Error(), "s3cr3t") {
		t.Fatalf("cause not scrubbed: %v", gotURLErr.Err)
	}

	badURLErr := &url.Error{
		Op:  "Post",
		URL: "://bad?apiKey=mysecret",
		Err: nil,
	}
	scrubbedBad := scrubber.Error(badURLErr)
	if strings.Contains(scrubbedBad.Error(), "mysecret") {
		t.Fatalf("bad URL not scrubbed: %v", scrubbedBad)
	}
}
