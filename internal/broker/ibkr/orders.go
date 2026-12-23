package ibkr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type ibkrOrderTicket struct {
	ConID     int64           `json:"conid"`
	OrderType string          `json:"orderType"`
	Side      string          `json:"side"`
	Quantity  json.RawMessage `json:"quantity"`
	TIF       string          `json:"tif"`
	COID      string          `json:"cOID"`
	Price     json.RawMessage `json:"price,omitempty"`
	AuxPrice  json.RawMessage `json:"auxPrice,omitempty"`
}

type ibkrOrdersSubmitPayload struct {
	Orders []ibkrOrderTicket `json:"orders"`
}

type ibkrOrderPricing struct {
	orderType string
	price     json.RawMessage
	auxPrice  json.RawMessage
}

func validateSymbol(symbol string) error {
	s := strings.TrimSpace(symbol)
	if s == "" || s != symbol || strings.ContainsAny(s, " /?#") {
		return fmt.Errorf("%w: invalid US equity symbol %q", execution.ErrInvalidOrder, symbol)
	}
	return nil
}

func mapSide(side ledger.Side) (string, error) {
	switch side {
	case ledger.SideBuy:
		return "BUY", nil
	case ledger.SideSell:
		return "SELL", nil
	default:
		return "", fmt.Errorf("%w: invalid side %d", execution.ErrInvalidOrder, side)
	}
}

func mapTIF(tif execution.TimeInForce) (string, error) {
	switch tif {
	case 0, execution.TIFDay:
		return "DAY", nil
	case execution.TIFGTC:
		return "GTC", nil
	case execution.TIFIOC:
		return "IOC", nil
	case execution.TIFFOK:
		return "FOK", nil
	case execution.TIFMOO:
		return "OPG", nil
	case execution.TIFMOC:
		return "CLS", nil
	default:
		return "", fmt.Errorf("%w: unsupported time-in-force %d", execution.ErrInvalidOrder, tif)
	}
}

func mapOrderTypeAndPrices(req execution.OrderRequest) (ibkrOrderPricing, error) {
	switch req.Type {
	case execution.OrderMarket:
		if !req.LimitPrice.IsZero() || !req.StopPrice.IsZero() {
			return ibkrOrderPricing{}, fmt.Errorf("%w: market order must not set limit or stop price", execution.ErrInvalidOrder)
		}
		return ibkrOrderPricing{orderType: "MKT"}, nil
	case execution.OrderLimit:
		if req.LimitPrice.Ticks() <= 0 || !req.StopPrice.IsZero() {
			return ibkrOrderPricing{}, fmt.Errorf("%w: limit order requires positive limit price and no stop price", execution.ErrInvalidOrder)
		}
		return ibkrOrderPricing{
			orderType: "LMT",
			price:     json.RawMessage(fixed.FormatDecimal(req.LimitPrice.Ticks())),
		}, nil
	case execution.OrderStop:
		if req.StopPrice.Ticks() <= 0 || !req.LimitPrice.IsZero() {
			return ibkrOrderPricing{}, fmt.Errorf("%w: stop order requires positive stop price and no limit price", execution.ErrInvalidOrder)
		}
		return ibkrOrderPricing{
			orderType: "STP",
			auxPrice:  json.RawMessage(fixed.FormatDecimal(req.StopPrice.Ticks())),
		}, nil
	case execution.OrderStopLimit:
		if req.StopPrice.Ticks() <= 0 || req.LimitPrice.Ticks() <= 0 {
			return ibkrOrderPricing{}, fmt.Errorf("%w: stop-limit order requires positive stop and limit prices", execution.ErrInvalidOrder)
		}
		return ibkrOrderPricing{
			orderType: "STP_LMT",
			price:     json.RawMessage(fixed.FormatDecimal(req.LimitPrice.Ticks())),
			auxPrice:  json.RawMessage(fixed.FormatDecimal(req.StopPrice.Ticks())),
		}, nil
	default:
		return ibkrOrderPricing{}, fmt.Errorf("%w: unsupported order type %d", execution.ErrInvalidOrder, req.Type)
	}
}

func buildOrderTicket(req execution.OrderRequest, conID int64) (ibkrOrderTicket, error) {
	if err := validateSymbol(req.Symbol); err != nil {
		return ibkrOrderTicket{}, err
	}
	if req.Market != 0 && req.Market != instrument.MarketUS {
		return ibkrOrderTicket{}, fmt.Errorf("%w: unsupported IBKR market %d", execution.ErrInvalidOrder, req.Market)
	}
	if req.Qty.Ticks() <= 0 {
		return ibkrOrderTicket{}, fmt.Errorf("%w: non-positive qty %d", execution.ErrInvalidOrder, req.Qty.Ticks())
	}
	sideStr, err := mapSide(req.Side)
	if err != nil {
		return ibkrOrderTicket{}, err
	}
	tifStr, err := mapTIF(req.TIF)
	if err != nil {
		return ibkrOrderTicket{}, err
	}
	pricing, err := mapOrderTypeAndPrices(req)
	if err != nil {
		return ibkrOrderTicket{}, err
	}
	return ibkrOrderTicket{
		ConID:     conID,
		OrderType: pricing.orderType,
		Side:      sideStr,
		Quantity:  json.RawMessage(fixed.FormatDecimal(req.Qty.Ticks())),
		TIF:       tifStr,
		COID:      strings.TrimSpace(req.ClientOrderID),
		Price:     pricing.price,
		AuxPrice:  pricing.auxPrice,
	}, nil
}

func ValidateOrderConstraints(req execution.OrderRequest) error {
	_, err := buildOrderTicket(req, 1)
	return err
}

func (*Client) ValidateOrder(req execution.OrderRequest) error {
	return ValidateOrderConstraints(req)
}

func (c *Client) SubmitOrder(ctx context.Context, req execution.OrderRequest) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cid := strings.TrimSpace(req.ClientOrderID)
	if cid == "" {
		return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrOrderNotSent, execution.ErrEmptyClientOrderID)
	}
	if err := ValidateOrderConstraints(req); err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrOrderNotSent, err)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	conID, err := c.resolveConID(ctx, req.Symbol)
	if errors.Is(err, errSeveralUSContracts) {
		return execution.OrderReport{}, fmt.Errorf("%w: %w; pin one in Config.ConIDs", execution.ErrOrderNotSent, err)
	}
	if err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrOrderNotSent, err)
	}
	ticket, err := buildOrderTicket(req, conID)
	if err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrOrderNotSent, err)
	}
	endpoint := fmt.Sprintf("%s/v1/api/iserver/account/%s/orders", c.cfg.BaseURL, url.PathEscape(c.cfg.AccountID))
	httpReq, err := c.prepareWrite(ctx, http.MethodPost, endpoint, ibkrOrdersSubmitPayload{Orders: []ibkrOrderTicket{ticket}})
	if err != nil {
		return execution.OrderReport{}, err
	}
	res, err := c.sendWrite(httpReq)
	if err != nil {
		return execution.OrderReport{}, err
	}
	if res.statusCode < 200 || res.statusCode >= 300 {
		return c.handleSubmitHTTPError(cid, res)
	}
	var items []ibkrOrderReplyItem
	if err := json.Unmarshal(res.body, &items); err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: decode submit response: %w", execution.ErrPayloadInvalid, err)
	}
	finalItem, err := c.resolveConfirmLoop(ctx, cid, items)
	if err != nil {
		return c.submitConfirmErrorReport(cid, err), err
	}
	return c.orderReportFromReplyItem(cid, finalItem)
}

func (c *Client) submitConfirmErrorReport(cid string, err error) execution.OrderReport {
	if isRejectOrNotSent(err) {
		return execution.OrderReport{
			ClientOrderID: cid,
			State:         execution.StateRejected,
			RejectReason:  c.scrub(err.Error()),
		}
	}
	return execution.OrderReport{ClientOrderID: cid}
}

func isRejectOrNotSent(err error) bool {
	return errors.Is(err, execution.ErrOrderRejected)
}

func (c *Client) handleSubmitHTTPError(cid string, res httpResult) (execution.OrderReport, error) {
	apiErr := c.apiError("submit_order", res.statusCode, res.body)
	if isDefinitiveRejectStatus(res.statusCode) {
		return execution.OrderReport{
			ClientOrderID: cid,
			State:         execution.StateRejected,
			RejectReason:  c.scrub(extractAPIError(res.body)),
		}, fmt.Errorf("%w: %w", execution.ErrOrderRejected, apiErr)
	}
	return execution.OrderReport{}, apiErr
}

func (c *Client) orderReportFromReplyItem(cid string, item ibkrOrderReplyItem) (execution.OrderReport, error) {
	state, err := mapIBKROrderState(item.OrderStatus, true, 0)
	if err != nil {
		return execution.OrderReport{}, err
	}
	if state == execution.StateFilled || state == execution.StatePartiallyFilled {
		state = execution.StateAcked
	}
	rep := execution.OrderReport{
		ClientOrderID: cid,
		BrokerOrderID: strings.TrimSpace(item.OrderID),
		State:         state,
		Timestamp:     timeline.UtcMicros(time.Now().UTC().UnixMicro()),
	}
	if state == execution.StateRejected {
		rep.RejectReason = c.scrub(item.OrderStatus)
		return rep, fmt.Errorf("%w: status %s", execution.ErrOrderRejected, item.OrderStatus)
	}
	return rep, nil
}

func (c *Client) CancelOrder(ctx context.Context, req execution.CancelRequest) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cid := strings.TrimSpace(req.ClientOrderID)
	if cid == "" {
		return execution.OrderReport{}, execution.ErrEmptyClientOrderID
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	brokerID := strings.TrimSpace(req.BrokerOrderID)
	if brokerID == "" {
		qRep, err := c.QueryOrder(ctx, execution.QueryOrderRequest{ClientOrderID: cid})
		if err != nil {
			return execution.OrderReport{}, err
		}
		brokerID = strings.TrimSpace(qRep.BrokerOrderID)
	}
	if brokerID == "" {
		return execution.OrderReport{}, fmt.Errorf("%w: empty broker order id", execution.ErrInvalidOrder)
	}
	endpoint := fmt.Sprintf("%s/v1/api/iserver/account/%s/order/%s", c.cfg.BaseURL, url.PathEscape(c.cfg.AccountID), url.PathEscape(brokerID))
	httpReq, err := c.prepareWrite(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return execution.OrderReport{}, err
	}
	res, err := c.sendWrite(httpReq)
	if err != nil {
		return execution.OrderReport{}, err
	}
	if res.statusCode == http.StatusNotFound {
		return execution.OrderReport{}, execution.ErrOrderNotFound
	}
	if isDefinitiveRejectStatus(res.statusCode) {
		return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrCancelDenied, c.apiError("cancel_order", res.statusCode, res.body))
	}
	if res.statusCode < 200 || res.statusCode >= 300 {
		return execution.OrderReport{}, c.apiError("cancel_order", res.statusCode, res.body)
	}
	return c.queryCanceledOrder(ctx, cid, brokerID)
}

func (c *Client) queryCanceledOrder(ctx context.Context, cid, brokerID string) (execution.OrderReport, error) {
	rep, err := c.QueryOrder(ctx, execution.QueryOrderRequest{ClientOrderID: cid, BrokerOrderID: brokerID})
	if err == nil {
		return rep, nil
	}
	if errors.Is(err, execution.ErrOrderNotFound) {
		return execution.OrderReport{
			ClientOrderID: cid,
			BrokerOrderID: brokerID,
			State:         execution.StatePendingCancel,
			Timestamp:     timeline.UtcMicros(time.Now().UTC().UnixMicro()),
		}, nil
	}
	return execution.OrderReport{}, err
}
