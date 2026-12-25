package binance

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

type apiErrorPayload struct {
	Code int64  `json:"code"`
	Msg  string `json:"msg"`
}

func scrubberFor(apiKey, apiSecret string) venuehttp.Scrubber {
	return venuehttp.Scrubber{
		Names:   []string{"X-MBX-APIKEY", "apiKey", "signature", "secret", "listenKey"},
		Secrets: []string{apiKey, apiSecret},
	}
}

func scrubText(text, apiKey, apiSecret string) string {
	return scrubberFor(apiKey, apiSecret).Text(text)
}

func scrubErr(err error, apiKey, apiSecret string) error {
	return scrubberFor(apiKey, apiSecret).Error(err)
}

func parseAPIError(body []byte) (int64, string, bool) {
	var parsed apiErrorPayload
	if err := json.Unmarshal(body, &parsed); err != nil {
		return 0, "", false
	}
	if parsed.Code == 0 && strings.TrimSpace(parsed.Msg) == "" {
		return 0, "", false
	}
	return parsed.Code, strings.TrimSpace(parsed.Msg), true
}

func formatAPIError(op string, statusCode int, body []byte, creds Credentials) error {
	if code, msg, ok := parseAPIError(body); ok {
		cleanMsg := scrubText(msg, creds.APIKey, creds.APISecret)
		return fmt.Errorf("%w: %s status=%d code=%s msg=%s", ErrAPIRejected, op, statusCode, strconv.FormatInt(code, 10), cleanMsg)
	}
	return fmt.Errorf("%w: %s status=%d", ErrAPIRejected, op, statusCode)
}
