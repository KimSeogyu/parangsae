package opendart

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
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

func (c *Client) getBounded(ctx context.Context, path string, q url.Values, maxBytes int64) (int, []byte, error) {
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
	body, err := readBounded(resp.Body, maxBytes)
	if err != nil {
		return 0, nil, c.scrub(err)
	}
	return resp.StatusCode, body, nil
}
