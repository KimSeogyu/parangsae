package main

import (
	"context"
	"errors"
	"fmt"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/timeline"
)

func (r *liveRunner) syncWorkingOrders(ctx context.Context, todayDate timeline.Date) error {
	deltas, syncErr := r.guard.SyncWorkingOrders(ctx, todayDate)
	var applyErr error
	for _, d := range deltas {
		if err := r.applyFillDelta(todayDate, d); err != nil && applyErr == nil {
			applyErr = err
		}
	}
	if applyErr != nil {
		return applyErr
	}
	return syncErr
}

func buildCancelFillDelta(prevEntry execution.OrderEntry, rep execution.OrderReport, afterEntry execution.OrderEntry, hasAfter bool) (execution.FillDelta, bool, error) {
	cumFilled := rep.FilledQty
	if hasAfter && afterEntry.FilledQty.Ticks() > cumFilled.Ticks() {
		cumFilled = afterEntry.FilledQty
	}
	if cumFilled.Ticks() <= prevEntry.FilledQty.Ticks() {
		return execution.FillDelta{}, false, nil
	}
	deltaTicks, err := fixed.CheckedSub(cumFilled.Ticks(), prevEntry.FilledQty.Ticks())
	if err != nil {
		return execution.FillDelta{}, false, err
	}
	deltaQty, err := fixed.NewQty(deltaTicks)
	if err != nil {
		return execution.FillDelta{}, false, err
	}
	cumNotional := rep.CumFillNotional
	if hasAfter && afterEntry.FilledNotional.Ticks() > cumNotional.Ticks() {
		cumNotional = afterEntry.FilledNotional
	}
	if cumNotional.Ticks() == 0 && rep.AvgFillPrice.Ticks() > 0 {
		if cn, cnErr := fixed.CalcNotional(rep.AvgFillPrice, cumFilled); cnErr == nil {
			cumNotional = cn
		}
	}
	deltaNotional, slicePx, err := computeCancelSliceNotional(prevEntry, rep, cumNotional, deltaQty)
	if err != nil {
		return execution.FillDelta{}, false, err
	}
	curState := rep.State
	if hasAfter && afterEntry.State != 0 {
		curState = afterEntry.State
	}
	return execution.FillDelta{
		ClientOrderID: prevEntry.ClientOrderID, IntentID: prevEntry.IntentID, Symbol: prevEntry.Symbol,
		Market: prevEntry.Market, Side: prevEntry.Side, DeltaQty: deltaQty,
		DeltaNotional: deltaNotional, CumFilledQty: cumFilled, FillPrice: slicePx, State: curState,
	}, true, nil
}

func computeCancelSliceNotional(prevEntry execution.OrderEntry, rep execution.OrderReport, cumNotional fixed.Notional, deltaQty fixed.Qty) (fixed.Notional, fixed.Price, error) {
	if cumNotional.Ticks() <= prevEntry.FilledNotional.Ticks() {
		return fixed.Notional{}, rep.AvgFillPrice, nil
	}
	dnTicks, err := fixed.CheckedSub(cumNotional.Ticks(), prevEntry.FilledNotional.Ticks())
	if err != nil {
		return fixed.Notional{}, fixed.Price{}, err
	}
	deltaNotional, err := fixed.NewNotional(dnTicks)
	if err != nil {
		return fixed.Notional{}, fixed.Price{}, err
	}
	pxTicks, err := fixed.MulDivTrunc(deltaNotional.Ticks(), fixed.Scale, deltaQty.Ticks())
	if err != nil {
		return fixed.Notional{}, fixed.Price{}, err
	}
	slicePx, err := fixed.NewPrice(pxTicks)
	return deltaNotional, slicePx, err
}

func (r *liveRunner) cancelWorkingOrder(ctx context.Context, todayDate timeline.Date, clientOrderID string) error {
	prevEntry, ok := r.guard.Order(clientOrderID)
	if !ok {
		return fmt.Errorf("%w: %s", execution.ErrInvalidOrder, clientOrderID)
	}
	rep, cancelErr := r.guard.CancelOrder(ctx, clientOrderID)
	if errors.Is(cancelErr, execution.ErrCancelDenied) {
		if syncErr := r.syncWorkingOrders(ctx, todayDate); syncErr != nil {
			return syncErr
		}
		if afterSync, hasSync := r.guard.Order(clientOrderID); hasSync && afterSync.State.IsTerminal() {
			return nil
		}
		return cancelErr
	}
	afterEntry, hasAfter := r.guard.Order(clientOrderID)
	delta, hasDelta, err := buildCancelFillDelta(prevEntry, rep, afterEntry, hasAfter)
	if err != nil {
		return err
	}
	if hasDelta {
		if err := r.applyFillDelta(todayDate, delta); err != nil {
			return err
		}
	}
	return cancelErr
}
