package kis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

type cachedToken struct {
	AccessToken   string `json:"access_token"`
	ExpiresAtUnix int64  `json:"expires_at_unix"`
}

func (c *Client) loadCachedToken() bool {
	if c.cfg.tokenCachePath == "" {
		return false
	}
	b, err := secrets.ReadTokenCacheFile(c.cfg.tokenCachePath, maxTokenCacheBytes)
	if err != nil {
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
	if c.cfg.tokenCachePath == "" || c.token == "" {
		return
	}
	raw, err := json.Marshal(cachedToken{
		AccessToken:   c.token,
		ExpiresAtUnix: c.expires.Unix(),
	})
	if err != nil {
		return
	}
	_ = secrets.WriteTokenCacheFile(c.cfg.tokenCachePath, raw)
}

func (c *Client) invalidateToken(failedTok string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if failedTok == "" || c.token == failedTok {
		c.token = ""
		c.expires = time.Time{}
	}
	if c.cfg.tokenCachePath == "" {
		return
	}
	if failedTok != "" {
		b, err := secrets.ReadTokenCacheFile(c.cfg.tokenCachePath, maxTokenCacheBytes)
		if err != nil {
			return
		}
		var ct cachedToken
		if json.Unmarshal(b, &ct) != nil || ct.AccessToken != failedTok {
			return
		}
	}
	_ = secrets.WriteTokenCacheFile(c.cfg.tokenCachePath, []byte("{}"))
}

func (c *Client) fetchTokenBody(ctx context.Context) ([]byte, error) {
	payload := map[string]string{
		"grant_type": "client_credentials",
		"appkey":     c.cfg.appKey,
		"appsecret":  c.cfg.appSecret,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(c.cfg.baseURL)
	if err != nil {
		return nil, c.scrubErrWithToken(err, c.token)
	}
	resp, err := venuehttp.PostReadRPC(ctx, c.http, venuehttp.ReadRPCRequest{
		Registry: c.cfg.registry,
		Venue:    spec.VenueIDKRX,
		Env:      c.cfg.env,
		Endpoint: spec.EndpointSpec{Scheme: u.Scheme, Host: u.Host, Path: tokenIssuePath},
		Body:     raw,
	})
	if err != nil {
		scrubbed := c.scrubErrWithToken(err, c.token)
		if errors.Is(err, venuehttp.ErrEndpointNotAllowed) || errors.Is(err, venuehttp.ErrInsecureScheme) {
			return nil, scrubbed
		}
		return nil, markTransient(scrubbed)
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
