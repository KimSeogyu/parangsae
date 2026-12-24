package binance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

func (c *Client) orderPath() string {
	if c.cfg.Venue == VenuePerp {
		return "/fapi/v1/order"
	}
	return "/api/v3/order"
}

func (c *Client) openOrdersPath() string {
	if c.cfg.Venue == VenuePerp {
		return "/fapi/v1/openOrders"
	}
	return "/api/v3/openOrders"
}

func (c *Client) rememberOrderSymbol(cid, brokerOrderID, symbol string) {
	sym := strings.TrimSpace(symbol)
	if sym == "" {
		return
	}
	c.symMu.Lock()
	if cid != "" {
		c.orderSymbols[cid] = sym
	}
	if brokerOrderID != "" {
		c.orderSymbols["id:"+brokerOrderID] = sym
	}
	if base := c.baseAsset(sym); c.cfg.Venue == VenueSpot && base != "" {
		if _, exists := c.assetSymbols[base]; !exists {
			c.assetSymbols[base] = sym
		}
	}
	c.symMu.Unlock()
}

func (c *Client) baseAsset(symbol string) string {
	base, ok := strings.CutSuffix(symbol, string(c.cfg.QuoteCurrency))
	if !ok {
		return ""
	}
	return base
}

func (c *Client) lookupOrderSymbol(cid, brokerOrgNo, brokerOrderID string) string {
	if sym := strings.TrimSpace(brokerOrgNo); sym != "" {
		return sym
	}
	c.symMu.RLock()
	defer c.symMu.RUnlock()
	if brokerOrderID != "" {
		if sym := c.orderSymbols["id:"+brokerOrderID]; sym != "" {
			return sym
		}
	}
	if cid != "" {
		return c.orderSymbols[cid]
	}
	return ""
}

func (c *Client) ValidateOrder(req execution.OrderRequest) error {
	_, err := c.orderParams(req)
	return err
}

func (c *Client) orderParams(req execution.OrderRequest) (url.Values, error) {
	if c.baseAsset(req.Symbol) == "" {
		return nil, fmt.Errorf("%w: symbol %q is not quoted in %s", execution.ErrInvalidOrder, req.Symbol, c.cfg.QuoteCurrency)
	}
	return buildOrderParams(c.cfg.Venue, req)
}

func (c *Client) SubmitOrder(ctx context.Context, req execution.OrderRequest) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	params, err := c.orderParams(req)
	if err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrOrderNotSent, err)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	res, err := c.sendSignedMutation(ctx, http.MethodPost, c.orderPath(), params)
	if err != nil {
		return execution.OrderReport{}, err
	}
	return c.decodeSubmitResponse(req, res)
}

func (c *Client) decodeSubmitResponse(req execution.OrderRequest, res httpResult) (execution.OrderReport, error) {
	if res.statusCode != http.StatusOK {
		return c.handleSubmitHTTPError(req, res)
	}
	var out binanceOrderResponse
	if err := json.Unmarshal(res.body, &out); err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: decode submit response: %w", execution.ErrPayloadInvalid, err)
	}
	rep, err := c.toOrderReport(req.ClientOrderID, req.Symbol, out)
	if err != nil {
		return execution.OrderReport{}, err
	}
	c.rememberOrderSymbol(req.ClientOrderID, rep.BrokerOrderID, req.Symbol)
	if rep.State == execution.StateRejected {
		return rep, fmt.Errorf("%w: %w: exchange returned REJECTED", execution.ErrOrderRejected, ErrAPIRejected)
	}
	if rep.BrokerOrderID == "" {
		return execution.OrderReport{}, fmt.Errorf("%w: empty orderId in submit response", ErrAPIRejected)
	}
	return rep, nil
}

func (c *Client) handleSubmitHTTPError(req execution.OrderRequest, res httpResult) (execution.OrderReport, error) {
	code, msg, ok := extractAPIError(res.body)
	if res.statusCode == http.StatusTooManyRequests {
		return execution.OrderReport{
			ClientOrderID: req.ClientOrderID,
			State:         execution.StateRejected,
			RejectReason:  "rate_limited_429",
		}, fmt.Errorf("%w: %w", execution.ErrOrderRejected, ErrRateLimited)
	}
	if ok && isTimeoutCode(code) {
		return execution.OrderReport{}, fmt.Errorf("%w: %w", ErrOrderTimeout, c.apiError("submit", res))
	}
	if ok && isDefinitiveOrderRejectCode(code) {
		reason := fmt.Sprintf("code=%d msg=%s", code, c.scrub(msg, res.sig))
		return execution.OrderReport{
			ClientOrderID: req.ClientOrderID,
			State:         execution.StateRejected,
			RejectReason:  reason,
		}, fmt.Errorf("%w: %w: %s", execution.ErrOrderRejected, ErrAPIRejected, reason)
	}
	return execution.OrderReport{}, c.apiError("submit", res)
}

func (c *Client) CancelOrder(ctx context.Context, req execution.CancelRequest) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cid := strings.TrimSpace(req.ClientOrderID)
	if cid == "" {
		return execution.OrderReport{}, execution.ErrEmptyClientOrderID
	}
	sym := c.lookupOrderSymbol(cid, req.Symbol, req.BrokerOrderID)
	if sym == "" {
		sym = strings.TrimSpace(req.BrokerOrgNo)
	}
	if sym == "" {
		return execution.OrderReport{}, fmt.Errorf("%w: symbol required to cancel %s", execution.ErrInvalidOrder, cid)
	}
	params := url.Values{}
	params.Set("symbol", sym)
	if ordID := strings.TrimSpace(req.BrokerOrderID); ordID != "" {
		params.Set("orderId", ordID)
	} else {
		params.Set("origClientOrderId", cid)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	res, err := c.sendSignedMutation(ctx, http.MethodDelete, c.orderPath(), params)
	if err != nil {
		return execution.OrderReport{}, err
	}
	return c.decodeCancelResponse(ctx, req, sym, res)
}

func (c *Client) decodeCancelResponse(ctx context.Context, req execution.CancelRequest, sym string, res httpResult) (execution.OrderReport, error) {
	if res.statusCode == http.StatusOK {
		var out binanceOrderResponse
		if err := json.Unmarshal(res.body, &out); err != nil {
			return execution.OrderReport{}, fmt.Errorf("%w: decode cancel response: %w", execution.ErrPayloadInvalid, err)
		}
		rep, err := c.toOrderReport(req.ClientOrderID, sym, out)
		if err != nil {
			return execution.OrderReport{}, err
		}
		c.rememberOrderSymbol(req.ClientOrderID, rep.BrokerOrderID, sym)
		return rep, nil
	}
	code, msg, ok := extractAPIError(res.body)
	if ok && (isUnknownOrderCancelCode(code) || isNotFoundCode(code)) {
		if qRep, qErr := c.QueryOrder(ctx, execution.QueryOrderRequest{
			ClientOrderID: req.ClientOrderID,
			BrokerOrgNo:   sym,
			BrokerOrderID: req.BrokerOrderID,
			Date:          req.Date,
		}); qErr == nil && (qRep.State == execution.StateCanceled || qRep.State == execution.StateExpired) {
			return qRep, nil
		}
		return execution.OrderReport{}, fmt.Errorf("%w: code=%d msg=%s", execution.ErrCancelDenied, code, c.scrub(msg, res.sig))
	}
	return execution.OrderReport{}, c.apiError("cancel", res)
}

func (c *Client) QueryOrder(ctx context.Context, req execution.QueryOrderRequest) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cid := strings.TrimSpace(req.ClientOrderID)
	if cid == "" {
		return execution.OrderReport{}, execution.ErrEmptyClientOrderID
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	sym := c.lookupOrderSymbol(cid, req.BrokerOrgNo, req.BrokerOrderID)
	if sym == "" {
		return c.queryOrderFromOpenOrders(ctx, cid, strings.TrimSpace(req.BrokerOrderID))
	}
	params := url.Values{}
	params.Set("symbol", sym)
	if ordID := strings.TrimSpace(req.BrokerOrderID); ordID != "" {
		params.Set("orderId", ordID)
	} else {
		params.Set("origClientOrderId", cid)
	}
	return c.fetchOrderByParams(ctx, cid, sym, params)
}

func (c *Client) fetchOrderByParams(ctx context.Context, cid, sym string, params url.Values) (execution.OrderReport, error) {
	res, err := c.getSigned(ctx, c.orderPath(), params)
	if err != nil {
		if !errors.Is(err, ErrIPBanned) {
			return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrStatusUnavailable, err)
		}
		return execution.OrderReport{}, err
	}
	if res.statusCode != http.StatusOK {
		return c.handleQueryHTTPError("query_order", res)
	}
	var out binanceOrderResponse
	if err := json.Unmarshal(res.body, &out); err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: decode order response: %w", execution.ErrPayloadInvalid, err)
	}
	rep, err := c.toOrderReport(cid, sym, out)
	if err != nil {
		return execution.OrderReport{}, err
	}
	c.rememberOrderSymbol(cid, rep.BrokerOrderID, rep.BrokerOrgNo)
	return rep, nil
}

func (c *Client) handleQueryHTTPError(op string, res httpResult) (execution.OrderReport, error) {
	code, _, ok := extractAPIError(res.body)
	if ok && isNotFoundCode(code) {
		return execution.OrderReport{}, execution.ErrOrderNotFound
	}
	apiErr := c.apiError(op, res)
	if isTransientStatus(res.statusCode, code) {
		return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrStatusUnavailable, apiErr)
	}
	return execution.OrderReport{}, apiErr
}

func (c *Client) queryOrderFromOpenOrders(ctx context.Context, cid, brokerOrderID string) (execution.OrderReport, error) {
	res, err := c.getSigned(ctx, c.openOrdersPath(), nil)
	if err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrStatusUnavailable, err)
	}
	if res.statusCode != http.StatusOK {
		return c.handleQueryHTTPError("open_orders", res)
	}
	var rows []binanceOrderResponse
	if err := json.Unmarshal(res.body, &rows); err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: decode openOrders: %w", execution.ErrPayloadInvalid, err)
	}
	for _, r := range rows {
		idStr := strconv.FormatInt(r.OrderID, 10)
		if (brokerOrderID != "" && idStr == brokerOrderID) || (cid != "" && r.ClientOrderID == cid) {
			rep, err := c.toOrderReport(cid, r.Symbol, r)
			if err != nil {
				return execution.OrderReport{}, err
			}
			c.rememberOrderSymbol(cid, rep.BrokerOrderID, rep.BrokerOrgNo)
			return rep, nil
		}
	}
	return execution.OrderReport{}, execution.ErrOrderNotFound
}
