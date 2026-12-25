package kis

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

type tradingPost struct {
	req   *http.Request
	token string
	trID  string
}

func (c *Client) pacePriority(ctx context.Context) error {
	c.priorityPending.Add(1)
	defer c.priorityPending.Add(-1)
	return c.reservePaceSlot(ctx, c.priorityMinInterval)
}

type tradingPostSpec struct {
	path    string
	trID    string
	tok     string
	payload map[string]string
}

func (c *Client) buildTradingPost(ctx context.Context, path, trID string, payload map[string]string) (tradingPost, error) {
	tok, err := c.ensureToken(ctx)
	if err != nil {
		return tradingPost{}, err
	}
	if err := c.pace(ctx); err != nil {
		return tradingPost{}, err
	}
	return c.marshalTradingPost(ctx, tradingPostSpec{path: path, trID: trID, tok: tok, payload: payload})
}

func (c *Client) buildPriorityTradingPost(ctx context.Context, path, trID string, payload map[string]string) (tradingPost, error) {
	tok, err := c.ensureToken(ctx)
	if err != nil {
		return tradingPost{}, err
	}
	if err := c.pacePriority(ctx); err != nil {
		return tradingPost{}, err
	}
	return c.marshalTradingPost(ctx, tradingPostSpec{path: path, trID: trID, tok: tok, payload: payload})
}

func (c *Client) marshalTradingPost(ctx context.Context, s tradingPostSpec) (tradingPost, error) {
	raw, err := json.Marshal(s.payload)
	if err != nil {
		return tradingPost{}, err
	}
	endpoint := strings.TrimRight(c.cfg.baseURL, "/") + s.path
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return tradingPost{}, c.scrubErrWithToken(err, s.tok)
	}
	c.setHeaders(httpReq.Header, s.tok, s.trID)
	return tradingPost{req: httpReq, token: s.tok, trID: s.trID}, nil
}

func (c *Client) sendTradingPost(p tradingPost) (httpResult, error) {
	resp, err := c.http.Do(p.req)
	if err != nil {
		return httpResult{}, markTransient(c.scrubErrWithToken(err, p.token))
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := c.readTransportBody(resp.Body, p.token)
	if err != nil {
		return httpResult{}, err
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
