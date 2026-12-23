package alpaca

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
)

func redactionClient() *Client {
	return &Client{cfg: Config{APIKey: "key/id+1=", APISecret: "sec/ret+2="}}
}

func redactText(c *Client, s string) string { return c.scrub(s) }

func redactError(c *Client, err error) error { return c.scrubErr(err) }

func TestNamedCredentialValuesAreRedactedUpToTheirDelimiter(t *testing.T) {
	c := redactionClient()
	for _, key := range []string{"apca-api-key-id", "apca-api-secret-key", "api_key", "api_secret"} {
		for _, name := range []string{key, strings.ToUpper(key), strings.ToLower(key)} {
			for _, rest := range []string{"", "&a=1", " a", "\"a", "'a", "\ta", "\ra", "\na", ")a", "]a", "}a"} {
				text := "x " + name + "=unknown1" + rest + " y " + name + "=unknown2" + rest
				want := "x " + name + "=[REDACTED]" + rest + " y " + name + "=[REDACTED]" + rest
				if got := redactText(c, text); got != want {
					t.Errorf("redact %q = %q, want %q", text, got, want)
				}
			}
		}
	}
}

func TestConfiguredCredentialsAreRedactedAnywhereInText(t *testing.T) {
	c := redactionClient()
	for _, secret := range []string{"key/id+1=", "sec/ret+2="} {
		if got, want := redactText(c, "a"+secret+"b "+secret), "a[REDACTED]b [REDACTED]"; got != want {
			t.Errorf("redact %q = %q, want %q", secret, got, want)
		}
	}
	if got := redactText(&Client{}, "a plain message"); got != "a plain message" {
		t.Errorf("a client without credentials changed the text to %q", got)
	}
}

func TestFailedRequestErrorsCarryNoCredentials(t *testing.T) {
	c := redactionClient()
	for _, tc := range []struct{ name, url, want string }{
		{"userinfo is dropped", "https://user:pass@host.test/v2/account", "https://host.test/v2/account"},
		{"known names are redacted and others kept", "https://host.test/v2/orders?symbol=AAPL&api_key=u1&api_secret=u2&apca-api-key-id=u3&apca-api-secret-key=u4", "https://host.test/v2/orders?apca-api-key-id=[REDACTED]&apca-api-secret-key=[REDACTED]&api_key=[REDACTED]&api_secret=[REDACTED]&symbol=AAPL"},
		{"name in other letter case", "https://host.test/v2/orders?API_KEY=u1", "https://host.test/v2/orders?API_KEY=[REDACTED]"},
		{"percent-encoded name", "https://host.test/v2/orders?api%5Fkey=u1", "https://host.test/v2/orders?api_key=[REDACTED]"},
		{"repeated name", "https://host.test/v2/orders?api_key=u1&api_key=u2", "https://host.test/v2/orders?api_key=[REDACTED]"},
		{"repeated name in other letter case", "https://host.test/v2/orders?API_KEY=u1&API_KEY=u2", "https://host.test/v2/orders?API_KEY=[REDACTED]"},
		{"unparseable URL", "https://host.test/%zz?api_secret=u1&a=1", "https://host.test/%zz?api_secret=[REDACTED]&a=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := redactError(c, &url.Error{Op: "Get", URL: tc.url, Err: errors.New("peer said sec/ret+2=")})
			if want := (&url.Error{Op: "Get", URL: tc.want, Err: errors.New("peer said [REDACTED]")}).Error(); err.Error() != want {
				t.Fatalf("got  %s\nwant %s", err, want)
			}
		})
	}
}

func TestRedactionKeepsTheIdentityOfErrorsWithoutCredentials(t *testing.T) {
	c := redactionClient()
	if err := redactError(c, nil); err != nil {
		t.Fatalf("nil became %v", err)
	}
	if err := redactError(c, ErrResponseTooLarge); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("a clean error was replaced by %v", err)
	}
	if err := redactError(c, &url.Error{Op: "Get", URL: "https://host.test/", Err: context.DeadlineExceeded}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the cause of a clean request error was lost: %v", err)
	}
	if err := redactError(c, errors.New("dial sec/ret+2=")); err.Error() != "dial [REDACTED]" {
		t.Fatalf("got %v", err)
	}
}
func TestQueryEscapedCredentialsAreRedacted(t *testing.T) {
	c := redactionClient()
	for _, secret := range []string{"key/id+1=", "sec/ret+2="} {
		escaped := url.QueryEscape(secret)
		if got := redactText(c, "peer said "+escaped+" twice"); got != "peer said [REDACTED] twice" {
			t.Errorf("text with the escaped %q = %q", secret, got)
		}
		err := redactError(c, &url.Error{Op: "Get", URL: "https://host.test/moved?echo=" + escaped, Err: errors.New("refused")})
		if want := "Get \"https://host.test/moved?echo=[REDACTED]\": refused"; err.Error() != want {
			t.Errorf("request URL with the escaped %q: got %s, want %s", secret, err, want)
		}
	}
}
