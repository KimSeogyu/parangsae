package binance

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

type binanceErrorPayload struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
}

func extractAPIError(body []byte) (int, string, bool) {
	var parsed binanceErrorPayload
	if err := json.Unmarshal(body, &parsed); err != nil {
		return 0, "", false
	}
	if parsed.Code == 0 && strings.TrimSpace(parsed.Msg) == "" {
		return 0, "", false
	}
	return parsed.Code, strings.TrimSpace(parsed.Msg), true
}

func isTimeoutCode(code int) bool {
	return code == -1007
}

func isNotFoundCode(code int) bool {
	return code == -2013
}

func isUnknownOrderCancelCode(code int) bool {
	return code == -2011
}

func isTimestampSkewCode(code int) bool {
	return code == -1021
}

func isDefinitiveOrderRejectCode(code int) bool {
	switch code {
	case -2010, -2014, -2015, -2018, -2019, -2021, -2022, -2026,
		-1013, -1021, -1022, -1100, -1102, -1104, -1105, -1106, -1111, -1114, -1115, -1116, -1117, -1121,
		-4000, -4001, -4002, -4003, -4004, -4005, -4006, -4014, -4015, -4016, -4028, -4061, -4120, -4131, -4164:
		return true
	default:
		return code <= -2010 && code >= -2099 && code != -2011 && code != -2013
	}
}

func isTransientStatus(statusCode, apiCode int) bool {
	if statusCode == http.StatusTooManyRequests || statusCode >= http.StatusInternalServerError {
		return true
	}
	return apiCode == -1001 || apiCode == -1007 || apiCode == -1008 || apiCode == -1016
}

func isQueryDelim(ch byte) bool {
	switch ch {
	case '&', ' ', '"', '\'', '\t', '\r', '\n', ')', ']', '}':
		return true
	default:
		return false
	}
}

func scrubQueryParam(s, key string) string {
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

func scrubGenericSecrets(s string) string {
	for _, k := range []string{"signature", "X-MBX-APIKEY", "apiKey", "apiSecret"} {
		s = scrubQueryParam(s, k)
	}
	return s
}

func (c *Client) scrub(s, sig string) string {
	out := scrubGenericSecrets(s)
	escapedSig := ""
	if sig != "" {
		escapedSig = url.QueryEscape(sig)
	}
	for _, secret := range []string{c.cfg.APISecret, c.cfg.Ed25519PrivateKey, c.cfg.APIKey, escapedSig, sig} {
		if secret != "" {
			out = strings.ReplaceAll(out, secret, "[REDACTED]")
		}
	}
	return out
}

func (c *Client) scrubURL(rawURL, sig string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return c.scrub(rawURL, sig)
	}
	u.User = nil
	if u.RawQuery != "" {
		q := u.Query()
		for _, k := range []string{"signature", "apiKey"} {
			if q.Has(k) {
				q.Set(k, "REDACTED")
			}
		}
		u.RawQuery = q.Encode()
	}
	return c.scrub(u.String(), sig)
}

func (c *Client) scrubErr(err error, sig string) error {
	if err == nil {
		return nil
	}
	var uErr *url.Error
	if errors.As(err, &uErr) {
		cleanURL := c.scrubURL(uErr.URL, sig)
		inner := uErr.Err
		if inner != nil {
			orig := inner.Error()
			if scrubbed := c.scrub(orig, sig); scrubbed != orig {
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
	if scrubbed := c.scrub(orig, sig); scrubbed != orig {
		return errors.New(scrubbed)
	}
	return err
}

func (c *Client) diagnostic() string {
	return fmt.Sprintf("mode=%s venue=%s credentials=%s", c.cfg.Mode.String(), c.cfg.Venue.String(), c.cfg.provenance.String())
}

func (c *Client) apiError(op string, res httpResult) error {
	if code, msg, ok := extractAPIError(res.body); ok {
		cleanMsg := c.scrub(msg, res.sig)
		return fmt.Errorf("%w: %s status=%d code=%d msg=%s [%s]", ErrAPIRejected, op, res.statusCode, code, cleanMsg, c.diagnostic())
	}
	return fmt.Errorf("%w: %s status=%d [%s]", ErrAPIRejected, op, res.statusCode, c.diagnostic())
}
