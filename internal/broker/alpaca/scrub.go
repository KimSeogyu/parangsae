package alpaca

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/broker/venuehttp"
)

type alpacaErrorBody struct {
	Code    json.RawMessage `json:"code"`
	Message string          `json:"message"`
}

func (c *Client) scrubber() venuehttp.Scrubber {
	return venuehttp.Scrubber{
		Names:   []string{"apca-api-key-id", "apca-api-secret-key", "api_key", "api_secret"},
		Secrets: []string{c.cfg.APISecret, c.cfg.APIKey},
	}
}

func (c *Client) scrub(s string) string { return c.scrubber().Text(s) }

func (c *Client) scrubErr(err error) error { return c.scrubber().Error(err) }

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
