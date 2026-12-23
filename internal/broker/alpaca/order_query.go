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
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const maxDecimalPlaces = 8

type averagePrice struct {
	ticks int64
}

func (p *averagePrice) UnmarshalJSON(raw []byte) error {
	s := decimalText(raw)
	if s == "" {
		*p = averagePrice{}
		return nil
	}
	if whole, frac, _ := strings.Cut(s, "."); len(frac) > maxDecimalPlaces {
		if strings.Trim(frac[maxDecimalPlaces:], "0123456789") != "" {
			return fixed.ErrInvalidText
		}
		s = whole + "." + frac[:maxDecimalPlaces]
	}
	ticks, err := fixed.ParseDecimal(s)
	if err != nil {
		return err
	}
	*p = averagePrice{ticks: ticks}
	return nil
}

func workingOrderState(filledTicks int64) execution.OrderState {
	if filledTicks > 0 {
		return execution.StatePartiallyFilled
	}
	return execution.StateAcked
}

func mapAlpacaOrderState(ao alpacaOrderResponse, isSubmit bool) (execution.OrderState, error) {
	filledTicks := ao.FilledQty.ticks
	switch strings.ToLower(strings.TrimSpace(ao.Status)) {
	case "new", "accepted", "pending_new", "accepted_for_bidding", "held":
		return execution.StateAcked, nil
	case "done_for_day", "stopped", "suspended":
		return workingOrderState(filledTicks), nil
	case "calculated":
		if filledTicks > 0 && filledTicks == ao.Qty.ticks {
			return execution.StateFilled, nil
		}
		return workingOrderState(filledTicks), nil
	case "partially_filled":
		return execution.StatePartiallyFilled, nil
	case "filled":
		return execution.StateFilled, nil
	case "pending_cancel", "pending_replace":
		return execution.StatePendingCancel, nil
	case "canceled", "replaced":
		if isSubmit && filledTicks == 0 {
			return execution.StateExpired, nil
		}
		return execution.StateCanceled, nil
	case "expired":
		return execution.StateExpired, nil
	case "rejected":
		return execution.StateRejected, nil
	default:
		return 0, fmt.Errorf("%w: unrecognized Alpaca order status %q", execution.ErrPayloadInvalid, ao.Status)
	}
}

func parseAlpacaOrderTime(raw string) timeline.UtcMicros {
	s := strings.TrimSpace(raw)
	if s == "" {
		return timeline.UtcMicros(time.Now().UTC().UnixMicro())
	}
	ts, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return timeline.UtcMicros(time.Now().UTC().UnixMicro())
	}
	return timeline.UtcMicros(ts.UTC().UnixMicro())
}

func orderReportFromAlpaca(ao alpacaOrderResponse, fallbackCID string, isSubmit bool) (execution.OrderReport, error) {
	filledQty, err := fixed.NewQty(ao.FilledQty.ticks)
	if err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: filled_qty: %w", execution.ErrPayloadInvalid, err)
	}
	avgPx, err := fixed.NewPrice(ao.FilledAvgPrice.ticks)
	if err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: filled_avg_price: %w", execution.ErrPayloadInvalid, err)
	}
	state, err := mapAlpacaOrderState(ao, isSubmit)
	if err != nil {
		return execution.OrderReport{}, err
	}
	var cumNotional fixed.Notional
	if filledQty.Ticks() > 0 && avgPx.Ticks() > 0 {
		cumNotional, err = fixed.CalcNotional(avgPx, filledQty)
		if err != nil {
			return execution.OrderReport{}, err
		}
	}
	cid := strings.TrimSpace(ao.ClientOrderID)
	if cid == "" {
		cid = fallbackCID
	}
	tsRaw := ao.SubmittedAt
	if tsRaw == "" {
		tsRaw = ao.CreatedAt
	}
	return execution.OrderReport{
		ClientOrderID:   cid,
		BrokerOrderID:   strings.TrimSpace(ao.ID),
		State:           state,
		FilledQty:       filledQty,
		AvgFillPrice:    avgPx,
		CumFillNotional: cumNotional,
		Timestamp:       parseAlpacaOrderTime(tsRaw),
	}, nil
}

func (c *Client) lookupOrder(ctx context.Context, op, rawURL string) (alpacaOrderResponse, error) {
	res, err := c.doGet(ctx, rawURL)
	if err != nil {
		if isTransientFailure(err) {
			return alpacaOrderResponse{}, fmt.Errorf("%w: %w", execution.ErrStatusUnavailable, err)
		}
		return alpacaOrderResponse{}, err
	}
	if res.statusCode == http.StatusNotFound {
		return alpacaOrderResponse{}, execution.ErrOrderNotFound
	}
	if res.statusCode != http.StatusOK {
		apiErr := c.apiError(op, res.statusCode, res.body)
		if isTransientStatus(res.statusCode) {
			return alpacaOrderResponse{}, fmt.Errorf("%w: %w", execution.ErrStatusUnavailable, apiErr)
		}
		return alpacaOrderResponse{}, apiErr
	}
	var out alpacaOrderResponse
	if err := json.Unmarshal(res.body, &out); err != nil {
		return alpacaOrderResponse{}, fmt.Errorf("%w: %w", execution.ErrPayloadInvalid, err)
	}
	return out, nil
}

func (c *Client) lookupOrderByClientID(ctx context.Context, clientOrderID string) (alpacaOrderResponse, error) {
	u := c.cfg.BaseURL + "/v2/orders:by_client_order_id?client_order_id=" + url.QueryEscape(clientOrderID)
	return c.lookupOrder(ctx, "query_order_by_client_id", u)
}

func (c *Client) lookupOrderByID(ctx context.Context, brokerOrderID string) (alpacaOrderResponse, error) {
	u := c.cfg.BaseURL + "/v2/orders/" + url.PathEscape(brokerOrderID)
	return c.lookupOrder(ctx, "query_order", u)
}

func (c *Client) QueryOrder(ctx context.Context, req execution.QueryOrderRequest) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cid := strings.TrimSpace(req.ClientOrderID)
	if cid == "" {
		return execution.OrderReport{}, execution.ErrEmptyClientOrderID
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	var (
		ao  alpacaOrderResponse
		err error
	)
	if bid := strings.TrimSpace(req.BrokerOrderID); bid != "" {
		ao, err = c.lookupOrderByID(ctx, bid)
	} else {
		ao, err = c.lookupOrderByClientID(ctx, cid)
	}
	if err != nil {
		return execution.OrderReport{}, err
	}
	return orderReportFromAlpaca(ao, cid, false)
}
