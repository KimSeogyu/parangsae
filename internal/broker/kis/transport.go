package kis

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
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

func (c *Client) pace(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.minInterval <= 0 {
		return nil
	}
	c.reqMu.Lock()
	now := time.Now()
	prev := c.lastReq
	var wait time.Duration
	reserved := now
	if !prev.IsZero() {
		if next := prev.Add(c.minInterval); next.After(now) {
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

func (c *Client) setHeaders(req *http.Request, token, trID string) {
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("authorization", "Bearer "+token)
	req.Header.Set("appkey", c.cfg.AppKey)
	req.Header.Set("appsecret", c.cfg.AppSecret)
	req.Header.Set("tr_id", trID)
	req.Header.Set("custtype", "P")
}

func (c *Client) doReadOnlyOnce(ctx context.Context, buildReq func(token string) (*http.Request, error)) (httpResult, error) {
	tok, err := c.ensureToken(ctx)
	if err != nil {
		return httpResult{}, err
	}
	if err := c.pace(ctx); err != nil {
		return httpResult{}, err
	}
	req, err := buildReq(tok)
	if err != nil {
		return httpResult{}, c.scrubErrWithToken(err, tok)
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
	}, nil
}

func (c *Client) doReadOnly(ctx context.Context, buildReq func(token string) (*http.Request, error)) (httpResult, error) {
	const maxRateRetries = 2
	tokenRefreshed := false
	rateRetries := 0
	for {
		res, err := c.doReadOnlyOnce(ctx, buildReq)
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
	res, err := c.doReadOnly(ctx, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		c.setHeaders(req, tok, trID)
		if trCont != "" {
			req.Header.Set("tr_cont", trCont)
		}
		return req, nil
	})
	res.trID = trID
	return res, err
}

type tradingPost struct {
	req   *http.Request
	token string
	trID  string
}

func (c *Client) buildTradingPost(ctx context.Context, path, trID string, payload map[string]string) (tradingPost, error) {
	tok, err := c.ensureToken(ctx)
	if err != nil {
		return tradingPost{}, err
	}
	if err := c.pace(ctx); err != nil {
		return tradingPost{}, err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return tradingPost{}, err
	}
	endpoint := strings.TrimRight(c.cfg.BaseURL, "/") + path
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return tradingPost{}, c.scrubErrWithToken(err, tok)
	}
	c.setHeaders(httpReq, tok, trID)
	return tradingPost{req: httpReq, token: tok, trID: trID}, nil
}

func (c *Client) prepareTradingPost(ctx context.Context, path, trID string, payload map[string]string) (tradingPost, error) {
	post, err := c.buildTradingPost(ctx, path, trID, payload)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return tradingPost{}, fmt.Errorf("%w: %w", execution.ErrOrderNotSent, err)
	}
	return post, nil
}

func (c *Client) sendTradingPost(p tradingPost) (httpResult, error) {
	resp, err := c.http.Do(p.req)
	if err != nil {
		return httpResult{}, c.scrubErrWithToken(err, p.token)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := readBounded(resp.Body, MaxResponseBytes)
	if err != nil {
		return httpResult{}, c.scrubErrWithToken(err, p.token)
	}
	return httpResult{
		statusCode: resp.StatusCode,
		header:     resp.Header,
		body:       body,
		token:      p.token,
		trID:       p.trID,
	}, nil
}

type contCursor struct {
	op     string
	fk100  string
	nk100  string
	trCont string
}

func (cc *contCursor) advance(hdr http.Header, nextFK, nextNK string, page int) (bool, error) {
	respTrCont := ""
	if hdr != nil {
		respTrCont = strings.TrimSpace(hdr.Get("tr_cont"))
	}
	if !strings.EqualFold(respTrCont, "F") && !strings.EqualFold(respTrCont, "M") {
		return true, nil
	}
	if (strings.TrimSpace(nextFK) == "" && strings.TrimSpace(nextNK) == "") ||
		(nextFK == cc.fk100 && nextNK == cc.nk100) {
		return false, fmt.Errorf("kis %s: pagination stalled at page %d", cc.op, page+1)
	}
	cc.fk100 = nextFK
	cc.nk100 = nextNK
	cc.trCont = "N"
	return false, nil
}
