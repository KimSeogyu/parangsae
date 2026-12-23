package ibkr

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/broker/venuehttp"
)

type ibkrErrorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func (c *Client) scrubber() venuehttp.Scrubber {
	return venuehttp.Scrubber{
		Names:   []string{"cookie", "authorization", "token", "session", "account_id"},
		Secrets: []string{c.cfg.SessionCookie, c.cfg.Token, c.cfg.AccountID},
	}
}

func (c *Client) scrub(s string) string { return c.scrubber().Text(s) }

func (c *Client) scrubErr(err error) error { return c.scrubber().Error(err) }

func extractAPIError(body []byte) string {
	var parsed ibkrErrorBody
	if err := json.Unmarshal(body, &parsed); err != nil {
		return ""
	}
	if s := strings.TrimSpace(parsed.Error); s != "" {
		return s
	}
	return strings.TrimSpace(parsed.Message)
}

func (c *Client) apiError(op string, statusCode int, body []byte) error {
	msg := c.scrub(extractAPIError(body))
	if msg != "" {
		return fmt.Errorf("%w: %s status=%d msg=%s [mode=%s]", ErrAPIRejected, op, statusCode, msg, c.cfg.Mode.String())
	}
	return fmt.Errorf("%w: %s status=%d [mode=%s]", ErrAPIRejected, op, statusCode, c.cfg.Mode.String())
}
