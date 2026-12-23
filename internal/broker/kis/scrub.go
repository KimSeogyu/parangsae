package kis

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/broker/venuehttp"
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

func scrubberFor(secrets ...string) venuehttp.Scrubber {
	return venuehttp.Scrubber{
		Names:   []string{"CANO", "ACNT_PRDT_CD", "appkey", "appsecret", "access_token"},
		Secrets: secrets,
	}
}

func (c *Client) scrubber(tok string) venuehttp.Scrubber {
	return scrubberFor(c.cfg.AppSecret, c.cfg.AppKey, c.cfg.AccountNo, tok)
}

func (c *Client) scrubWithToken(s, tok string) string { return c.scrubber(tok).Text(s) }

func (c *Client) scrubErrWithToken(err error, tok string) error { return c.scrubber(tok).Error(err) }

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

func parseAPIError(op string, statusCode int, body []byte) error {
	if code, msg, ok := extractAPIErrorCodeMsg(body); ok && (code != "" || msg != "") {
		scrubber := scrubberFor()
		return fmt.Errorf("%w: %s status=%d code=%s msg=%s", ErrAPIRejected, op, statusCode, scrubber.Text(code), scrubber.Text(msg))
	}
	return fmt.Errorf("%w: %s status=%d", ErrAPIRejected, op, statusCode)
}
