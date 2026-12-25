package binance

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type wireOrder struct {
	Symbol        string `json:"symbol"`
	OrderID       int64  `json:"orderId"`
	ClientOrderID string `json:"clientOrderId"`
	Price         string `json:"price"`
	OrigQty       string `json:"origQty"`
	ExecutedQty   string `json:"executedQty"`
	CummulativeQ  string `json:"cummulativeQuoteQty"`
	CumQuote      string `json:"cumQuote"`
	AvgPrice      string `json:"avgPrice"`
	Status        string `json:"status"`
	TimeInForce   string `json:"timeInForce"`
	Type          string `json:"type"`
	Side          string `json:"side"`
	Time          int64  `json:"time"`
	UpdateTime    int64  `json:"updateTime"`
	TransactTime  int64  `json:"transactTime"`
}

func buildSubmitParams(req execution.SubmitOrderReq, marketType spec.MarketType) (url.Values, error) {
	q := url.Values{}
	q.Set("symbol", req.InstrumentID.NativeSymbol)
	q.Set("side", mapSideToWire(req.Side))
	q.Set("newClientOrderId", req.ClientOrderID)
	q.Set("quantity", fixed.FormatInt128(req.Qty))
	if err := applyOrderTypeParams(q, req, marketType); err != nil {
		return nil, err
	}
	if marketType == spec.MarketPerp && req.ReduceOnly {
		q.Set("reduceOnly", "true")
	}
	return q, nil
}

func applyOrderTypeParams(q url.Values, req execution.SubmitOrderReq, marketType spec.MarketType) error {
	switch req.OrderType {
	case spec.OrderMarket:
		q.Set("type", "MARKET")
	case spec.OrderLimit:
		q.Set("price", fixed.FormatInt128(req.LimitPrice))
		applyLimitTIFParams(q, req.TIF, marketType)
	case spec.OrderStopLimit:
		q.Set("price", fixed.FormatInt128(req.LimitPrice))
		q.Set("stopPrice", fixed.FormatInt128(req.StopPrice))
		q.Set("timeInForce", mapTIFToWire(req.TIF, marketType))
		if marketType == spec.MarketSpot {
			q.Set("type", "STOP_LOSS_LIMIT")
		} else {
			q.Set("type", "STOP")
		}
	default:
		return rejectOrder("unsupported_order_type", fmt.Sprintf("unsupported order type %q", req.OrderType))
	}
	return nil
}

func applyLimitTIFParams(q url.Values, tif spec.TimeInForce, marketType spec.MarketType) {
	if tif == spec.TIFPostOnly && marketType == spec.MarketSpot {
		q.Set("type", "LIMIT_MAKER")
		return
	}
	q.Set("type", "LIMIT")
	q.Set("timeInForce", mapTIFToWire(tif, marketType))
}

func mapSideToWire(s spec.Side) string {
	if s == spec.SideSell {
		return "SELL"
	}
	return "BUY"
}

func mapTIFToWire(tif spec.TimeInForce, marketType spec.MarketType) string {
	switch tif {
	case spec.TIFIOC:
		return "IOC"
	case spec.TIFFOK:
		return "FOK"
	case spec.TIFPostOnly:
		if marketType == spec.MarketPerp {
			return "GTX"
		}
		return "GTC"
	default:
		return "GTC"
	}
}

func mapWireSide(raw string) spec.Side {
	if strings.EqualFold(raw, "SELL") {
		return spec.SideSell
	}
	return spec.SideBuy
}

func mapWireOrderType(raw string) spec.OrderType {
	switch strings.ToUpper(raw) {
	case "MARKET":
		return spec.OrderMarket
	case "STOP_LOSS_LIMIT", "STOP", "TAKE_PROFIT_LIMIT", "TAKE_PROFIT":
		return spec.OrderStopLimit
	default:
		return spec.OrderLimit
	}
}

func mapWireOrderState(status string) spec.OrderState {
	switch strings.ToUpper(status) {
	case "NEW":
		return spec.StateAcked
	case "PARTIALLY_FILLED":
		return spec.StatePartialFill
	case "FILLED":
		return spec.StateFilled
	case "CANCELED", "EXPIRED", "EXPIRED_IN_MATCH":
		return spec.StateCanceled
	case "PENDING_CANCEL":
		return spec.StateCancelPending
	case "REJECTED":
		return spec.StateRejected
	default:
		return spec.StateUnknownSubmit
	}
}

func parseBinanceDecimal(raw string) (fixed.Int128, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return fixed.Int128{}, nil
	}
	return fixed.ParseQuantize(s, fixed.Int128{}, fixed.RoundTrunc)
}

func wireOrderToReport(w wireOrder, marketType spec.MarketType) (execution.OrderStatusReport, error) {
	qty, err := parseBinanceDecimal(w.OrigQty)
	if err != nil {
		return execution.OrderStatusReport{}, err
	}
	filledQty, err := parseBinanceDecimal(w.ExecutedQty)
	if err != nil {
		return execution.OrderStatusReport{}, err
	}
	limitPx, err := parseBinanceDecimal(w.Price)
	if err != nil {
		return execution.OrderStatusReport{}, err
	}
	avgPx, err := computeWireAvgFillPrice(w, filledQty)
	if err != nil {
		return execution.OrderStatusReport{}, err
	}
	var venueID string
	if w.OrderID > 0 {
		venueID = strconv.FormatInt(w.OrderID, 10)
	}
	updatedUs := w.UpdateTime * 1000
	if updatedUs <= 0 {
		updatedUs = w.TransactTime * 1000
	}
	return execution.OrderStatusReport{
		ClientOrderID: w.ClientOrderID,
		VenueOrderID:  venueID,
		InstrumentID:  spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: marketType, NativeSymbol: w.Symbol},
		Side:          mapWireSide(w.Side),
		OrderType:     mapWireOrderType(w.Type),
		State:         mapWireOrderState(w.Status),
		Qty:           qty,
		LimitPrice:    limitPx,
		FilledQty:     filledQty,
		AvgFillPrice:  avgPx,
		CreatedAtUs:   w.Time * 1000,
		UpdatedAtUs:   updatedUs,
	}, nil
}

func computeWireAvgFillPrice(w wireOrder, filledQty fixed.Int128) (fixed.Int128, error) {
	if w.AvgPrice != "" {
		px, err := parseBinanceDecimal(w.AvgPrice)
		if err != nil {
			return fixed.Int128{}, err
		}
		if px.Sign() > 0 {
			return px, nil
		}
	}
	if filledQty.Sign() <= 0 {
		return fixed.Int128{}, nil
	}
	cumRaw := w.CummulativeQ
	if cumRaw == "" {
		cumRaw = w.CumQuote
	}
	cumQuote, err := parseBinanceDecimal(cumRaw)
	if err != nil || cumQuote.Sign() <= 0 {
		return fixed.Int128{}, err
	}
	return cumQuote.MulDivFloor(fixed.ScaleInt128, filledQty)
}

func mapHTTPError(op string, res httpResponse, rejectBase error, creds Credentials) error {
	if res.statusCode == http.StatusTooManyRequests || res.statusCode == 418 || res.statusCode >= http.StatusInternalServerError {
		return formatAPIError(op, res.statusCode, res.body, creds)
	}
	code, msg, hasErr := parseAPIError(res.body)
	cleanMsg := scrubText(msg, creds.APIKey, creds.APISecret)
	if hasErr && code == -2013 {
		return fmt.Errorf("%w: %s", execution.ErrOrderNotFound, cleanMsg)
	}
	if res.statusCode >= 400 && res.statusCode < 500 && rejectBase != nil {
		codeStr := strconv.Itoa(res.statusCode)
		if hasErr {
			codeStr = strconv.FormatInt(code, 10)
		}
		return &execution.VenueRejectError{Code: codeStr, Message: cleanMsg, Base: rejectBase}
	}
	return formatAPIError(op, res.statusCode, res.body, creds)
}
