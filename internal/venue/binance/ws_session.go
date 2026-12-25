package binance

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/KimSeogyu/parangsae/internal/spec"
)

func (c *Client) runSpotUserWSSession(ctx context.Context, wsCfg WSConfig, msgCh chan<- []byte) error {
	conn, _, err := websocket.Dial(ctx, wsCfg.WSAPIBaseURL, nil)
	if err != nil {
		return scrubErr(err, c.cfg.Creds.APIKey, c.cfg.Creds.APISecret)
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "closing") }()
	conn.SetReadLimit(MaxResponseBytes)
	if err := c.sendSpotUserSubscribe(ctx, conn); err != nil {
		return err
	}
	return readWSLoop(ctx, conn, msgCh, c.cfg.Creds)
}

func (c *Client) sendSpotUserSubscribe(ctx context.Context, conn *websocket.Conn) error {
	tsMs := c.http.nowFn().UnixMilli()
	params := signWSAPIParams(map[string]string{
		"apiKey":    c.cfg.Creds.APIKey,
		"timestamp": strconv.FormatInt(tsMs, 10),
	}, c.cfg.Creds.APISecret)
	req := map[string]any{
		"id":     "sub-1",
		"method": "userDataStream.subscribe.signature",
		"params": params,
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		return scrubErr(err, c.cfg.Creds.APIKey, c.cfg.Creds.APISecret)
	}
	_, ackRaw, err := conn.Read(ctx)
	if err != nil {
		return scrubErr(err, c.cfg.Creds.APIKey, c.cfg.Creds.APISecret)
	}
	var ack struct {
		Status int `json:"status"`
		Error  *struct {
			Code int64  `json:"code"`
			Msg  string `json:"msg"`
		} `json:"error"`
	}
	if err := json.Unmarshal(ackRaw, &ack); err != nil {
		return err
	}
	if ack.Status != 0 && ack.Status != http.StatusOK {
		msg := ""
		if ack.Error != nil {
			msg = scrubText(ack.Error.Msg, c.cfg.Creds.APIKey, c.cfg.Creds.APISecret)
		}
		return fmt.Errorf("%w: ws subscribe status=%d msg=%s", ErrAPIRejected, ack.Status, msg)
	}
	return nil
}

func (c *Client) runPerpUserWSSession(ctx context.Context, wsCfg WSConfig, msgCh chan<- []byte) error {
	lk, err := c.createFuturesListenKey(ctx)
	if err != nil {
		return err
	}
	defer c.closeFuturesListenKey(lk)
	streamURL := strings.TrimRight(wsCfg.StreamBaseURL, "/") + "/" + lk
	conn, _, err := websocket.Dial(ctx, streamURL, nil)
	if err != nil {
		return scrubErr(err, c.cfg.Creds.APIKey, c.cfg.Creds.APISecret)
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "closing") }()
	conn.SetReadLimit(MaxResponseBytes)
	kaCtx, cancelKA := context.WithCancel(ctx)
	defer cancelKA()
	go c.keepaliveLoop(kaCtx, wsCfg.KeepaliveInterval, lk)
	return readWSLoop(ctx, conn, msgCh, c.cfg.Creds)
}

func (c *Client) createFuturesListenKey(ctx context.Context) (string, error) {
	res, err := c.http.do(ctx, restRequest{method: http.MethodPost, path: "/fapi/v1/listenKey", apiKey: true})
	if err != nil {
		return "", err
	}
	if res.statusCode != http.StatusOK {
		return "", mapHTTPError("create_listen_key", res, nil, c.cfg.Creds)
	}
	var out struct {
		ListenKey string `json:"listenKey"`
	}
	if err := json.Unmarshal(res.body, &out); err != nil {
		return "", err
	}
	if out.ListenKey == "" {
		return "", fmt.Errorf("%w: empty listenKey", ErrAPIRejected)
	}
	return out.ListenKey, nil
}

func (c *Client) keepaliveFuturesListenKey(ctx context.Context, lk string) error {
	q := url.Values{}
	q.Set("listenKey", lk)
	res, err := c.http.do(ctx, restRequest{method: http.MethodPut, path: "/fapi/v1/listenKey", query: q, apiKey: true})
	if err != nil {
		return err
	}
	if res.statusCode != http.StatusOK {
		return mapHTTPError("keepalive_listen_key", res, nil, c.cfg.Creds)
	}
	return nil
}

func (c *Client) closeFuturesListenKey(lk string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	q := url.Values{}
	q.Set("listenKey", lk)
	_, _ = c.http.do(ctx, restRequest{method: http.MethodDelete, path: "/fapi/v1/listenKey", query: q, apiKey: true})
}

func (c *Client) keepaliveLoop(ctx context.Context, interval time.Duration, lk string) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = c.keepaliveFuturesListenKey(ctx, lk)
		}
	}
}

func (c *Client) runMarketWSSession(ctx context.Context, wsCfg WSConfig, msgCh chan<- []byte) error {
	topics := marketStreamTopics(wsCfg)
	if len(topics) == 0 {
		<-ctx.Done()
		return ctx.Err()
	}
	conn, _, err := websocket.Dial(ctx, wsCfg.StreamBaseURL, nil)
	if err != nil {
		return scrubErr(err, c.cfg.Creds.APIKey, c.cfg.Creds.APISecret)
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "closing") }()
	conn.SetReadLimit(MaxResponseBytes)
	subFrame, err := json.Marshal(map[string]any{"method": "SUBSCRIBE", "params": topics, "id": 1})
	if err != nil {
		return err
	}
	if err := conn.Write(ctx, websocket.MessageText, subFrame); err != nil {
		return scrubErr(err, c.cfg.Creds.APIKey, c.cfg.Creds.APISecret)
	}
	return readWSLoop(ctx, conn, msgCh, c.cfg.Creds)
}

func readWSLoop(ctx context.Context, conn *websocket.Conn, msgCh chan<- []byte, creds Credentials) error {
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return scrubErr(err, creds.APIKey, creds.APISecret)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case msgCh <- data:
		}
	}
}

func (c *Client) runUserWSSession(ctx context.Context, wsCfg WSConfig, msgCh chan<- []byte) error {
	if c.cfg.MarketType == spec.MarketPerp {
		return c.runPerpUserWSSession(ctx, wsCfg, msgCh)
	}
	return c.runSpotUserWSSession(ctx, wsCfg, msgCh)
}
