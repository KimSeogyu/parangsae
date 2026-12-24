package venuehttp

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

var ErrModeHostMismatch = errors.New("venuehttp: server does not match the trading mode")

type VenueHosts struct {
	Production []string
	Sandbox    []string
}

func (v VenueHosts) RequireModeHost(mode execution.Mode, u *url.URL) error {
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	sandbox := isUnderAnyDomain(host, v.Sandbox)
	if mode == execution.ModeLive && sandbox {
		return fmt.Errorf("%w: live mode refuses sandbox host %s", ErrModeHostMismatch, host)
	}
	if mode == execution.ModePaper && !sandbox && isUnderAnyDomain(host, v.Production) {
		return fmt.Errorf("%w: paper mode refuses production host %s", ErrModeHostMismatch, host)
	}
	return nil
}

func isUnderAnyDomain(host string, domains []string) bool {
	for _, domain := range domains {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}
