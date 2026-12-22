package kis

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

type kisErrorPayload struct {
	ErrorCode        string `json:"error_code"`
	ErrorDescription string `json:"error_description"`
	RtCd             string `json:"rt_cd"`
	MsgCd            string `json:"msg_cd"`
	Msg1             string `json:"msg1"`
}

func extractKISErrorCode(body []byte) string {
	var parsed kisErrorPayload
	if err := json.Unmarshal(body, &parsed); err != nil {
		return ""
	}
	if code := strings.TrimSpace(parsed.MsgCd); code != "" {
		return code
	}
	return strings.TrimSpace(parsed.ErrorCode)
}

func isRateLimitBody(body []byte) bool {
	return extractKISErrorCode(body) == "EGW00201"
}

func isTokenIssuanceLimitBody(body []byte) bool {
	return extractKISErrorCode(body) == "EGW00133"
}

func isExpiredTokenCode(code string) bool {
	switch strings.TrimSpace(code) {
	case "EGW00121", "EGW00122", "EGW00123":
		return true
	default:
		return false
	}
}

func isExpiredTokenBody(body []byte) bool {
	return isExpiredTokenCode(extractKISErrorCode(body))
}

func isDefinitiveOrderReject(msgCd, msg1 string) bool {
	cd := strings.ToUpper(strings.TrimSpace(msgCd))
	if cd == "" {
		return strings.EqualFold(strings.TrimSpace(msg1), "VI halt")
	}
	if !strings.HasPrefix(cd, "APBK") || len(cd) < 8 {
		return false
	}
	for i := 4; i < len(cd); i++ {
		if cd[i] < '0' || cd[i] > '9' {
			return false
		}
	}
	return true
}

func formatKISRejectReason(msgCd, msg1 string) string {
	cd := strings.TrimSpace(msgCd)
	m := strings.TrimSpace(msg1)
	if cd != "" && m != "" {
		return cd + ": " + m
	}
	if cd != "" {
		return cd
	}
	return m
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
	for _, k := range []string{"CANO", "ACNT_PRDT_CD", "appkey", "appsecret", "access_token"} {
		s = scrubQueryParam(s, k)
	}
	return s
}

func (c *Client) scrubWithToken(s, tok string) string {
	out := scrubGenericSecrets(s)
	for _, secret := range []string{c.cfg.AppSecret, c.cfg.AppKey, c.cfg.AccountNo, tok} {
		if secret != "" {
			out = strings.ReplaceAll(out, secret, "[REDACTED]")
		}
	}
	return out
}

func (c *Client) scrub(s string) string {
	c.mu.Lock()
	tok := c.token
	c.mu.Unlock()
	return c.scrubWithToken(s, tok)
}

func (c *Client) scrubURLWithToken(rawURL, tok string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return c.scrubWithToken(rawURL, tok)
	}
	u.User = nil
	if u.RawQuery != "" {
		q := u.Query()
		for _, k := range []string{"CANO", "ACNT_PRDT_CD", "cano", "acnt_prdt_cd"} {
			if q.Has(k) {
				q.Set(k, "REDACTED")
			}
		}
		u.RawQuery = q.Encode()
	}
	return c.scrubWithToken(u.String(), tok)
}

func (c *Client) scrubErrWithToken(err error, tok string) error {
	if err == nil {
		return nil
	}
	var uErr *url.Error
	if errors.As(err, &uErr) {
		cleanURL := c.scrubURLWithToken(uErr.URL, tok)
		inner := uErr.Err
		if inner != nil {
			orig := inner.Error()
			if scrubbed := c.scrubWithToken(orig, tok); scrubbed != orig {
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
	if scrubbed := c.scrubWithToken(orig, tok); scrubbed != orig {
		return errors.New(scrubbed)
	}
	return err
}

func extractAPIErrorCodeMsg(body []byte) (string, string, bool) {
	var parsed kisErrorPayload
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", "", false
	}
	code := strings.TrimSpace(parsed.MsgCd)
	if code == "" {
		code = strings.TrimSpace(parsed.ErrorCode)
	}
	msg := strings.TrimSpace(parsed.Msg1)
	if msg == "" {
		msg = strings.TrimSpace(parsed.ErrorDescription)
	}
	return code, msg, true
}

func (c *Client) diagnostic(trID string) string {
	var b strings.Builder
	b.WriteString("mode=")
	b.WriteString(c.cfg.Mode.String())
	if trID != "" {
		b.WriteString(" tr_id=")
		b.WriteString(trID)
	}
	b.WriteString(" credentials=")
	b.WriteString(c.cfg.provenance.String())
	return b.String()
}

func (c *Client) apiErrorWithToken(op string, res httpResult) error {
	if code, msg, ok := extractAPIErrorCodeMsg(res.body); ok {
		code = c.scrubWithToken(code, res.token)
		msg = c.scrubWithToken(msg, res.token)
		if code != "" || msg != "" {
			return fmt.Errorf("%w: %s status=%d code=%s msg=%s [%s]", ErrAPIRejected, op, res.statusCode, code, msg, c.diagnostic(res.trID))
		}
	}
	return fmt.Errorf("%w: %s status=%d [%s]", ErrAPIRejected, op, res.statusCode, c.diagnostic(res.trID))
}

func (c *Client) apiError(op string, res httpResult) error {
	c.mu.Lock()
	res.token = c.token
	c.mu.Unlock()
	return c.apiErrorWithToken(op, res)
}

func parseAPIError(op string, statusCode int, body []byte) error {
	if code, msg, ok := extractAPIErrorCodeMsg(body); ok && (code != "" || msg != "") {
		return fmt.Errorf("%w: %s status=%d code=%s msg=%s", ErrAPIRejected, op, statusCode, scrubGenericSecrets(code), scrubGenericSecrets(msg))
	}
	return fmt.Errorf("%w: %s status=%d", ErrAPIRejected, op, statusCode)
}
