package opendart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

type scrubbedError struct {
	msg   string
	cause error
}

func (e scrubbedError) Error() string { return e.msg }

func (e scrubbedError) Is(target error) bool {
	if target == nil {
		return false
	}
	return errors.Is(e.cause, target)
}

func lowerPercentHex(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHexByte(s[i+1]) && isHexByte(s[i+2]) {
			sb.WriteByte('%')
			sb.WriteByte(toLowerASCII(s[i+1]))
			sb.WriteByte(toLowerASCII(s[i+2]))
			i += 2
			continue
		}
		sb.WriteByte(s[i])
	}
	return sb.String()
}

func isHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func toLowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func (c *Client) redact(msg string) string {
	if c.key == "" || msg == "" {
		return msg
	}
	qEsc := url.QueryEscape(c.key)
	pEsc := url.PathEscape(c.key)
	variants := []string{
		c.key,
		qEsc,
		lowerPercentHex(qEsc),
		pEsc,
		lowerPercentHex(pEsc),
	}
	out := msg
	for _, v := range variants {
		if v != "" {
			out = strings.ReplaceAll(out, v, "[REDACTED]")
		}
	}
	return out
}

func (c *Client) scrub(err error) error {
	if err == nil || c.key == "" {
		return err
	}
	return scrubbedError{
		msg:   c.redact(err.Error()),
		cause: err,
	}
}

func validateBaseURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return fmt.Errorf("%w: invalid base URL", venuehttp.ErrInsecureScheme)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if !venuehttp.IsLoopbackHost(u.Hostname()) {
			return fmt.Errorf("%w: non-loopback http host %s", venuehttp.ErrInsecureScheme, u.Hostname())
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported scheme %q", venuehttp.ErrInsecureScheme, u.Scheme)
	}
}

func (c *Client) getBounded(ctx context.Context, path string, q url.Values, maxBytes int64) (int, []byte, error) {
	if err := validateBaseURL(c.baseURL); err != nil {
		return 0, nil, c.scrub(err)
	}
	u := c.baseURL + path + "?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, nil, c.scrub(err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, c.scrub(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := venuehttp.ReadBounded(resp.Body, maxBytes, ErrResponseTooLarge)
	if err != nil {
		return 0, nil, c.scrub(err)
	}
	return resp.StatusCode, body, nil
}

func (c *Client) fetchJSONRaw(ctx context.Context, endpoint string, q url.Values) ([]byte, bool, error) {
	q.Set("crtfc_key", c.key)
	statusCode, body, err := c.getBounded(ctx, endpoint, q, MaxJSONResponseBytes)
	if err != nil {
		return nil, false, err
	}
	if statusCode != http.StatusOK {
		return nil, false, c.scrub(fmt.Errorf("opendart %s status=%d", endpoint, statusCode))
	}
	var env struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, false, c.scrub(err)
	}
	if env.Status == "013" {
		return nil, true, nil
	}
	if env.Status != "" && env.Status != "000" {
		return nil, false, c.scrub(fmt.Errorf("opendart %s: status=%s message=%s", endpoint, env.Status, env.Message))
	}
	return body, false, nil
}
