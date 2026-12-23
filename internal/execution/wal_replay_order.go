package execution

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func (g *GuardedExecutor) applyOrderReplayQtys(e *OrderEntry, rec WALRecord) error {
	if rec.OrderQtyTicks > 0 {
		q, err := fixed.NewQty(rec.OrderQtyTicks)
		if err != nil {
			return err
		}
		e.OrderQty = q
		if e.IntentID != "" && g.intentApproved[e.IntentID] == 0 {
			g.intentApproved[e.IntentID] = rec.OrderQtyTicks
		}
	}
	if e.OrderQty.Ticks() > 0 && rec.FillQtyTicks > e.OrderQty.Ticks() {
		return fmt.Errorf("%w: fill_qty_ticks %d exceeds order_qty_ticks %d on %s", ErrCorruptWAL, rec.FillQtyTicks, e.OrderQty.Ticks(), rec.ClientOrderID)
	}
	if rec.FillQtyTicks > e.FilledQty.Ticks() {
		fq, err := fixed.NewQty(rec.FillQtyTicks)
		if err != nil {
			return err
		}
		e.FilledQty = fq
	}
	return validateReplayFillStateQty(e, rec)
}

func validateReplayFillStateQty(e *OrderEntry, rec WALRecord) error {
	if e.OrderQty.Ticks() > 0 && e.FilledQty.Ticks() > e.OrderQty.Ticks() {
		return fmt.Errorf("%w: filled_qty %d exceeds order_qty %d on %s", ErrCorruptWAL, e.FilledQty.Ticks(), e.OrderQty.Ticks(), rec.ClientOrderID)
	}
	if rec.State == StatePartiallyFilled {
		if e.FilledQty.Ticks() <= 0 || (e.OrderQty.Ticks() > 0 && e.FilledQty.Ticks() >= e.OrderQty.Ticks()) {
			return fmt.Errorf("%w: invalid PartiallyFilled qty %d/%d on %s", ErrCorruptWAL, e.FilledQty.Ticks(), e.OrderQty.Ticks(), rec.ClientOrderID)
		}
	}
	if rec.State == StateFilled && (e.OrderQty.Ticks() <= 0 || e.FilledQty.Ticks() != e.OrderQty.Ticks()) {
		return fmt.Errorf("%w: invalid Filled qty %d/%d on %s", ErrCorruptWAL, e.FilledQty.Ticks(), e.OrderQty.Ticks(), rec.ClientOrderID)
	}
	return nil
}

func applyOrderReplayPrices(e *OrderEntry, rec WALRecord) error {
	if err := applyReplayFillPrices(e, rec); err != nil {
		return err
	}
	if err := setPriceIfPositive(&e.LimitPrice, rec.LimitPriceTicks); err != nil {
		return err
	}
	if err := setPriceIfPositive(&e.StopPrice, rec.StopPriceTicks); err != nil {
		return err
	}
	if err := setPriceIfPositive(&e.ExpectedPrice, rec.ExpectedPriceTicks); err != nil {
		return err
	}
	if rec.ExpectedCostTicks > 0 {
		ec, err := fixed.NewNotional(rec.ExpectedCostTicks)
		if err != nil {
			return err
		}
		e.ExpectedCost = ec
	}
	return nil
}

func applyReplayFillPrices(e *OrderEntry, rec WALRecord) error {
	if rec.AvgFillPriceTicks > 0 {
		if err := setPriceIfPositive(&e.AvgFillPrice, rec.AvgFillPriceTicks); err != nil {
			return err
		}
	} else if rec.Kind != "PRE_SUBMIT" && rec.PriceTicks > 0 && rec.FillQtyTicks > 0 {
		if err := setPriceIfPositive(&e.AvgFillPrice, rec.PriceTicks); err != nil {
			return err
		}
	}
	return applyReplayFillNotional(e, rec)
}

func applyReplayFillNotional(e *OrderEntry, rec WALRecord) error {
	if rec.FillNotionalTicks > 0 {
		fn, err := fixed.NewNotional(rec.FillNotionalTicks)
		if err != nil {
			return err
		}
		if fn.Ticks() >= e.FilledNotional.Ticks() {
			e.FilledNotional = fn
		}
		return nil
	}
	if e.FilledNotional.Ticks() == 0 && e.FilledQty.Ticks() > 0 && e.AvgFillPrice.Ticks() > 0 {
		if fn, err := fixed.CalcNotional(e.AvgFillPrice, e.FilledQty); err == nil {
			e.FilledNotional = fn
		}
	}
	return nil
}

func setPriceIfPositive(dst *fixed.Price, ticks int64) error {
	if ticks <= 0 {
		return nil
	}
	p, err := fixed.NewPrice(ticks)
	if err != nil {
		return err
	}
	*dst = p
	return nil
}

func applyOrderReplayFlags(e *OrderEntry, rec WALRecord) error {
	if rec.Kind == "PRE_SUBMIT" {
		if err := setPriceIfPositive(&e.RefPrice, rec.PriceTicks); err != nil {
			return err
		}
		if rec.TimestampUs > 0 {
			e.SentAtMicros = rec.TimestampUs
		}
		e.Sent = true
	} else if rec.Sent {
		e.Sent = true
	}
	if rec.Acked || rec.State == StateAcked {
		e.Acked = true
	}
	if rec.Kind == "CANCEL_REQ" {
		e.CancelReq = true
	}
	if rec.BrokerOrgNo != "" {
		e.BrokerOrgNo = rec.BrokerOrgNo
	}
	if rec.BrokerOrderID != "" {
		e.BrokerOrderID = rec.BrokerOrderID
	}
	return nil
}

func resetEntryOnReplayRetry(e *OrderEntry) {
	e.FilledQty = fixed.Qty{}
	e.FilledNotional = fixed.Notional{}
	e.AvgFillPrice = fixed.Price{}
	e.Sent = false
	e.Acked = false
	e.CancelReq = false
	e.BrokerOrgNo = ""
	e.BrokerOrderID = ""
	e.SentAtMicros = 0
}
