package venuehttp

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
)

func ReadBounded(r io.Reader, maxBytes int64, tooLarge error) ([]byte, error) {
	if r == nil {
		return nil, errors.New("venuehttp: nil reader")
	}
	if maxBytes < 0 {
		return nil, tooLarge
	}
	b, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > maxBytes {
		return nil, tooLarge
	}
	return b, nil
}

func RefuseRedirects(rejected error) func(*http.Request, []*http.Request) error {
	return func(*http.Request, []*http.Request) error {
		return fmt.Errorf("%w: HTTP redirects are forbidden", rejected)
	}
}

type QuoteOnlyTransport struct {
	Next    http.RoundTripper
	Server  *url.URL
	Allows  func(method, path string) bool
	Refused error
}

func (t QuoteOnlyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("%w: missing request", t.Refused)
	}
	if t.Next == nil || t.Server == nil || t.Allows == nil || !t.staysOnServer(req.URL, req.Host) || !t.Allows(req.Method, req.URL.Path) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, fmt.Errorf("%w: %s %s", t.Refused, req.Method, req.URL.Path)
	}
	return t.Next.RoundTrip(req)
}

func (t QuoteOnlyTransport) staysOnServer(u *url.URL, reqHost string) bool {
	if u.Scheme != t.Server.Scheme || u.Host != t.Server.Host || u.User != nil || (reqHost != "" && reqHost != t.Server.Host) {
		return false
	}
	return u.RawPath == "" && path.Clean(u.Path) == u.Path
}
