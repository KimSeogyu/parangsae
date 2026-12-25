package binance

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type Client struct {
	cfg   Config
	http  *httpTransport
	quote *QuoteClient
}

func NewClient(cfg Config) (*Client, error) {
	if err := cfg.ValidateAndNormalize(); err != nil {
		return nil, err
	}
	tr, err := newHTTPTransport(cfg)
	if err != nil {
		return nil, err
	}
	qc := &QuoteClient{cfg: cfg, http: tr}
	return &Client{cfg: cfg, http: tr, quote: qc}, nil
}

func NewVenuePorts(cfg Config) (execution.VenuePorts, error) {
	c, err := NewClient(cfg)
	if err != nil {
		return execution.VenuePorts{}, err
	}
	var sc execution.ScheduleCancelPort
	if c.cfg.MarketType == spec.MarketPerp {
		sc = c
	}
	feed := NewWSFeed(c, WSConfigFromConfig(c.cfg))
	return execution.VenuePorts{
		Exec:           c,
		ScheduleCancel: sc,
		Feed:           feed,
	}, nil
}

func (c *Client) orderEndpoint() string {
	if c.cfg.MarketType == spec.MarketPerp {
		return "/fapi/v1/order"
	}
	return "/api/v3/order"
}

func (c *Client) openOrdersEndpoint() string {
	if c.cfg.MarketType == spec.MarketPerp {
		return "/fapi/v1/openOrders"
	}
	return "/api/v3/openOrders"
}

func (c *Client) SubmitOrder(ctx context.Context, req execution.SubmitOrderReq) (execution.SubmitOrderResp, error) {
	nowUs := c.http.nowFn().UnixMicro()
	if err := validateSubmitOrderReq(req, c.cfg.MarketType, c.cfg.Registry, nowUs); err != nil {
		return execution.SubmitOrderResp{}, err
	}
	q, err := buildSubmitParams(req, c.cfg.MarketType)
	if err != nil {
		return execution.SubmitOrderResp{}, err
	}
	res, err := c.http.do(ctx, restRequest{method: http.MethodPost, path: c.orderEndpoint(), query: q, signed: true})
	if err != nil {
		return execution.SubmitOrderResp{}, err
	}
	if res.statusCode != http.StatusOK {
		return execution.SubmitOrderResp{}, mapHTTPError("submit_order", res, execution.ErrOrderRejected, c.cfg.Creds)
	}
	var out wireOrder
	if err := json.Unmarshal(res.body, &out); err != nil {
		return execution.SubmitOrderResp{}, err
	}
	acceptedUs := out.TransactTime * 1000
	if acceptedUs <= 0 {
		acceptedUs = out.UpdateTime * 1000
	}
	return execution.SubmitOrderResp{
		VenueOrderID: strconv.FormatInt(out.OrderID, 10),
		AcceptedAtUs: acceptedUs,
	}, nil
}

func (c *Client) CancelOrder(ctx context.Context, req execution.CancelOrderReq) error {
	if err := validateCancelOrderReq(req, c.cfg.MarketType); err != nil {
		return err
	}
	q := url.Values{}
	q.Set("symbol", req.InstrumentID.NativeSymbol)
	if req.VenueOrderID != "" {
		q.Set("orderId", req.VenueOrderID)
	} else {
		q.Set("origClientOrderId", req.ClientOrderID)
	}
	res, err := c.http.do(ctx, restRequest{method: http.MethodDelete, path: c.orderEndpoint(), query: q, signed: true, priority: true})
	if err != nil {
		return err
	}
	if res.statusCode != http.StatusOK {
		return mapHTTPError("cancel_order", res, execution.ErrCancelRejected, c.cfg.Creds)
	}
	return nil
}

func (c *Client) QueryOrder(ctx context.Context, req execution.QueryOrderReq) (execution.OrderStatusReport, error) {
	if err := validateQueryOrderReq(req, c.cfg.MarketType); err != nil {
		return execution.OrderStatusReport{}, err
	}
	q := url.Values{}
	q.Set("symbol", req.InstrumentID.NativeSymbol)
	if req.VenueOrderID != "" {
		q.Set("orderId", req.VenueOrderID)
	} else {
		q.Set("origClientOrderId", req.ClientOrderID)
	}
	res, err := c.http.do(ctx, restRequest{method: http.MethodGet, path: c.orderEndpoint(), query: q, signed: true})
	if err != nil {
		return execution.OrderStatusReport{}, err
	}
	if res.statusCode != http.StatusOK {
		return execution.OrderStatusReport{}, mapHTTPError("query_order", res, nil, c.cfg.Creds)
	}
	var w wireOrder
	if err := json.Unmarshal(res.body, &w); err != nil {
		return execution.OrderStatusReport{}, err
	}
	rep, err := wireOrderToReport(w, c.cfg.MarketType)
	if err != nil {
		return execution.OrderStatusReport{}, err
	}
	if w.OrderID > 0 && rep.FilledQty.Sign() > 0 {
		fills, err := c.fetchOrderFills(ctx, w.Symbol, w.OrderID)
		if err != nil {
			return execution.OrderStatusReport{}, err
		}
		rep.Fills = fills
		rep.Fee, rep.FeeAsset = summarizeFillFees(fills)
	}
	return rep, nil
}

func (c *Client) QueryOpenOrders(ctx context.Context, ids []spec.InstrumentID) ([]execution.OrderStatusReport, error) {
	q := url.Values{}
	if len(ids) == 1 && ids[0].MarketType == c.cfg.MarketType {
		q.Set("symbol", ids[0].NativeSymbol)
	}
	res, err := c.http.do(ctx, restRequest{method: http.MethodGet, path: c.openOrdersEndpoint(), query: q, signed: true})
	if err != nil {
		return nil, err
	}
	if res.statusCode != http.StatusOK {
		return nil, mapHTTPError("query_open_orders", res, nil, c.cfg.Creds)
	}
	var raw []wireOrder
	if err := json.Unmarshal(res.body, &raw); err != nil {
		return nil, err
	}
	allowed := makeSymbolFilter(ids, c.cfg.MarketType)
	out := make([]execution.OrderStatusReport, 0, len(raw))
	for _, w := range raw {
		if len(allowed) > 0 && !allowed[w.Symbol] {
			continue
		}
		rep, err := wireOrderToReport(w, c.cfg.MarketType)
		if err != nil {
			return nil, err
		}
		out = append(out, rep)
	}
	return out, nil
}

func (c *Client) ScheduleCancel(ctx context.Context, ids []spec.InstrumentID, countdownMs int64) error {
	if c.cfg.MarketType != spec.MarketPerp {
		return nil
	}
	for _, id := range ids {
		if id.VenueID != spec.VenueIDBinance || id.MarketType != spec.MarketPerp {
			continue
		}
		q := url.Values{}
		q.Set("symbol", id.NativeSymbol)
		q.Set("countdownTime", strconv.FormatInt(countdownMs, 10))
		res, err := c.http.do(ctx, restRequest{method: http.MethodPost, path: "/fapi/v1/countdownCancelAll", query: q, signed: true, priority: true})
		if err != nil {
			return err
		}
		if res.statusCode != http.StatusOK {
			return mapHTTPError("schedule_cancel", res, nil, c.cfg.Creds)
		}
	}
	return nil
}

func makeSymbolFilter(ids []spec.InstrumentID, marketType spec.MarketType) map[string]bool {
	if len(ids) == 0 {
		return nil
	}
	m := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id.VenueID == spec.VenueIDBinance && id.MarketType == marketType {
			m[id.NativeSymbol] = true
		}
	}
	return m
}
