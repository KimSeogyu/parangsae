package binance

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

type httpResult struct {
	statusCode int
	header     http.Header
	body       []byte
	sig        string
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func validateBaseURL(mode execution.Mode, rawURL string) error {
	trimmed := strings.TrimSpace(rawURL)
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return fmt.Errorf("%w: invalid base URL", ErrInsecureBaseURL)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%w: base URL must not contain userinfo, query, or fragment", ErrInsecureBaseURL)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if mode == execution.ModeLive && !isLoopbackHost(u.Hostname()) {
			return fmt.Errorf("%w: got %s", ErrInsecureBaseURL, sanitizeURLForLog(trimmed))
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported scheme %q", ErrInsecureBaseURL, u.Scheme)
	}
}

func readBounded(r io.Reader, maxBytes int64) ([]byte, error) {
	lr := io.LimitReader(r, maxBytes+1)
	b, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > maxBytes {
		return nil, ErrResponseTooLarge
	}
	return b, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) IsBanned() bool {
	c.banMu.Lock()
	defer c.banMu.Unlock()
	return !c.bannedUntil.IsZero() && c.now().Before(c.bannedUntil)
}

func (c *Client) BanUntil() time.Time {
	c.banMu.Lock()
	defer c.banMu.Unlock()
	return c.bannedUntil
}

func (c *Client) checkBanBeforeSend() error {
	c.banMu.Lock()
	until := c.bannedUntil
	reason := c.banReason
	c.banMu.Unlock()
	if until.IsZero() || !c.now().Before(until) {
		return nil
	}
	return fmt.Errorf("%w: %w: banned until %s (%s)", execution.ErrOrderNotSent, ErrIPBanned, until.UTC().Format(time.RFC3339), reason)
}

func parseRetryAfter(hdr http.Header, fallback time.Duration) time.Duration {
	if hdr == nil {
		return fallback
	}
	raw := strings.TrimSpace(hdr.Get("Retry-After"))
	if raw == "" {
		return fallback
	}
	secs, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || secs <= 0 {
		return fallback
	}
	return time.Duration(secs) * time.Second
}

func (c *Client) latchBan(hdr http.Header, body []byte, sig string) error {
	wait := parseRetryAfter(hdr, defaultBanDuration)
	until := c.now().Add(wait)
	reason := "http_418"
	if code, msg, ok := extractAPIError(body); ok && (code != 0 || msg != "") {
		reason = fmt.Sprintf("code=%d msg=%s", code, c.scrub(msg, sig))
	}
	c.banMu.Lock()
	if until.After(c.bannedUntil) {
		c.bannedUntil = until
		c.banReason = reason
	}
	c.banMu.Unlock()
	return fmt.Errorf("%w: %w: retry_after=%s (%s)", ErrAPIRejected, ErrIPBanned, wait, reason)
}

func (c *Client) SyncTime(ctx context.Context) (int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	path := "/api/v3/time"
	if c.cfg.Venue == VenuePerp {
		path = "/fapi/v1/time"
	}
	res, err := c.getPublic(ctx, path, nil)
	if err != nil {
		return 0, err
	}
	if res.statusCode != http.StatusOK {
		return 0, c.apiError("time", res)
	}
	var out struct {
		ServerTime int64 `json:"serverTime"`
	}
	if err := json.Unmarshal(res.body, &out); err != nil {
		return 0, fmt.Errorf("%w: invalid time response: %w", ErrAPIRejected, err)
	}
	if out.ServerTime <= 0 {
		return 0, fmt.Errorf("%w: non-positive serverTime %d", ErrAPIRejected, out.ServerTime)
	}
	offset := out.ServerTime - c.now().UnixMilli()
	c.timeOffsetMs.Store(offset)
	return offset, nil
}

func (c *Client) doRawRequest(req *http.Request, sig string) (httpResult, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return httpResult{}, c.scrubErr(err, sig)
	}
	body, readErr := readBounded(resp.Body, MaxResponseBytes)
	_ = resp.Body.Close()
	if readErr != nil {
		return httpResult{}, c.scrubErr(readErr, sig)
	}
	if resp.StatusCode == http.StatusTeapot {
		return httpResult{}, c.latchBan(resp.Header, body, sig)
	}
	return httpResult{
		statusCode: resp.StatusCode,
		header:     resp.Header,
		body:       body,
		sig:        sig,
	}, nil
}

func (c *Client) getPublic(ctx context.Context, path string, query url.Values) (httpResult, error) {
	if err := c.checkBanBeforeSend(); err != nil {
		return httpResult{}, err
	}
	endpoint := strings.TrimRight(c.cfg.BaseURL, "/") + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return httpResult{}, c.scrubErr(err, "")
	}
	if c.cfg.APIKey != "" {
		req.Header.Set("X-MBX-APIKEY", c.cfg.APIKey)
	}
	return c.doRawRequest(req, "")
}

func (c *Client) buildSignedRequest(ctx context.Context, method, path string, params url.Values) (*http.Request, string, error) {
	if err := c.checkBanBeforeSend(); err != nil {
		return nil, "", err
	}
	if err := ctx.Err(); err != nil {
		return nil, "", fmt.Errorf("%w: %w", execution.ErrOrderNotSent, err)
	}
	signedQuery, sig := c.signParams(cloneValues(params))
	endpoint := strings.TrimRight(c.cfg.BaseURL, "/") + path + "?" + signedQuery
	req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", execution.ErrOrderNotSent, c.scrubErr(err, sig))
	}
	req.Header.Set("X-MBX-APIKEY", c.cfg.APIKey)
	return req, sig, nil
}

func cloneValues(in url.Values) url.Values {
	out := make(url.Values, len(in))
	for k, v := range in {
		cp := make([]string, len(v))
		copy(cp, v)
		out[k] = cp
	}
	return out
}

func (c *Client) resyncAfterTimestampSkew(ctx context.Context, res httpResult) bool {
	if res.statusCode != http.StatusBadRequest {
		return false
	}
	code, _, _ := extractAPIError(res.body)
	if !isTimestampSkewCode(code) {
		return false
	}
	_, err := c.SyncTime(ctx)
	return err == nil
}

func (c *Client) getSigned(ctx context.Context, path string, params url.Values) (httpResult, error) {
	const maxRateRetries = 2
	rateRetries := 0
	syncedTime := false
	for {
		req, sig, err := c.buildSignedRequest(ctx, http.MethodGet, path, params)
		if err != nil {
			return httpResult{}, err
		}
		res, err := c.doRawRequest(req, sig)
		if err != nil {
			return httpResult{}, err
		}
		if !syncedTime && c.resyncAfterTimestampSkew(ctx, res) {
			syncedTime = true
			continue
		}
		if res.statusCode != http.StatusTooManyRequests || rateRetries >= maxRateRetries {
			return res, nil
		}
		rateRetries++
		wait := min(parseRetryAfter(res.header, 100*time.Millisecond), 2*time.Second)
		if err := sleepCtx(ctx, wait); err != nil {
			return httpResult{}, err
		}
	}
}

func (c *Client) sendSignedMutation(ctx context.Context, method, path string, params url.Values) (httpResult, error) {
	req, sig, err := c.buildSignedRequest(ctx, method, path, params)
	if err != nil {
		return httpResult{}, err
	}
	res, err := c.doRawRequest(req, sig)
	if err != nil {
		return httpResult{}, err
	}
	c.resyncAfterTimestampSkew(ctx, res)
	return res, nil
}
