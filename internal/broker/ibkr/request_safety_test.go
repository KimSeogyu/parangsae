package ibkr

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

func TestBaseURLRulesNameTheRefusedPart(t *testing.T) {
	const prefix = "ibkr: live mode requires https and verified TLS: "
	open := func(mode execution.Mode, raw string) error {
		_, err := NewClient(Config{Mode: mode, BaseURL: raw, AccountID: "U1", Token: "t1"})
		return err
	}
	for _, tc := range []struct {
		mode execution.Mode
		raw  string
		want string
	}{
		{execution.ModeLive, "https://venue.test", ""},
		{execution.ModeLive, "HTTPS://venue.test:9443/", ""},
		{execution.ModeLive, "http://localhost:5000", ""},
		{execution.ModeLive, "http://127.0.0.9:5000", ""},
		{execution.ModeLive, "http://[::1]:5000", ""},
		{execution.ModePaper, "http://venue.test", ""},
		{execution.ModeLive, "http://venue.test/a", "got http://venue.test/a"},
		{execution.ModeLive, "http://localhost.venue.test", "got http://localhost.venue.test"},
		{execution.ModeLive, "http://10.0.0.5:9443", "got http://10.0.0.5:9443"},
		{execution.ModePaper, "ftp://venue.test", "unsupported scheme \"ftp\""},
		{execution.ModePaper, "https://u:p@venue.test", "base URL must not contain userinfo, query, or fragment"},
		{execution.ModePaper, "https://venue.test?a=1", "base URL must not contain userinfo, query, or fragment"},
		{execution.ModePaper, "https://venue.test#a", "base URL must not contain userinfo, query, or fragment"},
		{execution.ModePaper, "https://:443", "invalid base URL"},
		{execution.ModePaper, "venue.test", "invalid base URL"},
		{execution.ModePaper, "https://venue.test/%zz", "invalid base URL"},
	} {
		err := open(tc.mode, tc.raw)
		if tc.want == "" {
			if err != nil {
				t.Errorf("%s %q refused: %v", tc.mode, tc.raw, err)
			}
			continue
		}
		if !errors.Is(err, ErrInsecureBaseURL) || err.Error() != prefix+tc.want {
			t.Errorf("%s %q: got %v, want %s", tc.mode, tc.raw, err, prefix+tc.want)
		}
	}
}

func TestUnverifiedTLSIsRefusedForARemoteLiveServer(t *testing.T) {
	const prefix = "ibkr: live mode requires https and verified TLS: InsecureSkipVerify forbidden on remote live URL "
	for _, raw := range []string{"https://venue.test", "http://venue.test/a", "ftp://venue.test"} {
		cfg := Config{Mode: execution.ModeLive, BaseURL: raw, AccountID: "U1", Token: "t1", InsecureSkipVerify: true}
		if _, err := NewClient(cfg); !errors.Is(err, ErrInsecureBaseURL) || err.Error() != prefix+raw {
			t.Errorf("live client: got %v, want %s", err, prefix+raw)
		}
		if _, err := NewQuoteClient(QuoteConfig{BaseURL: raw, Token: "t1", InsecureSkipVerify: true}); !errors.Is(err, ErrInsecureBaseURL) || err.Error() != prefix+raw {
			t.Errorf("quote client: got %v, want %s", err, prefix+raw)
		}
	}
	for _, accepted := range []Config{
		{Mode: execution.ModeLive, BaseURL: "https://127.0.0.1:5000", AccountID: "U1", Token: "t1", InsecureSkipVerify: true},
		{Mode: execution.ModePaper, BaseURL: "https://venue.test", AccountID: "U1", Token: "t1", InsecureSkipVerify: true},
	} {
		if _, err := NewClient(accepted); err != nil {
			t.Errorf("%s %s refused: %v", accepted.Mode, accepted.BaseURL, err)
		}
	}
}

func TestLoggedBaseURLHidesUserinfoQueryAndFragment(t *testing.T) {
	for raw, want := range map[string]string{
		"":                                 "BaseURL: ",
		"  ":                               "BaseURL: ",
		" https://u:p@venue.test/a?b=1#c ": "BaseURL:https://venue.test/a ",
		"https://venue.test/%zz":           "BaseURL:[INVALID_URL] ",
	} {
		if got := (Config{BaseURL: raw}).String(); !strings.Contains(got, want) {
			t.Errorf("%q is logged as %s", raw, got)
		}
	}
}

func TestQuoteClientSendsOnlyAllowedRequestsToItsOwnServer(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Query().Has("redirect") {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		}
	}))
	defer srv.Close()
	raw := srv.URL
	q, err := NewQuoteClient(QuoteConfig{BaseURL: raw, Token: "t1"})
	if err != nil {
		t.Fatal(err)
	}
	send := func(method, target string, change func(*http.Request)) error {
		t.Helper()
		req, err := http.NewRequest(method, target, strings.NewReader("body"))
		if err != nil {
			t.Fatal(err)
		}
		change(req)
		resp, err := q.inner.http.Do(req)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.Body.Close()
	}
	same := func(*http.Request) {}
	allowed := [][2]string{{"GET", "/v1/api/iserver/marketdata/snapshot"}, {"GET", "/v1/api/trsrv/stocks"}}
	for _, a := range allowed {
		if err := send(a[0], srv.URL+a[1], same); err != nil {
			t.Errorf("%s %s refused: %v", a[0], a[1], err)
		}
	}
	if err := send(allowed[0][0], srv.URL+allowed[0][1]+"?redirect=1", same); !errors.Is(err, ErrAPIRejected) || !strings.Contains(err.Error(), "HTTP redirects are forbidden") {
		t.Errorf("a redirect must be refused, got %v", err)
	}
	if got, want := int(hits.Load()), len(allowed)+1; got != want {
		t.Fatalf("server saw %d requests, want %d", got, want)
	}

	refused := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, ErrQuoteOnly) {
			t.Errorf("%s: want ErrQuoteOnly, got %v", name, err)
		}
	}
	for _, r := range [][2]string{{"POST", "/v1/api/iserver/marketdata/snapshot"}, {"GET", "/v1/api/iserver/account/orders"}, {"GET", "/v1/api/trsrv/../iserver/account/orders"}, {"GET", "/v1/api/trsrv/%2e%2e/iserver"}} {
		refused(r[0]+" "+r[1], send(r[0], srv.URL+r[1], same))
	}
	method, path := allowed[0][0], allowed[0][1]
	refused("another host", send(method, "http://other.test"+path, same))
	refused("another scheme", send(method, strings.Replace(srv.URL, "http:", "https:", 1)+path, same))
	refused("another Host header", send(method, srv.URL+path, func(r *http.Request) { r.Host = "other.test" }))
	refused("userinfo", send(method, srv.URL+path, func(r *http.Request) { r.URL.User = url.User("u") }))
	if got, want := int(hits.Load()), len(allowed)+1; got != want {
		t.Fatalf("refused requests reached the server: %d requests, want %d", got, want)
	}
}
