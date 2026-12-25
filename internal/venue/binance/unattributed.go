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

const allOrdersPageLimit = 1000

type allOrdersPageReq struct {
	symbol      string
	fromUs      int64
	toUs        int64
	fromOrderID int64
}

func (c *Client) allOrdersEndpoint() string {
	if c.cfg.MarketType == spec.MarketPerp {
		return "/fapi/v1/allOrders"
	}
	return "/api/v3/allOrders"
}

func (c *Client) QueryUnattributedOrders(ctx context.Context, fromUs, toUs int64) ([]execution.OrderStatusReport, error) {
	if len(c.cfg.Universe) == 0 {
		return nil, nil
	}
	var out []execution.OrderStatusReport
	for _, id := range c.cfg.Universe {
		if id.VenueID != spec.VenueIDBinance || id.MarketType != c.cfg.MarketType {
			continue
		}
		reps, err := c.fetchAllOrdersForSymbol(ctx, id.NativeSymbol, fromUs, toUs)
		if err != nil {
			return nil, err
		}
		out = append(out, reps...)
	}
	return out, nil
}

func (c *Client) fetchAllOrdersForSymbol(ctx context.Context, symbol string, fromUs, toUs int64) ([]execution.OrderStatusReport, error) {
	var out []execution.OrderStatusReport
	var nextOrderID int64
	for {
		batch, err := c.fetchAllOrdersPage(ctx, allOrdersPageReq{
			symbol: symbol, fromUs: fromUs, toUs: toUs, fromOrderID: nextOrderID,
		})
		if err != nil {
			return nil, err
		}
		for _, w := range batch {
			if w.OrderID >= nextOrderID {
				nextOrderID = w.OrderID + 1
			}
			rep, err := wireOrderToReport(w, c.cfg.MarketType)
			if err != nil {
				return nil, err
			}
			out = append(out, rep)
		}
		if len(batch) < allOrdersPageLimit {
			break
		}
	}
	return out, nil
}

func (c *Client) fetchAllOrdersPage(ctx context.Context, req allOrdersPageReq) ([]wireOrder, error) {
	q := url.Values{}
	q.Set("symbol", req.symbol)
	q.Set("limit", strconv.Itoa(allOrdersPageLimit))
	if req.fromOrderID > 0 {
		q.Set("orderId", strconv.FormatInt(req.fromOrderID, 10))
	} else {
		if req.fromUs > 0 {
			q.Set("startTime", strconv.FormatInt(req.fromUs/1000, 10))
		}
		if req.toUs > 0 {
			q.Set("endTime", strconv.FormatInt(req.toUs/1000, 10))
		}
	}
	res, err := c.http.do(ctx, restRequest{method: http.MethodGet, path: c.allOrdersEndpoint(), query: q, signed: true})
	if err != nil {
		return nil, err
	}
	if res.statusCode != http.StatusOK {
		return nil, mapHTTPError("all_orders", res, nil, c.cfg.Creds)
	}
	var orders []wireOrder
	if err := json.Unmarshal(res.body, &orders); err != nil {
		return nil, err
	}
	return orders, nil
}
