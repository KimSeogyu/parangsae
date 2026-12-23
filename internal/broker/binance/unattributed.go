package binance

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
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
	if err != nil {
		return execution.OrderReport{}, err
	}
	if q.ExcludeBrokerOrderIDs[rep.BrokerOrderID] {
		return execution.OrderReport{}, execution.ErrOrderNotFound
	}
	return rep, nil
}
