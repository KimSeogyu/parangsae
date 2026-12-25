package kis

import (
	"context"
	"net/http"
	"time"
)

type httpResult struct {
	statusCode int
	header     http.Header
	body       []byte
	token      string
	trID       string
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

func (c *Client) reservePaceSlot(ctx context.Context, interval time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if interval <= 0 {
		return nil
	}
	c.reqMu.Lock()
	now := time.Now()
	prev := c.lastReq
	var wait time.Duration
	reserved := now
	if !prev.IsZero() {
		if next := prev.Add(interval); next.After(now) {
			wait = next.Sub(now)
			reserved = next
		}
	}
	c.lastReq = reserved
	c.reqMu.Unlock()

	if wait <= 0 {
		return nil
	}
	if err := sleepCtx(ctx, wait); err != nil {
		c.reqMu.Lock()
		if c.lastReq.Equal(reserved) {
			c.lastReq = prev
		}
		c.reqMu.Unlock()
		return err
	}
	return nil
}

func (c *Client) pace(ctx context.Context) error {
	for c.priorityPending.Load() > 0 {
		if err := sleepCtx(ctx, 2*time.Millisecond); err != nil {
			return err
		}
	}
	return c.reservePaceSlot(ctx, c.minInterval)
}

func (c *Client) setHeaders(h http.Header, token, trID string) {
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("authorization", "Bearer "+token)
	h.Set("appkey", c.cfg.appKey)
	h.Set("appsecret", c.cfg.appSecret)
	h.Set("tr_id", trID)
	h.Set("custtype", "P")
}

func (c *Client) doReadOnlyOnce(ctx context.Context, rawURL, trID, trCont string) (httpResult, error) {
	tok, err := c.ensureToken(ctx)
	if err != nil {
		return httpResult{}, err
	}
	if err := c.pace(ctx); err != nil {
		return httpResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return httpResult{}, c.scrubErrWithToken(err, tok)
	}
	c.setHeaders(req.Header, tok, trID)
	if trCont != "" {
		req.Header.Set("tr_cont", trCont)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return httpResult{}, markTransient(c.scrubErrWithToken(err, tok))
	}
	body, readErr := c.readTransportBody(resp.Body, tok)
	_ = resp.Body.Close()
	if readErr != nil {
		return httpResult{}, readErr
	}
	return httpResult{
		statusCode: resp.StatusCode,
		header:     resp.Header,
		body:       body,
		token:      tok,
		trID:       trID,
	}, nil
}

func (c *Client) doReadOnly(ctx context.Context, rawURL, trID, trCont string) (httpResult, error) {
	const maxRateRetries = 2
	tokenRefreshed := false
	rateRetries := 0
	for {
		res, err := c.doReadOnlyOnce(ctx, rawURL, trID, trCont)
		if err != nil {
			return httpResult{}, err
		}
		if res.statusCode == http.StatusUnauthorized || isExpiredTokenBody(res.body) {
			c.invalidateToken(res.token)
			if tokenRefreshed {
				return res, nil
			}
			tokenRefreshed = true
			continue
		}
		if !isRateLimitBody(res.body) || rateRetries >= maxRateRetries {
			return res, nil
		}
		rateRetries++
		if err := sleepCtx(ctx, c.rateRetryWait); err != nil {
			return httpResult{}, err
		}
	}
}

func (c *Client) getReadOnly(ctx context.Context, rawURL, trID, trCont string) (httpResult, error) {
	return c.doReadOnly(ctx, rawURL, trID, trCont)
}
