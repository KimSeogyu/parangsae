package binance

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type binanceOrderFill struct {
	Price           string `json:"price"`
	Qty             string `json:"qty"`
	Commission      string `json:"commission"`
	CommissionAsset string `json:"commissionAsset"`
}

type binanceOrderResponse struct {
	Symbol              string             `json:"symbol"`
	OrderID             int64              `json:"orderId"`
	ClientOrderID       string             `json:"clientOrderId"`
	OrigClientOrderID   string             `json:"origClientOrderId"`
	TransactTime        int64              `json:"transactTime"`
	UpdateTime          int64              `json:"updateTime"`
	Time                int64              `json:"time"`
	Price               string             `json:"price"`
	OrigQty             string             `json:"origQty"`
	ExecutedQty         string             `json:"executedQty"`
	CummulativeQuoteQty string             `json:"cummulativeQuoteQty"`
	CumQuote            string             `json:"cumQuote"`
	AvgPrice            string             `json:"avgPrice"`
	Status              string             `json:"status"`
	TimeInForce         string             `json:"timeInForce"`
	Type                string             `json:"type"`
	Side                string             `json:"side"`
	StopPrice           string             `json:"stopPrice"`
	ReduceOnly          bool               `json:"reduceOnly"`
	Fills               []binanceOrderFill `json:"fills"`
}

type binanceOrderTypeSpec struct {
	typeStr   string
	tifStr    string
	needLimit bool
	needStop  bool
}

func mapBinanceSide(side ledger.Side) (string, error) {
	switch side {
	case ledger.SideBuy:
		return "BUY", nil
	case ledger.SideSell:
		return "SELL", nil
	default:
		return "", fmt.Errorf("%w: invalid order side %d", execution.ErrInvalidOrder, side)
	}
}

func parseBinanceSide(raw string) ledger.Side {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "BUY":
		return ledger.SideBuy
	case "SELL":
		return ledger.SideSell
	default:
		return 0
	}
}

func mapBinanceTIF(tif execution.TimeInForce) (string, error) {
	switch tif {
	case 0, execution.TIFDay, execution.TIFGTC:
		return "GTC", nil
	case execution.TIFIOC:
		return "IOC", nil
	case execution.TIFFOK:
		return "FOK", nil
	default:
		return "", fmt.Errorf("%w: unsupported time-in-force %d", execution.ErrInvalidOrder, tif)
	}
}

func mapBinanceOrderType(venue Venue, ot execution.OrderType) (binanceOrderTypeSpec, error) {
	switch ot {
	case execution.OrderMarket:
		return binanceOrderTypeSpec{typeStr: "MARKET"}, nil
	case execution.OrderLimit:
		return binanceOrderTypeSpec{typeStr: "LIMIT", needLimit: true}, nil
	case execution.OrderStop:
		if venue == VenuePerp {
			return binanceOrderTypeSpec{typeStr: "STOP_MARKET", needStop: true}, nil
		}
		return binanceOrderTypeSpec{typeStr: "STOP_LOSS", needStop: true}, nil
	case execution.OrderStopLimit:
		if venue == VenuePerp {
			return binanceOrderTypeSpec{typeStr: "STOP", needLimit: true, needStop: true}, nil
		}
		return binanceOrderTypeSpec{typeStr: "STOP_LOSS_LIMIT", needLimit: true, needStop: true}, nil
	default:
		return binanceOrderTypeSpec{}, fmt.Errorf("%w: unsupported order type %d", execution.ErrInvalidOrder, ot)
	}
}

func buildOrderParams(venue Venue, req execution.OrderRequest) (url.Values, error) {
	if err := validateOrderTerms(venue, req); err != nil {
		return nil, err
	}
	sideStr, err := mapBinanceSide(req.Side)
	if err != nil {
		return nil, err
	}
	spec, err := mapBinanceOrderType(venue, req.Type)
	if err != nil {
		return nil, err
	}
	spec.tifStr, err = mapBinanceTIF(req.TIF)
	if err != nil {
		return nil, err
	}
	v := url.Values{}
	v.Set("symbol", req.Symbol)
	v.Set("side", sideStr)
	v.Set("type", spec.typeStr)
	v.Set("quantity", fixed.FormatDecimal(req.Qty.Ticks()))
	v.Set("newClientOrderId", req.ClientOrderID)
	applyOrderOptionalParams(v, venue, req, spec)
	return v, nil
}

func applyOrderOptionalParams(v url.Values, venue Venue, req execution.OrderRequest, spec binanceOrderTypeSpec) {
	if spec.needLimit {
		v.Set("price", fixed.FormatDecimal(req.LimitPrice.Ticks()))
		v.Set("timeInForce", spec.tifStr)
	} else if venue == VenuePerp && req.Type == execution.OrderStop && (req.TIF == execution.TIFIOC || req.TIF == execution.TIFFOK || req.TIF == execution.TIFGTC) {
		v.Set("timeInForce", spec.tifStr)
	}
	if spec.needStop {
		v.Set("stopPrice", fixed.FormatDecimal(req.StopPrice.Ticks()))
	}
	if req.ReduceOnly && venue == VenuePerp {
		v.Set("reduceOnly", "true")
	}
	if venue == VenueSpot {
		v.Set("newOrderRespType", "FULL")
		return
	}
	v.Set("newOrderRespType", "RESULT")
}

func mapBinanceOrderStatus(raw string) (execution.OrderState, error) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "NEW":
		return execution.StateAcked, nil
	case "PARTIALLY_FILLED":
		return execution.StatePartiallyFilled, nil
	case "FILLED":
		return execution.StateFilled, nil
	case "CANCELED":
		return execution.StateCanceled, nil
	case "PENDING_CANCEL":
		return execution.StatePendingCancel, nil
	case "REJECTED":
		return execution.StateRejected, nil
	case "EXPIRED", "EXPIRED_IN_MATCH":
		return execution.StateExpired, nil
	default:
		return 0, fmt.Errorf("%w: unknown binance order status %q", execution.ErrPayloadInvalid, raw)
	}
}

func resolveRespClientOrderID(fallbackCID string, out binanceOrderResponse) string {
	if cid := strings.TrimSpace(out.OrigClientOrderID); cid != "" {
		return cid
	}
	if cid := strings.TrimSpace(out.ClientOrderID); cid != "" {
		return cid
	}
	return fallbackCID
}

func resolveRespTimestamp(out binanceOrderResponse) timeline.UtcMicros {
	for _, ms := range []int64{out.UpdateTime, out.TransactTime, out.Time} {
		if ms > 0 {
			return timeline.UtcMicros(ms * 1000)
		}
	}
	return timeline.UtcMicros(time.Now().UTC().UnixMicro())
}

func toOrderReport(fallbackCID, fallbackSym string, out binanceOrderResponse) (execution.OrderReport, error) {
	state, err := mapBinanceOrderStatus(out.Status)
	if err != nil {
		return execution.OrderReport{}, err
	}
	filledTicks, err := parseBinanceDecimal(out.ExecutedQty)
	if err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: executedQty %q: %w", execution.ErrPayloadInvalid, out.ExecutedQty, err)
	}
	filledQty, err := fixed.NewQty(filledTicks)
	if err != nil {
		return execution.OrderReport{}, err
	}
	fm, err := resolveFillMetrics(out, filledQty)
	if err != nil {
		return execution.OrderReport{}, err
	}
	sym := strings.TrimSpace(out.Symbol)
	if sym == "" {
		sym = fallbackSym
	}
	ordID := ""
	if out.OrderID > 0 {
		ordID = strconv.FormatInt(out.OrderID, 10)
	}
	return execution.OrderReport{
		ClientOrderID:   resolveRespClientOrderID(fallbackCID, out),
		BrokerOrgNo:     sym,
		BrokerOrderID:   ordID,
		State:           state,
		FilledQty:       filledQty,
		AvgFillPrice:    fm.avgPrice,
		CumFillNotional: fm.cumNotional,
		Fee:             fm.fee,
		Timestamp:       resolveRespTimestamp(out),
	}, nil
}
