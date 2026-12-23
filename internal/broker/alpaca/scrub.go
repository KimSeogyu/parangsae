package alpaca

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

type alpacaErrorBody struct {
	Code    json.RawMessage `json:"code"`
	Message string          `json:"message"`
}

func isQueryDelim(ch byte) bool {
	switch ch {
	case '&', ' ', '"', '\'', '\t', '\r', '\n', ')', ']', '}':
		return true
	default:
		return false
	}
}

func scrubParam(s, key string) string {
	lower := strings.ToLower(s)
	needle := strings.ToLower(key) + "="
	idx := 0
	var sb strings.Builder
	for {
		pos := strings.Index(lower[idx:], needle)
		if pos < 0 {
			if idx == 0 {
				return s
			}
			sb.WriteString(s[idx:])
			return sb.String()
		}
		start := idx + pos
		valStart := start + len(needle)
		valEnd := valStart
		for valEnd < len(s) && !isQueryDelim(s[valEnd]) {
			valEnd++
		}
		sb.WriteString(s[idx:valStart])
		sb.WriteString("[REDACTED]")
		idx = valEnd
	}
}

func scrubGeneric(s string) string {
	for _, k := range []string{"apca-api-key-id", "apca-api-secret-key", "api_key", "api_secret"} {
		s = scrubParam(s, k)
	}
	return s
}

func (c *Client) scrub(s string) string {
	out := scrubGeneric(s)
	for _, secret := range []string{c.cfg.APISecret, c.cfg.APIKey} {
		if secret != "" {
			out = strings.ReplaceAll(out, secret, "[REDACTED]")
		}
	}
	return out
}

func (c *Client) scrubURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return c.scrub(rawURL)
	}
	u.User = nil
	if u.RawQuery != "" {
		q := u.Query()
		for _, k := range []string{"api_key", "api_secret", "apca-api-key-id", "apca-api-secret-key"} {
			if q.Has(k) {
				q.Set(k, "REDACTED")
			}
		}
		u.RawQuery = q.Encode()
	}
	return c.scrub(u.String())
}

func (c *Client) scrubErr(err error) error {
	if err == nil {
		return nil
	}
	var uErr *url.Error
	if errors.As(err, &uErr) {
		cleanURL := c.scrubURL(uErr.URL)
		inner := uErr.Err
		if inner != nil {
			orig := inner.Error()
			if scrubbed := c.scrub(orig); scrubbed != orig {
				inner = errors.New(scrubbed)
			}
		}
		return &url.Error{
			Op:  uErr.Op,
			URL: cleanURL,
			Err: inner,
		}
	}
	orig := err.Error()
	if scrubbed := c.scrub(orig); scrubbed != orig {
		return errors.New(scrubbed)
	}
	return err
}

func extractAPIError(body []byte) (string, string) {
	var parsed alpacaErrorBody
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", ""
	}
	code := strings.Trim(strings.TrimSpace(string(parsed.Code)), `"`)
	return code, strings.TrimSpace(parsed.Message)
}

func (c *Client) apiError(op string, statusCode int, body []byte) error {
	code, msg := extractAPIError(body)
	code = c.scrub(code)
	msg = c.scrub(msg)
	if code != "" || msg != "" {
		return fmt.Errorf("%w: %s status=%d code=%s msg=%s [mode=%s]", ErrAPIRejected, op, statusCode, code, msg, c.cfg.Mode.String())
	}
	return fmt.Errorf("%w: %s status=%d [mode=%s]", ErrAPIRejected, op, statusCode, c.cfg.Mode.String())
}
