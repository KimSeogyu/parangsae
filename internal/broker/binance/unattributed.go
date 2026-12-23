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

const (
	unattributedSkewBeforeUs int64 = 10 * 1_000_000
	unattributedSkewAfterUs  int64 = 60 * 1_000_000
)

func (c *Client) QueryUnattributedOrder(ctx context.Context, q execution.UnattributedOrderQuery) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cid := strings.TrimSpace(q.ClientOrderID)
	if cid == "" {
		return execution.OrderReport{}, execution.ErrEmptyClientOrderID
	}
	if err := validateBinanceSymbol(q.Symbol); err != nil {
		return execution.OrderReport{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	params := url.Values{}
	params.Set("symbol", q.Symbol)
	params.Set("origClientOrderId", cid)
	rep, err := c.fetchOrderByParams(ctx, cid, q.Symbol, params)
	if err == nil {
		if q.ExcludeBrokerOrderIDs != nil && q.ExcludeBrokerOrderIDs[rep.BrokerOrderID] {
			return execution.OrderReport{}, execution.ErrOrderNotFound
		}
		return rep, nil
	}
	if !errors.Is(err, execution.ErrOrderNotFound) {
		return execution.OrderReport{}, err
	}
	return c.fallbackUnattributedAllOrders(ctx, q)
}

func (c *Client) fallbackUnattributedAllOrders(ctx context.Context, q execution.UnattributedOrderQuery) (execution.OrderReport, error) {
	params := url.Values{}
	params.Set("symbol", q.Symbol)
	params.Set("limit", "50")
	res, err := c.getSigned(ctx, c.allOrdersPath(), params)
	if err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrStatusUnavailable, err)
	}
	if res.statusCode != http.StatusOK {
		return c.handleQueryHTTPError("all_orders", res)
	}
	var rows []binanceOrderResponse
	if err := json.Unmarshal(res.body, &rows); err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: decode allOrders: %w", execution.ErrPayloadInvalid, err)
	}
	return selectUnattributedCandidate(q, rows)
}

func selectUnattributedCandidate(q execution.UnattributedOrderQuery, rows []binanceOrderResponse) (execution.OrderReport, error) {
	var matches []binanceOrderResponse
	for _, r := range rows {
		matched, err := matchesUnattributedRow(q, r)
		if err != nil {
			return execution.OrderReport{}, err
		}
		if matched {
			matches = append(matches, r)
		}
	}
	switch len(matches) {
	case 0:
		return execution.OrderReport{}, execution.ErrOrderNotFound
	case 1:
		return toOrderReport(q.ClientOrderID, q.Symbol, matches[0])
	default:
		return execution.OrderReport{}, fmt.Errorf("%w: %d matching unattributed orders", execution.ErrAmbiguousOrder, len(matches))
	}
}

func matchesUnattributedRow(q execution.UnattributedOrderQuery, r binanceOrderResponse) (bool, error) {
	idStr := strconv.FormatInt(r.OrderID, 10)
	if q.ExcludeBrokerOrderIDs != nil && q.ExcludeBrokerOrderIDs[idStr] {
		return false, nil
	}
	if strings.TrimSpace(r.Symbol) != q.Symbol || parseBinanceSide(r.Side) != q.Side {
		return false, nil
	}
	qtyTicks, err := parseBinanceDecimal(r.OrigQty)
	if err != nil {
		return false, fmt.Errorf("%w: origQty %q: %w", execution.ErrPayloadInvalid, r.OrigQty, err)
	}
	if qtyTicks != q.OrderQty.Ticks() {
		return false, nil
	}
	if q.SentAtMicros <= 0 {
		return true, nil
	}
	ordUs := resolveRespTimestamp(r)
	if ordUs <= 0 {
		return false, nil
	}
	inWin := int64(ordUs) >= int64(q.SentAtMicros)-unattributedSkewBeforeUs && int64(ordUs) <= int64(q.SentAtMicros)+unattributedSkewAfterUs
	return inWin, nil
}
