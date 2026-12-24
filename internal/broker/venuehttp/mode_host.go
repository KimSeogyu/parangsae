package venuehttp

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

var ErrModeHostMismatch = errors.New("venuehttp: server does not match the trading mode")

type VenueHosts struct {
	Production []string
	Sandbox    []string
}

func (v VenueHosts) RequireModeHost(mode execution.Mode, u *url.URL) error {
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if !isPlainHost(host) {
		return fmt.Errorf("%w: host %+q must be ASCII without empty labels", ErrModeHostMismatch, host)
	}
	sandbox := isUnderAnyDomain(host, v.Sandbox)
	if mode == execution.ModeLive && sandbox {
		return fmt.Errorf("%w: live mode refuses sandbox host %s", ErrModeHostMismatch, host)
	}
	if mode == execution.ModePaper && !sandbox && isUnderAnyDomain(host, v.Production) {
		return fmt.Errorf("%w: paper mode refuses production host %s", ErrModeHostMismatch, host)
	}
	return nil
}

func isPlainHost(host string) bool {
	for _, r := range host {
		if r > unicode.MaxASCII {
			return false
		}
	}
	return !slices.Contains(strings.Split(host, "."), "")
}

func isUnderAnyDomain(host string, domains []string) bool {
	for _, domain := range domains {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}
