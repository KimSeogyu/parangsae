package engine

import (
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type splitOrderCtx struct {
	act              ledger.CorpAction
	latestBars       map[string]pit.MarketBar
	led              *ledger.Ledger
	preLongQtyTicks  int64
	preShortQtyTicks int64
	dt               timeline.DecisionTime
	rejected         *[]RejectedOrder
}

func (sc splitOrderCtx) reject(po pendingOrder, reason string) {
	*sc.rejected = append(*sc.rejected, RejectedOrder{
		DecisionTime:  sc.dt,
		Date:          sc.act.Date,
		ClientOrderID: po.req.ClientOrderID,
		Symbol:        po.req.Symbol,
		Side:          po.req.Side,
		Reason:        reason,
	})
}

func (sc splitOrderCtx) effectiveMarket(po pendingOrder) instrument.Market {
	if po.req.Market != 0 {
		return po.req.Market
	}
	if lb, ok := sc.latestBars[po.req.Symbol]; ok {
		return lb.Market
	}
	return 0
}

func (sc splitOrderCtx) calcNewQtyTicks(po pendingOrder, effMarket instrument.Market) (int64, error) {
	origQtyTicks := po.req.Qty.Ticks()
	newQtyTicks, err := fixed.MulDivTrunc(origQtyTicks, sc.act.Num, sc.act.Den)
	if err != nil {
		return 0, err
	}
	if isKRXMarket(effMarket) {
		return (newQtyTicks / fixed.Scale) * fixed.Scale, nil
	}
	if sc.led == nil {
		return newQtyTicks, nil
	}
	return sc.clampSplitQtyToPosition(po, origQtyTicks, newQtyTicks), nil
}

func (sc splitOrderCtx) clampSplitQtyToPosition(po pendingOrder, origQtyTicks, newQtyTicks int64) int64 {
	if po.req.Side == ledger.SideSell {
		pos := sc.led.Positions[sc.act.Symbol]
		if pos == nil || pos.Qty.IsZero() || newQtyTicks <= pos.Qty.Ticks() {
			return newQtyTicks
		}
		if po.req.ReduceOnly && origQtyTicks <= sc.preLongQtyTicks {
			return pos.Qty.Ticks()
		}
		if origQtyTicks == sc.preLongQtyTicks && newQtyTicks-pos.Qty.Ticks() < fixed.Scale {
			return pos.Qty.Ticks()
		}
		return newQtyTicks
	}
	if po.req.Side == ledger.SideBuy && po.req.ReduceOnly {
		sp := sc.led.ShortPositions[sc.act.Symbol]
		if sp != nil && !sp.Qty.IsZero() && newQtyTicks > sp.Qty.Ticks() && origQtyTicks <= sc.preShortQtyTicks {
			return sp.Qty.Ticks()
		}
	}
	return newQtyTicks
}

func (sc splitOrderCtx) scalePrice(px fixed.Price, roundUp bool, effMarket instrument.Market) (fixed.Price, bool, error) {
	var scaledTicks int64
	var err error
	if roundUp {
		scaledTicks, err = fixed.MulDivCeil(px.Ticks(), sc.act.Den, sc.act.Num)
	} else {
		scaledTicks, err = fixed.MulDivFloor(px.Ticks(), sc.act.Den, sc.act.Num)
	}
	if err != nil {
		return fixed.Price{}, false, err
	}
	if scaledTicks <= 0 {
		return fixed.Price{}, true, nil
	}
	scaled, pErr := fixed.NewPrice(scaledTicks)
	if pErr != nil || (isKRXMarket(effMarket) && !instrument.IsOnKRXTickGrid(scaled, effMarket, sc.act.Date)) {
		return fixed.Price{}, true, nil
	}
	return scaled, false, nil
}

func clampSplitStopLimit(po *pendingOrder, origStop, origLimit fixed.Price) {
	if po.req.Type != execution.OrderStopLimit || po.stopTriggered || po.req.LimitPrice.IsZero() || po.req.StopPrice.IsZero() {
		return
	}
	isBuy := po.req.Side == ledger.SideBuy
	if isBuy && origStop.Ticks() <= origLimit.Ticks() && po.req.StopPrice.Ticks() > po.req.LimitPrice.Ticks() {
		po.req.StopPrice = po.req.LimitPrice
	} else if !isBuy && origStop.Ticks() >= origLimit.Ticks() && po.req.StopPrice.Ticks() < po.req.LimitPrice.Ticks() {
		po.req.StopPrice = po.req.LimitPrice
	}
}

func (sc splitOrderCtx) adjustOrderPrices(po *pendingOrder, effMarket instrument.Market) (bool, error) {
	isBuy := po.req.Side == ledger.SideBuy
	if !po.req.LimitPrice.IsZero() {
		scaledLimit, cancel, err := sc.scalePrice(po.req.LimitPrice, !isBuy, effMarket)
		if err != nil {
			return false, err
		}
		if cancel {
			return true, nil
		}
		po.req.LimitPrice = scaledLimit
	}
	if !po.stopTriggered && !po.req.StopPrice.IsZero() {
		scaledStop, cancel, err := sc.scalePrice(po.req.StopPrice, isBuy, effMarket)
		if err != nil {
			return false, err
		}
		if cancel {
			return true, nil
		}
		po.req.StopPrice = scaledStop
	}
	return false, nil
}

func (sc splitOrderCtx) adjustOrder(po pendingOrder) (pendingOrder, bool, error) {
	effMarket := sc.effectiveMarket(po)
	newQtyTicks, err := sc.calcNewQtyTicks(po, effMarket)
	if err != nil {
		return pendingOrder{}, false, err
	}
	if newQtyTicks <= 0 {
		sc.reject(po, "canceled_corp_split_zero_qty")
		return pendingOrder{}, false, nil
	}
	newQty, err := fixed.NewQty(newQtyTicks)
	if err != nil {
		return pendingOrder{}, false, err
	}
	origLimit, origStop := po.req.LimitPrice, po.req.StopPrice
	po.req.Qty = newQty
	canceled, err := sc.adjustOrderPrices(&po, effMarket)
	if err != nil {
		return pendingOrder{}, false, err
	}
	if canceled {
		sc.reject(po, "canceled_corp_split_off_tick")
		return pendingOrder{}, false, nil
	}
	clampSplitStopLimit(&po, origStop, origLimit)
	return po, true, nil
}

func adjustQueuedOrdersForSplit(queued []pendingOrder, sc splitOrderCtx) ([]pendingOrder, error) {
	kept := queued[:0]
	for _, po := range queued {
		if po.req.Symbol != sc.act.Symbol {
			kept = append(kept, po)
			continue
		}
		adj, keep, err := sc.adjustOrder(po)
		if err != nil {
			return nil, err
		}
		if keep {
			kept = append(kept, adj)
		}
	}
	for i := len(kept); i < len(queued); i++ {
		queued[i] = pendingOrder{}
	}
	return kept, nil
}
