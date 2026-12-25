package venuehttp

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/spec"
)

var (
	ErrEndpointNotAllowed     = errors.New("venuehttp: endpoint is not allowed for venue and env")
	ErrEndpointHostNotAllowed = errors.New("venuehttp: endpoint host is not allowed")
	ErrInsecureScheme         = errors.New("venuehttp: insecure URL scheme")
)

func IsLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	if h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func URLForLog(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "[INVALID_URL]"
	}
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	return u.String()
}

func ParseAllowedEndpoint(reg *spec.Registry, venue spec.VenueID, env spec.Env, rawURL string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid URL %s: %w", ErrEndpointNotAllowed, URLForLog(rawURL), err)
	}
	if err := RequireAllowedEndpoint(reg, venue, env, u); err != nil {
		return nil, err
	}
	return u, nil
}

func hasCleanPath(p string) bool {
	if strings.Contains(p, "//") || strings.Contains(p, "..") || strings.ContainsRune(p, '\\') {
		return false
	}
	return true
}

func normalizedEndpointPath(p string) string {
	if p == "" {
		return "/"
	}
	return p
}

func matchesPathPrefix(reqPath, epPath string) bool {
	reqNorm := normalizedEndpointPath(reqPath)
	epNorm := normalizedEndpointPath(epPath)
	if epNorm == "/" {
		return strings.HasPrefix(reqNorm, "/")
	}
	if strings.HasSuffix(epNorm, "/") {
		return strings.HasPrefix(reqNorm, epNorm)
	}
	return reqNorm == epNorm || strings.HasPrefix(reqNorm, epNorm+"/")
}
