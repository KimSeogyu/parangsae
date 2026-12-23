package alpaca

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

type alpacaOrderPayload struct {
	Symbol        string `json:"symbol"`
	Qty           string `json:"qty"`
	Side          string `json:"side"`
	Type          string `json:"type"`
	TimeInForce   string `json:"time_in_force"`
	ClientOrderID string `json:"client_order_id"`
	LimitPrice    string `json:"limit_price,omitempty"`
	StopPrice     string `json:"stop_price,omitempty"`
}

type alpacaOrderResponse struct {
	ID             string       `json:"id"`
	ClientOrderID  string       `json:"client_order_id"`
	Symbol         string       `json:"symbol"`
	Side           string       `json:"side"`
	Type           string       `json:"type"`
	TimeInForce    string       `json:"time_in_force"`
	Status         string       `json:"status"`
	Qty            decimalTicks `json:"qty"`
	FilledQty      decimalTicks `json:"filled_qty"`
	FilledAvgPrice decimalTicks `json:"filled_avg_price"`
	SubmittedAt    string       `json:"submitted_at"`
	CreatedAt      string       `json:"created_at"`
}

type orderPricing struct {
	ordType    string
	limitPrice string
	stopPrice  string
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
		return "buy", nil
	case ledger.SideSell:
		return "sell", nil
	default:
		return "", fmt.Errorf("%w: invalid side %d", execution.ErrInvalidOrder, side)
	}
}

func mapTIF(tif execution.TimeInForce) (string, error) {
	switch tif {
	case 0, execution.TIFDay:
		return "day", nil
	case execution.TIFGTC:
		return "gtc", nil
	case execution.TIFIOC:
		return "ioc", nil
	case execution.TIFFOK:
		return "fok", nil
	case execution.TIFMOO:
		return "opg", nil
	case execution.TIFMOC:
		return "cls", nil
	default:
		return "", fmt.Errorf("%w: unsupported time-in-force %d", execution.ErrInvalidOrder, tif)
	}
}

func mapOrderTypeAndPrices(req execution.OrderRequest) (orderPricing, error) {
	switch req.Type {
	case execution.OrderMarket:
		if !req.LimitPrice.IsZero() || !req.StopPrice.IsZero() {
			return orderPricing{}, fmt.Errorf("%w: market order must not set limit or stop price", execution.ErrInvalidOrder)
		}
		return orderPricing{ordType: "market"}, nil
	case execution.OrderLimit:
		if req.LimitPrice.Ticks() <= 0 || !req.StopPrice.IsZero() {
			return orderPricing{}, fmt.Errorf("%w: limit order requires positive limit price and no stop price", execution.ErrInvalidOrder)
		}
		return orderPricing{ordType: "limit", limitPrice: fixed.FormatDecimal(req.LimitPrice.Ticks())}, nil
	case execution.OrderStop:
		if req.StopPrice.Ticks() <= 0 || !req.LimitPrice.IsZero() {
			return orderPricing{}, fmt.Errorf("%w: stop order requires positive stop price and no limit price", execution.ErrInvalidOrder)
		}
		return orderPricing{ordType: "stop", stopPrice: fixed.FormatDecimal(req.StopPrice.Ticks())}, nil
	case execution.OrderStopLimit:
		if req.StopPrice.Ticks() <= 0 || req.LimitPrice.Ticks() <= 0 {
			return orderPricing{}, fmt.Errorf("%w: stop-limit order requires positive stop and limit prices", execution.ErrInvalidOrder)
		}
		return orderPricing{
			ordType:    "stop_limit",
			limitPrice: fixed.FormatDecimal(req.LimitPrice.Ticks()),
			stopPrice:  fixed.FormatDecimal(req.StopPrice.Ticks()),
		}, nil
	default:
		return orderPricing{}, fmt.Errorf("%w: unsupported order type %d", execution.ErrInvalidOrder, req.Type)
	}
}

func buildOrderPayload(req execution.OrderRequest) (alpacaOrderPayload, error) {
	if err := validateSymbol(req.Symbol); err != nil {
		return alpacaOrderPayload{}, err
	}
	if req.Market != 0 && req.Market != instrument.MarketUS {
		return alpacaOrderPayload{}, fmt.Errorf("%w: unsupported Alpaca market %d", execution.ErrInvalidOrder, req.Market)
	}
	if req.Qty.Ticks() <= 0 {
		return alpacaOrderPayload{}, fmt.Errorf("%w: non-positive qty %d", execution.ErrInvalidOrder, req.Qty.Ticks())
	}
	sideStr, err := mapSide(req.Side)
	if err != nil {
		return alpacaOrderPayload{}, err
	}
	tifStr, err := mapTIF(req.TIF)
	if err != nil {
		return alpacaOrderPayload{}, err
	}
	pricing, err := mapOrderTypeAndPrices(req)
	if err != nil {
		return alpacaOrderPayload{}, err
	}
	return alpacaOrderPayload{
		Symbol:        req.Symbol,
		Qty:           fixed.FormatDecimal(req.Qty.Ticks()),
		Side:          sideStr,
		Type:          pricing.ordType,
		TimeInForce:   tifStr,
		ClientOrderID: strings.TrimSpace(req.ClientOrderID),
		LimitPrice:    pricing.limitPrice,
		StopPrice:     pricing.stopPrice,
	}, nil
}

func ValidateOrderConstraints(req execution.OrderRequest) error {
	_, err := buildOrderPayload(req)
	return err
}

func (*Client) ValidateOrder(req execution.OrderRequest) error {
	return ValidateOrderConstraints(req)
}

func (c *Client) SubmitOrder(ctx context.Context, req execution.OrderRequest) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(req.ClientOrderID) == "" {
		return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrOrderNotSent, execution.ErrEmptyClientOrderID)
	}
	payload, err := buildOrderPayload(req)
	if err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrOrderNotSent, err)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	httpReq, err := c.prepareWrite(ctx, http.MethodPost, c.cfg.BaseURL+"/v2/orders", payload)
	if err != nil {
		return execution.OrderReport{}, err
	}
	res, err := c.sendWrite(httpReq)
	if err != nil {
		return execution.OrderReport{}, err
	}
	if res.statusCode < 200 || res.statusCode >= 300 {
		return c.handleSubmitHTTPError(req.ClientOrderID, res)
	}
	var out alpacaOrderResponse
	if err := json.Unmarshal(res.body, &out); err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: decode submit response: %w", execution.ErrPayloadInvalid, err)
	}
	rep, err := orderReportFromAlpaca(out, req.ClientOrderID, true)
	if err != nil {
		return execution.OrderReport{}, err
	}
	if rep.State == execution.StateRejected {
		return rep, fmt.Errorf("%w: broker status %s", execution.ErrOrderRejected, out.Status)
	}
	return rep, nil
}

func (c *Client) handleSubmitHTTPError(cid string, res httpResult) (execution.OrderReport, error) {
	apiErr := c.apiError("submit_order", res.statusCode, res.body)
	if isDuplicateClientOrderError(res.statusCode, res.body) {
		return execution.OrderReport{
			ClientOrderID: cid,
			State:         execution.StateRejected,
			RejectReason:  c.scrub("duplicate client_order_id"),
		}, fmt.Errorf("%w: %w: %w", execution.ErrOrderRejected, execution.ErrDuplicateOrder, apiErr)
	}
	if isDefinitiveRejectStatus(res.statusCode) {
		_, msg := extractAPIError(res.body)
		return execution.OrderReport{
			ClientOrderID: cid,
			State:         execution.StateRejected,
			RejectReason:  c.scrub(msg),
		}, fmt.Errorf("%w: %w", execution.ErrOrderRejected, apiErr)
	}
	return execution.OrderReport{}, apiErr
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
		ao, err := c.lookupOrderByClientID(ctx, cid)
		if err != nil {
			return execution.OrderReport{}, err
		}
		brokerID = strings.TrimSpace(ao.ID)
	}
	if brokerID == "" {
		return execution.OrderReport{}, fmt.Errorf("%w: empty broker order id", execution.ErrInvalidOrder)
	}
	httpReq, err := c.prepareWrite(ctx, http.MethodDelete, c.cfg.BaseURL+"/v2/orders/"+url.PathEscape(brokerID), nil)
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
	return c.QueryOrder(ctx, execution.QueryOrderRequest{ClientOrderID: cid, BrokerOrderID: brokerID})
}
