package kis

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
)

func redactionClient() *Client {
	return &Client{cfg: Config{AppKey: "app/key+1=", AppSecret: "app/sec+2=", AccountNo: "87654321"}}
}

func redactText(c *Client, s string) string { return c.scrubWithToken(s, "bearer/token+3=") }

func redactError(c *Client, err error) error { return c.scrubErrWithToken(err, "bearer/token+3=") }

func TestNamedCredentialValuesAreRedactedUpToTheirDelimiter(t *testing.T) {
	c := redactionClient()
	for _, key := range []string{"CANO", "ACNT_PRDT_CD", "appkey", "appsecret", "access_token"} {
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
	for _, secret := range []string{"app/key+1=", "app/sec+2=", "87654321", "bearer/token+3="} {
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
		{"userinfo is dropped", "https://user:pass@host.test/uapi/x", "https://host.test/uapi/x"},
		{"known names are redacted and others kept", "https://host.test/uapi/x?PDNO=005930&CANO=u1&ACNT_PRDT_CD=u2&appkey=u3&appsecret=u4&access_token=u5", "https://host.test/uapi/x?ACNT_PRDT_CD=[REDACTED]&CANO=[REDACTED]&PDNO=005930&access_token=[REDACTED]&appkey=[REDACTED]&appsecret=[REDACTED]"},
		{"name in other letter case", "https://host.test/uapi/x?cano=u1&acnt_prdt_cd=u2&AppKey=u3", "https://host.test/uapi/x?AppKey=[REDACTED]&acnt_prdt_cd=[REDACTED]&cano=[REDACTED]"},
		{"percent-encoded name", "https://host.test/uapi/x?C%41NO=u1", "https://host.test/uapi/x?CANO=[REDACTED]"},
		{"repeated name", "https://host.test/uapi/x?CANO=u1&CANO=u2", "https://host.test/uapi/x?CANO=[REDACTED]"},
		{"repeated name in other letter case", "https://host.test/uapi/x?AppKey=u1&AppKey=u2", "https://host.test/uapi/x?AppKey=[REDACTED]"},
		{"unparseable URL", "https://host.test/%zz?CANO=u1&a=1", "https://host.test/%zz?CANO=[REDACTED]&a=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := redactError(c, &url.Error{Op: "Get", URL: tc.url, Err: errors.New("peer said app/sec+2=")})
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
	if err := redactError(c, errors.New("dial app/sec+2=")); err.Error() != "dial [REDACTED]" {
		t.Fatalf("got %v", err)
	}
}
func TestQueryEscapedCredentialsAreRedacted(t *testing.T) {
	c := redactionClient()
	for _, secret := range []string{"app/key+1=", "app/sec+2=", "bearer/token+3="} {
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
