package binance

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/broker/venuehttp"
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

func (c *Client) scrubber(sig string) venuehttp.Scrubber {
	return venuehttp.Scrubber{
		Names:   []string{"signature", "apiKey", "apiSecret"},
		Secrets: []string{c.cfg.APISecret, c.cfg.Ed25519PrivateKey, c.cfg.APIKey, url.QueryEscape(sig), sig},
	}
}

func (c *Client) scrub(s, sig string) string { return c.scrubber(sig).Text(s) }

func (c *Client) scrubErr(err error, sig string) error { return c.scrubber(sig).Error(err) }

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
