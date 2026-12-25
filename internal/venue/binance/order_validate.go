package binance

import (
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func rejectOrder(code, msg string) error {
	return &execution.VenueRejectError{Code: code, Message: msg, Base: execution.ErrOrderRejected}
}

func rejectCancel(code, msg string) error {
	return &execution.VenueRejectError{Code: code, Message: msg, Base: execution.ErrCancelRejected}
}

func validateSubmitOrderReq(req execution.SubmitOrderReq, marketType spec.MarketType, reg *spec.Registry, nowUs int64) error {
	if req.ClientOrderID == "" {
		return rejectOrder("missing_client_order_id", "client_order_id is required")
	}
	if err := req.InstrumentID.Validate(); err != nil {
		return rejectOrder("invalid_instrument", err.Error())
	}
	if req.InstrumentID.VenueID != spec.VenueIDBinance || req.InstrumentID.MarketType != marketType {
		return rejectOrder("invalid_market_type", fmt.Sprintf("instrument %s does not match market %s", req.InstrumentID, marketType))
	}
	if !req.Side.Valid() || !req.OrderType.Valid() || !req.TIF.Valid() {
		return rejectOrder("invalid_order_enum", "invalid side, order_type, or tif")
	}
	if req.Qty.Sign() <= 0 {
		return rejectOrder("invalid_qty", "order qty must be positive")
	}
	if err := validateOrderPriceAndTIF(req, marketType); err != nil {
		return err
	}
	return validateOrderAgainstRegistry(req, reg, nowUs)
}

func validateOrderPriceAndTIF(req execution.SubmitOrderReq, marketType spec.MarketType) error {
	if marketType == spec.MarketSpot && req.ReduceOnly && req.Side == spec.SideBuy {
		return rejectOrder("spot_reduce_only_buy", "spot does not support reduceOnly buy")
	}
	if !isBinanceAllowedTIF(req.TIF) {
		return rejectOrder("unsupported_tif", fmt.Sprintf("unsupported binance tif %q", req.TIF))
	}
	if req.OrderType == spec.OrderLimit && req.LimitPrice.Sign() <= 0 {
		return rejectOrder("invalid_limit_price", "limit order requires positive limit_price")
	}
	if req.OrderType == spec.OrderStopLimit && (req.LimitPrice.Sign() <= 0 || req.StopPrice.Sign() <= 0) {
		return rejectOrder("invalid_stop_limit_price", "stop_limit order requires positive limit_price and stop_price")
	}
	return nil
}

func validateOrderAgainstRegistry(req execution.SubmitOrderReq, reg *spec.Registry, nowUs int64) error {
	if reg == nil {
		return nil
	}
	listing, err := reg.ListingAt(req.InstrumentID, "", nowUs)
	if err != nil {
		return rejectOrder("unknown_listing", err.Error())
	}
	if req.Qty.Cmp(listing.LotStep) < 0 {
		return rejectOrder("below_lot_step", fmt.Sprintf("qty %s < lot_step %s", req.Qty, listing.LotStep))
	}
	return nil
}

func isBinanceAllowedTIF(tif spec.TimeInForce) bool {
	return slices.Contains([]spec.TimeInForce{spec.TIFGTC, spec.TIFIOC, spec.TIFFOK, spec.TIFPostOnly}, tif)
}

func validateCancelOrderReq(req execution.CancelOrderReq, marketType spec.MarketType) error {
	if err := req.InstrumentID.Validate(); err != nil {
		return rejectCancel("invalid_instrument", err.Error())
	}
	if req.InstrumentID.VenueID != spec.VenueIDBinance || req.InstrumentID.MarketType != marketType {
		return rejectCancel("invalid_market_type", fmt.Sprintf("instrument %s does not match market %s", req.InstrumentID, marketType))
	}
	if req.ClientOrderID == "" && req.VenueOrderID == "" {
		return rejectCancel("missing_order_id", "client_order_id or venue_order_id required")
	}
	return nil
}

func validateQueryOrderReq(req execution.QueryOrderReq, marketType spec.MarketType) error {
	if err := req.InstrumentID.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	if req.InstrumentID.VenueID != spec.VenueIDBinance || req.InstrumentID.MarketType != marketType {
		return fmt.Errorf("%w: instrument %s does not match market %s", ErrInvalidConfig, req.InstrumentID, marketType)
	}
	if req.ClientOrderID == "" && req.VenueOrderID == "" {
		return fmt.Errorf("%w: client_order_id or venue_order_id required", ErrInvalidConfig)
	}
	return nil
}
