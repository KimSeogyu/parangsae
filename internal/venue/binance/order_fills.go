package binance

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

const tradesPageLimit = 1000

type wireTrade struct {
	ID              int64  `json:"id"`
	OrderID         int64  `json:"orderId"`
	Price           string `json:"price"`
	Qty             string `json:"qty"`
	Commission      string `json:"commission"`
	CommissionAsset string `json:"commissionAsset"`
	Time            int64  `json:"time"`
}

func (c *Client) tradesEndpoint() string {
	if c.cfg.MarketType == spec.MarketPerp {
		return "/fapi/v1/userTrades"
	}
	return "/api/v3/myTrades"
}

func (c *Client) fetchOrderFills(ctx context.Context, symbol string, orderID int64) ([]execution.FillReport, error) {
	if orderID <= 0 {
		return nil, nil
	}
	batch, err := c.fetchTradesPage(ctx, symbol, orderID, 0)
	if err != nil {
		return nil, err
	}
	out := make([]execution.FillReport, 0, len(batch))
	lastID, err := appendMatchingFills(&out, batch, orderID)
	if err != nil {
		return nil, err
	}
	for len(batch) == tradesPageLimit {
		batch, err = c.fetchTradesPage(ctx, symbol, 0, lastID+1)
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		lastID, err = appendMatchingFills(&out, batch, orderID)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *Client) fetchTradesPage(ctx context.Context, symbol string, orderID, fromID int64) ([]wireTrade, error) {
	q := url.Values{}
	q.Set("symbol", symbol)
	q.Set("limit", strconv.Itoa(tradesPageLimit))
	if orderID > 0 {
		q.Set("orderId", strconv.FormatInt(orderID, 10))
	} else if fromID > 0 {
		q.Set("fromId", strconv.FormatInt(fromID, 10))
	}
	res, err := c.http.do(ctx, restRequest{method: http.MethodGet, path: c.tradesEndpoint(), query: q, signed: true})
	if err != nil {
		return nil, err
	}
	if res.statusCode != http.StatusOK {
		return nil, mapHTTPError("fetch_trades", res, nil, c.cfg.Creds)
	}
	var trades []wireTrade
	if err := json.Unmarshal(res.body, &trades); err != nil {
		return nil, err
	}
	return trades, nil
}

func appendMatchingFills(dst *[]execution.FillReport, batch []wireTrade, orderID int64) (int64, error) {
	var lastID int64
	for _, t := range batch {
		if t.ID > lastID {
			lastID = t.ID
		}
		if t.OrderID != orderID {
			continue
		}
		fr, err := wireTradeToFillReport(t)
		if err != nil {
			return 0, err
		}
		*dst = append(*dst, fr)
	}
	return lastID, nil
}

func wireTradeToFillReport(t wireTrade) (execution.FillReport, error) {
	qty, err := parseBinanceDecimal(t.Qty)
	if err != nil {
		return execution.FillReport{}, err
	}
	px, err := parseBinanceDecimal(t.Price)
	if err != nil {
		return execution.FillReport{}, err
	}
	fee, err := parseBinanceDecimal(t.Commission)
	if err != nil {
		return execution.FillReport{}, err
	}
	return execution.FillReport{
		VenueFillID:  strconv.FormatInt(t.ID, 10),
		Qty:          qty,
		Price:        px,
		Fee:          fee,
		FeeAsset:     spec.AssetID(t.CommissionAsset),
		ExecutedAtUs: t.Time * 1000,
	}, nil
}

func summarizeFillFees(fills []execution.FillReport) (fixed.Int128, spec.AssetID) {
	var totalFee fixed.Int128
	var asset spec.AssetID
	for _, f := range fills {
		if f.Fee.Sign() <= 0 {
			continue
		}
		if asset == "" {
			asset = f.FeeAsset
		}
		if f.FeeAsset == asset {
			totalFee, _ = totalFee.Add(f.Fee)
		}
	}
	return totalFee, asset
}
