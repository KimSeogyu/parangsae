package venuehttp

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/KimSeogyu/parangsae/internal/spec"
)

func RequireAllowedEndpoint(reg *spec.Registry, venue spec.VenueID, env spec.Env, u *url.URL) error {
	if reg == nil || !env.Valid() {
		return fmt.Errorf("%w: invalid registry or env %q", ErrEndpointNotAllowed, env)
	}
	if err := validateEndpointURLStructure(u); err != nil {
		return err
	}
	v, err := reg.Venue(venue)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrEndpointNotAllowed, err)
	}
	return matchEndpointInList(u, v.AllowedEndpointsByEnv[env], false)
}

func validateEndpointURLStructure(u *url.URL) error {
	if u == nil || u.Host == "" || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return fmt.Errorf("%w: missing host", ErrEndpointNotAllowed)
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return fmt.Errorf("%w: userinfo, query, and fragment are forbidden", ErrEndpointNotAllowed)
	}
	if u.RawPath != "" || !hasCleanPath(u.Path) {
		return fmt.Errorf("%w: unclean or escaped path", ErrEndpointNotAllowed)
	}
	host := strings.ToLower(u.Hostname())
	if !isPlainHost(host) {
		return fmt.Errorf("%w: host %+q must be ASCII without empty labels", ErrEndpointHostNotAllowed, host)
	}
	return validateEndpointScheme(u)
}

func validateEndpointScheme(u *url.URL) error {
	switch strings.ToLower(u.Scheme) {
	case "https", "wss":
		return nil
	case "http", "ws":
		if !IsLoopbackHost(u.Hostname()) {
			return fmt.Errorf("%w: non-loopback %s scheme for %s", ErrInsecureScheme, u.Scheme, u.Host)
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported scheme %q", ErrInsecureScheme, u.Scheme)
	}
}

func matchEndpointInList(u *url.URL, eps []spec.EndpointSpec, exactPath bool) error {
	if len(eps) == 0 {
		return fmt.Errorf("%w: no endpoints configured", ErrEndpointNotAllowed)
	}
	hostMatched := false
	for _, ep := range eps {
		if !strings.EqualFold(u.Host, ep.Host) {
			continue
		}
		hostMatched = true
		if !strings.EqualFold(u.Scheme, ep.Scheme) {
			continue
		}
		if exactPath {
			if normalizedEndpointPath(u.Path) == normalizedEndpointPath(ep.Path) {
				return nil
			}
			continue
		}
		if matchesPathPrefix(u.Path, ep.Path) {
			return nil
		}
	}
	if !hostMatched {
		return fmt.Errorf("%w: host %s not allowed", ErrEndpointHostNotAllowed, u.Host)
	}
	return fmt.Errorf("%w: %s://%s%s", ErrEndpointNotAllowed, strings.ToLower(u.Scheme), u.Host, normalizedEndpointPath(u.Path))
}

func isPlainHost(host string) bool {
	if host == "" {
		return false
	}
	for _, r := range host {
		if r > unicode.MaxASCII {
			return false
		}
	}
	return !slices.Contains(strings.Split(host, "."), "")
}
