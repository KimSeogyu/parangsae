package kis

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/forward"
)

type cachedToken struct {
	AccessToken   string `json:"access_token"`
	ExpiresAtUnix int64  `json:"expires_at_unix"`
}

func readSecureTokenFile(path string) ([]byte, bool) {
	linfo, err := os.Lstat(path)
	if err != nil || !linfo.Mode().IsRegular() || linfo.Mode().Perm()&0o077 != 0 {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	finfo, err := f.Stat()
	if err != nil || !os.SameFile(linfo, finfo) || !finfo.Mode().IsRegular() || finfo.Mode().Perm()&0o077 != 0 {
		return nil, false
	}
	b, err := readBounded(f, maxTokenCacheBytes)
	if err != nil {
		return nil, false
	}
	return b, true
}

func (c *Client) loadCachedToken() bool {
	if c.cfg.TokenCachePath == "" {
		return false
	}
	b, ok := readSecureTokenFile(c.cfg.TokenCachePath)
	if !ok {
		return false
	}
	var ct cachedToken
	if err := json.Unmarshal(b, &ct); err != nil || ct.AccessToken == "" || ct.ExpiresAtUnix <= 0 {
		return false
	}
	exp := time.Unix(ct.ExpiresAtUnix, 0)
	if !time.Now().Before(exp.Add(-5 * time.Minute)) {
		return false
	}
	c.token = ct.AccessToken
	c.expires = exp
	return true
}

func (c *Client) saveCachedToken() {
	if c.cfg.TokenCachePath == "" || c.token == "" {
		return
	}
	raw, err := json.Marshal(cachedToken{
		AccessToken:   c.token,
		ExpiresAtUnix: c.expires.Unix(),
	})
	if err != nil {
		return
	}
	_ = forward.WriteFileAtomic(c.cfg.TokenCachePath, raw, 0o600)
}

func (c *Client) invalidateToken(failedTok string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if failedTok == "" || c.token == failedTok {
		c.token = ""
		c.expires = time.Time{}
	}
	if c.cfg.TokenCachePath == "" {
		return
	}
	if failedTok != "" {
		b, ok := readSecureTokenFile(c.cfg.TokenCachePath)
		if !ok {
			return
		}
		var ct cachedToken
		if json.Unmarshal(b, &ct) != nil || ct.AccessToken != failedTok {
			return
		}
	}
	_ = forward.WriteFileAtomic(c.cfg.TokenCachePath, []byte("{}"), 0o600)
}

func (c *Client) fetchTokenBody(ctx context.Context) ([]byte, error) {
	payload := map[string]string{
		"grant_type": "client_credentials",
		"appkey":     c.cfg.AppKey,
		"appsecret":  c.cfg.AppSecret,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.cfg.BaseURL, "/")+tokenIssuePath, bytes.NewReader(raw))
	if err != nil {
		return nil, c.scrubErrWithToken(err, c.token)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, markTransient(c.scrubErrWithToken(err, c.token))
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := c.readTransportBody(resp.Body, c.token)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		apiErr := c.apiErrorWithToken("token", httpResult{statusCode: resp.StatusCode, body: body, token: c.token})
		if isTransientStatus(resp.StatusCode, body) || isTokenIssuanceLimitBody(body) {
			return nil, markTransient(apiErr)
		}
		return nil, apiErr
	}
	return body, nil
}

func (c *Client) ensureToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if c.token != "" && time.Now().Before(c.expires.Add(-5*time.Minute)) {
		return c.token, nil
	}
	if c.loadCachedToken() {
		return c.token, nil
	}
	if err := c.pace(ctx); err != nil {
		return "", err
	}
	body, err := c.fetchTokenBody(ctx)
	if err != nil {
		return "", err
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.AccessToken == "" {
		return "", fmt.Errorf("%w: invalid token payload", ErrAPIRejected)
	}
	if out.ExpiresIn <= 0 {
		out.ExpiresIn = 3600
	} else if out.ExpiresIn > maxTokenExpiresInSec {
		out.ExpiresIn = maxTokenExpiresInSec
	}
	c.token = out.AccessToken
	c.expires = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
	c.saveCachedToken()
	return c.token, nil
}
