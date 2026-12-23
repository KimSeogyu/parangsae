package ibkr

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
)

func redactionClient() *Client {
	return &Client{cfg: Config{SessionCookie: "cook/ie+1=", Token: "tok/en+2=", AccountID: "U7654321"}}
}

func redactText(c *Client, s string) string { return c.scrub(s) }

func redactError(c *Client, err error) error { return c.scrubErr(err) }

func TestNamedCredentialValuesAreRedactedUpToTheirDelimiter(t *testing.T) {
	c := redactionClient()
	for _, key := range []string{"cookie", "authorization", "token", "session", "account_id"} {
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
	for _, secret := range []string{"cook/ie+1=", "tok/en+2=", "U7654321"} {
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
		{"userinfo is dropped", "https://user:pass@host.test/v1/api/tickle", "https://host.test/v1/api/tickle"},
		{"known names are redacted and others kept", "https://host.test/v1/api?conid=1&cookie=u1&authorization=u2&token=u3&session=u4&account_id=u5", "https://host.test/v1/api?account_id=[REDACTED]&authorization=[REDACTED]&conid=1&cookie=[REDACTED]&session=[REDACTED]&token=[REDACTED]"},
		{"name in other letter case", "https://host.test/v1/api?Token=u1", "https://host.test/v1/api?Token=[REDACTED]"},
		{"percent-encoded name", "https://host.test/v1/api?t%6Fken=u1", "https://host.test/v1/api?token=[REDACTED]"},
		{"repeated name", "https://host.test/v1/api?token=u1&token=u2", "https://host.test/v1/api?token=[REDACTED]"},
		{"account in the path", "https://host.test/v1/api/iserver/account/U7654321/orders", "https://host.test/v1/api/iserver/account/[REDACTED]/orders"},
		{"repeated name in other letter case", "https://host.test/v1/api?Token=u1&Token=u2", "https://host.test/v1/api?Token=[REDACTED]"},
		{"unparseable URL", "https://host.test/%zz?token=u1&a=1", "https://host.test/%zz?token=[REDACTED]&a=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := redactError(c, &url.Error{Op: "Get", URL: tc.url, Err: errors.New("peer said tok/en+2=")})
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
	if err := redactError(c, errors.New("dial tok/en+2=")); err.Error() != "dial [REDACTED]" {
		t.Fatalf("got %v", err)
	}
}
func TestQueryEscapedCredentialsAreRedacted(t *testing.T) {
	c := redactionClient()
	for _, secret := range []string{"cook/ie+1=", "tok/en+2="} {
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
