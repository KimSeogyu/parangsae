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
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type ibkrLiveOrderRow struct {
	OrderID        json.RawMessage `json:"orderId"`
	OrderIDAlt     string          `json:"order_id"`
	COID           string          `json:"cOID"`
	OrderRef       string          `json:"order_ref"`
	Ticker         string          `json:"ticker"`
	Side           string          `json:"side"`
	Status         string          `json:"status"`
	OrderStatus    string          `json:"order_status"`
	TotalSize      decimalTicks    `json:"totalSize"`
	FilledQuantity decimalTicks    `json:"filledQuantity"`
	RemainingQty   decimalTicks    `json:"remainingQuantity"`
	AvgPrice       decimalTicks    `json:"avgPrice"`
	LastExecTime   string          `json:"lastExecutionTime_r"`
}

func (r ibkrLiveOrderRow) effectiveOrderID() string {
	if s := strings.Trim(strings.TrimSpace(string(r.OrderID)), `"`); s != "" && s != "null" {
		return s
	}
	return strings.TrimSpace(r.OrderIDAlt)
}

func (r ibkrLiveOrderRow) effectiveCID() string {
	if s := strings.TrimSpace(r.COID); s != "" {
		return s
	}
	return strings.TrimSpace(r.OrderRef)
}

func (r ibkrLiveOrderRow) effectiveStatus() string {
	if s := strings.TrimSpace(r.Status); s != "" {
		return s
	}
	return strings.TrimSpace(r.OrderStatus)
}

func mapIBKROrderState(status string, isSubmit bool, filledTicks int64) (execution.OrderState, error) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "presubmitted", "submitted", "pendingsubmit":
		if filledTicks > 0 {
			return execution.StatePartiallyFilled, nil
		}
		return execution.StateAcked, nil
	case "partiallyfilled", "partially_filled":
		return execution.StatePartiallyFilled, nil
	case "filled":
		return execution.StateFilled, nil
	case "pendingcancel":
		return execution.StatePendingCancel, nil
	case "cancelled", "canceled", "apicancelled", "done_for_day":
		return execution.StateCanceled, nil
	case "inactive":
		if isSubmit {
			return execution.StateRejected, nil
		}
		return execution.StateCanceled, nil
	case "rejected":
		if isSubmit {
			return execution.StateRejected, nil
		}
		return execution.StateCanceled, nil
	default:
		return 0, fmt.Errorf("%w: unrecognized IBKR order status %q", execution.ErrPayloadInvalid, status)
	}
}

func orderReportFromRow(row ibkrLiveOrderRow, fallbackCID string) (execution.OrderReport, error) {
	filledQty, err := fixed.NewQty(row.FilledQuantity.ticks)
	if err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: filledQuantity: %w", execution.ErrPayloadInvalid, err)
	}
	avgPx, err := fixed.NewPrice(row.AvgPrice.ticks)
	if err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: avgPrice: %w", execution.ErrPayloadInvalid, err)
	}
	state, err := mapIBKROrderState(row.effectiveStatus(), false, filledQty.Ticks())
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
	cid := row.effectiveCID()
	if cid == "" {
		cid = fallbackCID
	}
	return execution.OrderReport{
		ClientOrderID:   cid,
		BrokerOrderID:   row.effectiveOrderID(),
		State:           state,
		FilledQty:       filledQty,
		AvgFillPrice:    avgPx,
		CumFillNotional: cumNotional,
		Timestamp:       timeline.UtcMicros(time.Now().UTC().UnixMicro()),
	}, nil
}

func (c *Client) fetchLiveOrders(ctx context.Context) ([]ibkrLiveOrderRow, error) {
	u := c.cfg.BaseURL + "/v1/api/iserver/account/orders"
	res, err := c.doGet(ctx, u)
	if err != nil {
		if isTransientFailure(err) {
			return nil, fmt.Errorf("%w: %w", execution.ErrStatusUnavailable, err)
		}
		return nil, err
	}
	if res.statusCode != http.StatusOK {
		apiErr := c.apiError("account_orders", res.statusCode, res.body)
		if isTransientStatus(res.statusCode) {
			return nil, fmt.Errorf("%w: %w", execution.ErrStatusUnavailable, apiErr)
		}
		return nil, apiErr
	}
	var parsed struct {
		Orders []ibkrLiveOrderRow `json:"orders"`
	}
	if err := json.Unmarshal(res.body, &parsed); err != nil {
		return nil, fmt.Errorf("%w: decode account orders: %w", execution.ErrPayloadInvalid, err)
	}
	return parsed.Orders, nil
}

func (c *Client) fetchOrderStatusByID(ctx context.Context, brokerID string) (ibkrLiveOrderRow, error) {
	u := c.cfg.BaseURL + "/v1/api/iserver/account/order/status/" + url.PathEscape(brokerID)
	res, err := c.doGet(ctx, u)
	if err != nil {
		if isTransientFailure(err) {
			return ibkrLiveOrderRow{}, fmt.Errorf("%w: %w", execution.ErrStatusUnavailable, err)
		}
		return ibkrLiveOrderRow{}, err
	}
	if res.statusCode == http.StatusNotFound {
		return ibkrLiveOrderRow{}, execution.ErrOrderNotFound
	}
	if res.statusCode != http.StatusOK {
		apiErr := c.apiError("order_status", res.statusCode, res.body)
		if isTransientStatus(res.statusCode) {
			return ibkrLiveOrderRow{}, fmt.Errorf("%w: %w", execution.ErrStatusUnavailable, apiErr)
		}
		return ibkrLiveOrderRow{}, apiErr
	}
	var row ibkrLiveOrderRow
	if err := json.Unmarshal(res.body, &row); err != nil {
		return ibkrLiveOrderRow{}, fmt.Errorf("%w: decode order status: %w", execution.ErrPayloadInvalid, err)
	}
	return row, nil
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

	bid := strings.TrimSpace(req.BrokerOrderID)
	if bid != "" {
		row, err := c.fetchOrderStatusByID(ctx, bid)
		if err == nil {
			return orderReportFromRow(row, cid)
		}
		if !errors.Is(err, execution.ErrOrderNotFound) {
			return execution.OrderReport{}, err
		}
	}
	rows, err := c.fetchLiveOrders(ctx)
	if err != nil {
		return execution.OrderReport{}, err
	}
	for _, r := range rows {
		if bid != "" && r.effectiveOrderID() == bid {
			return orderReportFromRow(r, cid)
		}
		if r.effectiveCID() == cid {
			return orderReportFromRow(r, cid)
		}
	}
	return execution.OrderReport{}, execution.ErrOrderNotFound
}

func parseIBKRSide(raw string) (ledger.Side, error) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "BUY", "B":
		return ledger.SideBuy, nil
	case "SELL", "S":
		return ledger.SideSell, nil
	default:
		return 0, fmt.Errorf("%w: unknown IBKR side %q", execution.ErrPayloadInvalid, raw)
	}
}

func (c *Client) QueryUnattributedOrder(ctx context.Context, q execution.UnattributedOrderQuery) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cid := strings.TrimSpace(q.ClientOrderID)
	if cid == "" {
		return execution.OrderReport{}, execution.ErrEmptyClientOrderID
	}
	if strings.TrimSpace(q.Symbol) == "" || (q.Side != ledger.SideBuy && q.Side != ledger.SideSell) || q.OrderQty.Ticks() <= 0 {
		return execution.OrderReport{}, execution.ErrInvalidOrder
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	rows, err := c.fetchLiveOrders(ctx)
	if err != nil {
		return execution.OrderReport{}, err
	}
	matches := filterUnattributedRows(rows, q, cid)
	switch len(matches) {
	case 0:
		return execution.OrderReport{}, execution.ErrOrderNotFound
	case 1:
		return orderReportFromRow(matches[0], cid)
	default:
		return execution.OrderReport{}, fmt.Errorf("%w: %d matching unattributed IBKR orders", execution.ErrAmbiguousOrder, len(matches))
	}
}

func filterUnattributedRows(rows []ibkrLiveOrderRow, q execution.UnattributedOrderQuery, cid string) []ibkrLiveOrderRow {
	var matches []ibkrLiveOrderRow
	for _, r := range rows {
		oid := r.effectiveOrderID()
		if q.ExcludeBrokerOrderIDs != nil && q.ExcludeBrokerOrderIDs[oid] {
			continue
		}
		if r.effectiveCID() == cid {
			return []ibkrLiveOrderRow{r}
		}
		side, err := parseIBKRSide(r.Side)
		if err != nil || side != q.Side {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(r.Ticker), strings.TrimSpace(q.Symbol)) && r.TotalSize.ticks == q.OrderQty.Ticks() {
			matches = append(matches, r)
		}
	}
	return matches
}
