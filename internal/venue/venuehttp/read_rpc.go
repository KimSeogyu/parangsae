package venuehttp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/spec"
)

type ReadRPCRequest struct {
	Registry *spec.Registry
	Venue    spec.VenueID
	Env      spec.Env
	Endpoint spec.EndpointSpec
	Headers  http.Header
	Body     []byte
}

func PostReadRPC(ctx context.Context, client *http.Client, req ReadRPCRequest) (*http.Response, error) {
	if ctx == nil {
		return nil, errors.New("venuehttp: nil context")
	}
	if client == nil {
		return nil, errors.New("venuehttp: nil http client")
	}
	if req.Registry == nil || !req.Env.Valid() {
		return nil, fmt.Errorf("%w: invalid registry or env %q", ErrEndpointNotAllowed, req.Env)
	}
	u, err := parseReadRPCEndpoint(req.Registry, req.Venue, req.Env, req.Endpoint)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(req.Body))
	if err != nil {
		return nil, err
	}
	applyReadRPCHeaders(httpReq.Header, req.Headers)
	return client.Do(httpReq)
}

func parseReadRPCEndpoint(reg *spec.Registry, venue spec.VenueID, env spec.Env, ep spec.EndpointSpec) (*url.URL, error) {
	v, err := reg.Venue(venue)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrEndpointNotAllowed, err)
	}
	scheme := strings.TrimSpace(ep.Scheme)
	host := strings.TrimSpace(ep.Host)
	epPath := ep.Path
	if scheme == "" || host == "" || (epPath != "" && !strings.HasPrefix(epPath, "/")) {
		return nil, fmt.Errorf("%w: malformed endpoint spec", ErrEndpointNotAllowed)
	}
	if strings.ContainsAny(host, "@/?#") {
		return nil, fmt.Errorf("%w: invalid host %q", ErrEndpointHostNotAllowed, host)
	}
	u, err := url.Parse(scheme + "://" + host + epPath)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid endpoint URL: %w", ErrEndpointNotAllowed, err)
	}
	if err := validateReadRPCStructure(u); err != nil {
		return nil, err
	}
	if err := matchEndpointInList(u, v.ReadOrAuthPostEndpointsByEnv[env], true); err != nil {
		return nil, err
	}
	u.Path = normalizedEndpointPath(u.Path)
	return u, nil
}

func validateReadRPCStructure(u *url.URL) error {
	if err := validateEndpointURLStructure(u); err != nil {
		return err
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if !IsLoopbackHost(u.Hostname()) {
			return fmt.Errorf("%w: non-loopback http scheme for %s", ErrInsecureScheme, u.Host)
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported read RPC scheme %q", ErrInsecureScheme, u.Scheme)
	}
}

func applyReadRPCHeaders(dst, src http.Header) {
	dst.Set("Content-Type", "application/json; charset=utf-8")
	for k, vals := range src {
		dst.Del(k)
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}
