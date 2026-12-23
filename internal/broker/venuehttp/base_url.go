package venuehttp

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

func IsLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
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
	u.Fragment = ""
	return u.String()
}

func ParseBaseURL(mode execution.Mode, raw string, insecure error) (*url.URL, error) {
	u, err := ParseServerURL(raw, insecure)
	if err != nil {
		return nil, err
	}
	if err := RequireSecureScheme(mode, u, insecure); err != nil {
		return nil, err
	}
	return u, nil
}

func ParseServerURL(raw string, insecure error) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return nil, fmt.Errorf("%w: invalid base URL", insecure)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%w: base URL must not contain userinfo, query, or fragment", insecure)
	}
	return u, nil
}

func RequireSecureScheme(mode execution.Mode, u *url.URL, insecure error) error {
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if mode == execution.ModeLive && !IsLoopbackHost(u.Hostname()) {
			return fmt.Errorf("%w: got %s", insecure, u)
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported scheme %q", insecure, u.Scheme)
	}
}
