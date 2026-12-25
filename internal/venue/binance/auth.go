package binance

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

func signHMACSHA256(payload, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func signQuery(params url.Values, secret string, timestampMs, recvWindowMs int64) string {
	q := url.Values{}
	for k, vals := range params {
		cp := make([]string, len(vals))
		copy(cp, vals)
		q[k] = cp
	}
	q.Set("timestamp", strconv.FormatInt(timestampMs, 10))
	if recvWindowMs > 0 {
		q.Set("recvWindow", strconv.FormatInt(recvWindowMs, 10))
	}
	encoded := q.Encode()
	sig := signHMACSHA256(encoded, secret)
	if encoded == "" {
		return "signature=" + sig
	}
	return encoded + "&signature=" + sig
}

func signWSAPIParams(params map[string]string, secret string) map[string]any {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	out := make(map[string]any, len(keys)+1)
	for _, k := range keys {
		v := params[k]
		parts = append(parts, k+"="+v)
		out[k] = v
	}
	out["signature"] = signHMACSHA256(strings.Join(parts, "&"), secret)
	return out
}
