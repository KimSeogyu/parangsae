package venuehttp

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
)

func ReadBounded(r io.Reader, maxBytes int64, tooLarge error) ([]byte, error) {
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
	if !t.staysOnServer(req) || !t.Allows(req.Method, req.URL.Path) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, fmt.Errorf("%w: %s %s", t.Refused, req.Method, req.URL.Path)
	}
	return t.Next.RoundTrip(req)
}

func (t QuoteOnlyTransport) staysOnServer(req *http.Request) bool {
	u := req.URL
	if u.Scheme != t.Server.Scheme || u.Host != t.Server.Host || u.User != nil || (req.Host != "" && req.Host != t.Server.Host) {
		return false
	}
	return u.RawPath == "" && path.Clean(u.Path) == u.Path
}
