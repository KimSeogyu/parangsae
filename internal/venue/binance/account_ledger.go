package binance

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

const (
	incomePageLimit      = 1000
	forceOrdersPageLimit = 100
)

type wireIncome struct {
	Symbol     string          `json:"symbol"`
	IncomeType string          `json:"incomeType"`
	Income     string          `json:"income"`
	Asset      string          `json:"asset"`
	Time       int64           `json:"time"`
	TranID     json.RawMessage `json:"tranId"`
}

type wireForceOrder struct {
	OrderID     int64  `json:"orderId"`
	Symbol      string `json:"symbol"`
	Status      string `json:"status"`
	ExecutedQty string `json:"executedQty"`
	AvgPrice    string `json:"avgPrice"`
	UpdateTime  int64  `json:"updateTime"`
}

type ledgerCashFlowPayload struct {
	SleeveID string       `json:"sleeve_id"`
	Asset    spec.AssetID `json:"asset"`
	Delta    fixed.Int128 `json:"delta"`
}

type ledgerInsurancePayload struct {
	SleeveID string       `json:"sleeve_id"`
	Asset    spec.AssetID `json:"asset"`
	Amount   fixed.Int128 `json:"amount"`
}

type ledgerLiquidationPayload struct {
	FeeAsset string       `json:"fee_asset"`
	Qty      fixed.Int128 `json:"qty"`
	Price    fixed.Int128 `json:"price"`
	Fee      fixed.Int128 `json:"fee"`
}

func (c *Client) QueryDowntimeLedgerEvents(ctx context.Context, fromUs, toUs int64) ([]execution.DowntimeLedgerEvent, error) {
	if c.cfg.MarketType != spec.MarketPerp {
		return nil, nil
	}
	incomes, err := c.fetchPerpIncomeEvents(ctx, fromUs, toUs)
	if err != nil {
		return nil, err
	}
	forces, err := c.fetchPerpForceOrderEvents(ctx, fromUs, toUs)
	if err != nil {
		return nil, err
	}
	out := append(incomes, forces...)
	slices.SortFunc(out, func(a, b execution.DowntimeLedgerEvent) int {
		return cmp.Or(cmp.Compare(a.AvailUs, b.AvailUs), cmp.Compare(a.VenueEventID, b.VenueEventID))
	})
	return out, nil
}

func (c *Client) fetchPerpIncomeEvents(ctx context.Context, fromUs, toUs int64) ([]execution.DowntimeLedgerEvent, error) {
	startMs := max(int64(0), fromUs/1000)
	endMs := toUs / 1000
	var out []execution.DowntimeLedgerEvent
	for {
		batch, err := c.fetchIncomePage(ctx, startMs, endMs)
		if err != nil {
			return nil, err
		}
		var maxTimeMs int64
		for _, item := range batch {
			if item.Time > maxTimeMs {
				maxTimeMs = item.Time
			}
			if ev, ok, err := convertWireIncome(item); err != nil {
				return nil, err
			} else if ok {
				out = append(out, ev)
			}
		}
		if len(batch) < incomePageLimit || maxTimeMs <= startMs {
			break
		}
		startMs = maxTimeMs + 1
	}
	return out, nil
}

func (c *Client) fetchIncomePage(ctx context.Context, startMs, endMs int64) ([]wireIncome, error) {
	q := url.Values{}
	q.Set("limit", strconv.Itoa(incomePageLimit))
	if startMs > 0 {
		q.Set("startTime", strconv.FormatInt(startMs, 10))
	}
	if endMs > 0 {
		q.Set("endTime", strconv.FormatInt(endMs, 10))
	}
	res, err := c.http.do(ctx, restRequest{method: http.MethodGet, path: "/fapi/v1/income", query: q, signed: true})
	if err != nil {
		return nil, err
	}
	if res.statusCode != http.StatusOK {
		return nil, mapHTTPError("perp_income", res, nil, c.cfg.Creds)
	}
	var list []wireIncome
	if err := json.Unmarshal(res.body, &list); err != nil {
		return nil, err
	}
	return list, nil
}

func formatTranID(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if unq, err := strconv.Unquote(s); err == nil {
		return unq
	}
	return s
}

func convertWireIncome(item wireIncome) (execution.DowntimeLedgerEvent, bool, error) {
	amt, err := parseBinanceDecimal(item.Income)
	if err != nil {
		return execution.DowntimeLedgerEvent{}, false, err
	}
	evID := fmt.Sprintf("binance:income:%s:%d", formatTranID(item.TranID), item.Time)
	asset := spec.AssetID(item.Asset)
	id := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: item.Symbol}
	switch item.IncomeType {
	case "FUNDING_FEE":
		return execution.DowntimeLedgerEvent{
			VenueEventID: evID, EventKind: "funding", InstrumentID: id, Asset: asset, Amount: amt, AvailUs: item.Time * 1000,
		}, true, nil
	case "INSURANCE_CLEAR":
		absAmt, _ := amt.Abs()
		raw, _ := json.Marshal(ledgerInsurancePayload{Asset: asset, Amount: absAmt})
		return execution.DowntimeLedgerEvent{
			VenueEventID: evID, EventKind: "insurance_clearance", InstrumentID: id, Asset: asset, Amount: absAmt, AvailUs: item.Time * 1000, PayloadJSON: raw,
		}, true, nil
	case "TRANSFER":
		raw, _ := json.Marshal(ledgerCashFlowPayload{Asset: asset, Delta: amt})
		return execution.DowntimeLedgerEvent{
			VenueEventID: evID, EventKind: "external_cashflow", Asset: asset, Amount: amt, AvailUs: item.Time * 1000, PayloadJSON: raw,
		}, true, nil
	default:
		return execution.DowntimeLedgerEvent{}, false, nil
	}
}

func (c *Client) fetchPerpForceOrderEvents(ctx context.Context, fromUs, toUs int64) ([]execution.DowntimeLedgerEvent, error) {
	q := url.Values{}
	q.Set("limit", strconv.Itoa(forceOrdersPageLimit))
	if fromUs > 0 {
		q.Set("startTime", strconv.FormatInt(fromUs/1000, 10))
	}
	if toUs > 0 {
		q.Set("endTime", strconv.FormatInt(toUs/1000, 10))
	}
	res, err := c.http.do(ctx, restRequest{method: http.MethodGet, path: "/fapi/v1/forceOrders", query: q, signed: true})
	if err != nil {
		return nil, err
	}
	if res.statusCode != http.StatusOK {
		return nil, mapHTTPError("force_orders", res, nil, c.cfg.Creds)
	}
	var orders []wireForceOrder
	if err := json.Unmarshal(res.body, &orders); err != nil {
		return nil, err
	}
	return convertForceOrders(orders)
}

func convertForceOrders(orders []wireForceOrder) ([]execution.DowntimeLedgerEvent, error) {
	var out []execution.DowntimeLedgerEvent
	for _, fo := range orders {
		qty, err := parseBinanceDecimal(fo.ExecutedQty)
		if err != nil {
			return nil, err
		}
		if qty.Sign() <= 0 {
			continue
		}
		px, err := parseBinanceDecimal(fo.AvgPrice)
		if err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(ledgerLiquidationPayload{Qty: qty, Price: px})
		out = append(out, execution.DowntimeLedgerEvent{
			VenueEventID: fmt.Sprintf("binance:force:%d", fo.OrderID),
			EventKind:    "liquidation_or_adl",
			InstrumentID: spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: fo.Symbol},
			AvailUs:      fo.UpdateTime * 1000,
			PayloadJSON:  raw,
		})
	}
	return out, nil
}
