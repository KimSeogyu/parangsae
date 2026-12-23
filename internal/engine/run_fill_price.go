package engine

import (
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type fillPriceOutcome struct {
	fillPrice    fixed.Price
	uptickBasePx fixed.Price
	rejectReason string
	requeue      bool
}

type execOrderCtx struct {
	capKey       barCapKey
	fillPrice    fixed.Price
	uptickBasePx fixed.Price
	execQty      fixed.Qty
	longQtyTicks int64
	opensShort   bool
	partialFill  bool
}

func (rs *runState) priceAndExecuteOrder(dt timeline.DecisionTime, po pendingOrder, bar pit.MarketBar, capKey barCapKey) (pendingOrder, bool, error) {
	effSlipBps, err := rs.calcEffectiveSlippage(bar)
	if err != nil {
		return pendingOrder{}, false, err
	}
	outcome, err := computeOrderFillPrice(&po, bar, effSlipBps)
	if err != nil {
		return pendingOrder{}, false, err
	}
	if outcome.rejectReason != "" {
		if outcome.requeue {
			updated, keep := rs.requeueOrRejectGTC(dt, bar.Date, po, outcome.rejectReason)
			return updated, keep, nil
		}
		rs.rejectOrder(dt, bar.Date, po.req, outcome.rejectReason)
		return pendingOrder{}, false, nil
	}
	return rs.executeOrderAtPrice(dt, po, bar, execOrderCtx{
		capKey:       capKey,
		fillPrice:    outcome.fillPrice,
		uptickBasePx: outcome.uptickBasePx,
	})
}

func computeOrderFillPrice(po *pendingOrder, bar pit.MarketBar, effSlipBps fixed.Bps) (fillPriceOutcome, error) {
	switch po.req.Type {
	case execution.OrderLimit:
		return computeLimitFill(*po, bar, effSlipBps)
	case execution.OrderStop:
		return computeStopFill(*po, bar, effSlipBps)
	case execution.OrderStopLimit:
		return computeStopLimitFill(po, bar, effSlipBps)
	default:
		return computeMarketFill(*po, bar, effSlipBps)
	}
}

func computeLimitFill(po pendingOrder, bar pit.MarketBar, effSlipBps fixed.Bps) (fillPriceOutcome, error) {
	if isKRXMarket(bar.Market) && !instrument.IsOnKRXTickGrid(po.req.LimitPrice, bar.Market, bar.Date) {
		return fillPriceOutcome{rejectReason: "limit_price_off_tick_grid"}, nil
	}
	isBuy := po.req.Side == ledger.SideBuy
	var reachable bool
	if isBuy {
		reachable = bar.RawLow.Ticks() <= po.req.LimitPrice.Ticks()
	} else {
		reachable = bar.RawHigh.Ticks() >= po.req.LimitPrice.Ticks()
	}
	if !reachable {
		return fillPriceOutcome{rejectReason: "limit_not_reached", requeue: true}, nil
	}
	var rawBase fixed.Price
	if isBuy {
		rawBase = minPrice(bar.RawOpen, po.req.LimitPrice)
	} else {
		rawBase = maxPrice(bar.RawOpen, po.req.LimitPrice)
	}
	slipped, err := fixed.ApplySlippage(rawBase, effSlipBps, isBuy)
	if err != nil {
		return fillPriceOutcome{}, err
	}
	fillPx := maxPrice(slipped, po.req.LimitPrice)
	if isBuy {
		fillPx = minPrice(slipped, po.req.LimitPrice)
	}
	return fillPriceOutcome{fillPrice: fillPx, uptickBasePx: rawBase}, nil
}

func computeStopFill(po pendingOrder, bar pit.MarketBar, effSlipBps fixed.Bps) (fillPriceOutcome, error) {
	if isKRXMarket(bar.Market) && !instrument.IsOnKRXTickGrid(po.req.StopPrice, bar.Market, bar.Date) {
		return fillPriceOutcome{rejectReason: "stop_price_off_tick_grid"}, nil
	}
	isBuy := po.req.Side == ledger.SideBuy
	var triggered bool
	var rawBase fixed.Price
	if isBuy {
		triggered = bar.RawHigh.Ticks() >= po.req.StopPrice.Ticks()
		rawBase = maxPrice(bar.RawOpen, po.req.StopPrice)
	} else {
		triggered = bar.RawLow.Ticks() <= po.req.StopPrice.Ticks()
		rawBase = minPrice(bar.RawOpen, po.req.StopPrice)
	}
	if !triggered {
		return fillPriceOutcome{rejectReason: "stop_not_triggered", requeue: true}, nil
	}
	fillPx, err := fixed.ApplySlippage(rawBase, effSlipBps, isBuy)
	if err != nil {
		return fillPriceOutcome{}, err
	}
	return fillPriceOutcome{fillPrice: fillPx, uptickBasePx: rawBase}, nil
}

func evalStopLimitTrigger(po *pendingOrder, bar pit.MarketBar) (rawBase fixed.Price, fillable bool) {
	isBuy := po.req.Side == ledger.SideBuy
	if po.stopTriggered {
		if isBuy {
			return minPrice(bar.RawOpen, po.req.LimitPrice), bar.RawLow.Ticks() <= po.req.LimitPrice.Ticks()
		}
		return maxPrice(bar.RawOpen, po.req.LimitPrice), bar.RawHigh.Ticks() >= po.req.LimitPrice.Ticks()
	}
	if isBuy && bar.RawHigh.Ticks() >= po.req.StopPrice.Ticks() {
		po.stopTriggered = true
		rawBase = maxPrice(bar.RawOpen, po.req.StopPrice)
		return rawBase, rawBase.Ticks() <= po.req.LimitPrice.Ticks()
	}
	if !isBuy && bar.RawLow.Ticks() <= po.req.StopPrice.Ticks() {
		po.stopTriggered = true
		rawBase = minPrice(bar.RawOpen, po.req.StopPrice)
		return rawBase, rawBase.Ticks() >= po.req.LimitPrice.Ticks()
	}
	return fixed.Price{}, false
}

func computeStopLimitFill(po *pendingOrder, bar pit.MarketBar, effSlipBps fixed.Bps) (fillPriceOutcome, error) {
	if reason := checkOrderTickGrid(*po, bar); reason != "" {
		return fillPriceOutcome{rejectReason: reason}, nil
	}
	rawBase, fillable := evalStopLimitTrigger(po, bar)
	if !fillable {
		return fillPriceOutcome{rejectReason: "stop_limit_not_filled", requeue: true}, nil
	}
	isBuy := po.req.Side == ledger.SideBuy
	slipped, err := fixed.ApplySlippage(rawBase, effSlipBps, isBuy)
	if err != nil {
		return fillPriceOutcome{}, err
	}
	fillPx := maxPrice(slipped, po.req.LimitPrice)
	if isBuy {
		fillPx = minPrice(slipped, po.req.LimitPrice)
	}
	return fillPriceOutcome{fillPrice: fillPx, uptickBasePx: rawBase}, nil
}

func computeMarketFill(po pendingOrder, bar pit.MarketBar, effSlipBps fixed.Bps) (fillPriceOutcome, error) {
	basePx := bar.RawOpen
	if po.req.TIF == execution.TIFMOC {
		basePx = bar.RawClose
	}
	fillPx, err := fixed.ApplySlippage(basePx, effSlipBps, po.req.Side == ledger.SideBuy)
	if err != nil {
		return fillPriceOutcome{}, err
	}
	return fillPriceOutcome{fillPrice: fillPx, uptickBasePx: basePx}, nil
}
