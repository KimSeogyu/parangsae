package ibkr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

const liveOrdersRequestInterval = 5 * time.Second

type ibkrLiveOrdersReply struct {
	Orders   []ibkrLiveOrderRow `json:"orders"`
	Snapshot *bool              `json:"snapshot"`
}

func (c *Client) fetchLiveOrders(ctx context.Context) ([]ibkrLiveOrderRow, error) {
	reply, err := c.requestLiveOrders(ctx)
	if err != nil || len(reply.Orders) > 0 {
		return reply.Orders, err
	}
	if err := waitContext(ctx, liveOrdersRequestInterval); err != nil {
		return nil, fmt.Errorf("%w: %w", execution.ErrStatusUnavailable, err)
	}
	reply, err = c.requestLiveOrders(ctx)
	if err != nil {
		return nil, err
	}
	if len(reply.Orders) == 0 && reply.Snapshot != nil && !*reply.Snapshot {
		return nil, fmt.Errorf("%w: account orders not ready", execution.ErrStatusUnavailable)
	}
	return reply.Orders, nil
}

func waitContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *Client) requestLiveOrders(ctx context.Context) (ibkrLiveOrdersReply, error) {
	u := c.cfg.BaseURL + "/v1/api/iserver/account/orders"
	res, err := c.doGet(ctx, u)
	if err != nil {
		if isTransientFailure(err) {
			return ibkrLiveOrdersReply{}, fmt.Errorf("%w: %w", execution.ErrStatusUnavailable, err)
		}
		return ibkrLiveOrdersReply{}, err
	}
	if res.statusCode != http.StatusOK {
		apiErr := c.apiError("account_orders", res.statusCode, res.body)
		if isTransientStatus(res.statusCode) {
			return ibkrLiveOrdersReply{}, fmt.Errorf("%w: %w", execution.ErrStatusUnavailable, apiErr)
		}
		return ibkrLiveOrdersReply{}, apiErr
	}
	var reply ibkrLiveOrdersReply
	if err := json.Unmarshal(res.body, &reply); err != nil {
		return ibkrLiveOrdersReply{}, fmt.Errorf("%w: decode account orders: %w", execution.ErrPayloadInvalid, err)
	}
	if reply.Orders == nil {
		return ibkrLiveOrdersReply{}, fmt.Errorf("%w: account orders reply has no orders list", execution.ErrPayloadInvalid)
	}
	return reply, nil
}
