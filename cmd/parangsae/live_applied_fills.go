package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/timeline"
)

type liveAppliedFill struct {
	qtyTicks       int64
	notionalTicks  int64
	costSlackTicks int64
}

func (st *liveRuntimeState) addAppliedFill(clientOrderID string, add liveAppliedFill) error {
	if strings.TrimSpace(clientOrderID) == "" {
		return errors.New("live: applied fill requires a client order id")
	}
	if st.appliedFills == nil {
		st.appliedFills = make(map[string]liveAppliedFill)
	}
	cur := st.appliedFills[clientOrderID]
	qty, err := fixed.CheckedAdd(cur.qtyTicks, add.qtyTicks)
	if err != nil {
		return err
	}
	notional, err := fixed.CheckedAdd(cur.notionalTicks, add.notionalTicks)
	if err != nil {
		return err
	}
	slack, err := fixed.CheckedAdd(cur.costSlackTicks, add.costSlackTicks)
	if err != nil {
		return err
	}
	st.appliedFills[clientOrderID] = liveAppliedFill{qtyTicks: qty, notionalTicks: notional, costSlackTicks: slack}
	return nil
}

func (st *liveRuntimeState) wholeWonCostSlackTicks() (int64, error) {
	var total int64
	for _, af := range st.appliedFills {
		var err error
		total, err = fixed.CheckedAdd(total, af.costSlackTicks)
		if err != nil {
			return 0, err
		}
	}
	return total, nil
}

func walAppliedFills(wal *execution.WAL, guard *execution.GuardedExecutor) (map[string]liveAppliedFill, error) {
	out := make(map[string]liveAppliedFill)
	for _, e := range walOrderEntries(wal, guard) {
		if e.FilledQty.IsZero() {
			continue
		}
		if e.FilledNotional.Ticks() <= 0 {
			return nil, fmt.Errorf("live: WAL order %s has filled qty %d without a fill notional", e.ClientOrderID, e.FilledQty.Ticks())
		}
		out[e.ClientOrderID] = liveAppliedFill{qtyTicks: e.FilledQty.Ticks(), notionalTicks: e.FilledNotional.Ticks()}
	}
	return out, nil
}

func (r *liveRunner) reconcileWithBroker(ctx context.Context, cashToleranceTicks int64) error {
	slackTicks, err := r.state.wholeWonCostSlackTicks()
	if err != nil {
		return err
	}
	brokerView := r.led.Clone()
	viewCash, err := fixed.CheckedAdd(brokerView.Cash.Ticks(), slackTicks)
	if err != nil {
		return err
	}
	brokerView.Cash = fixed.NewCash(viewCash)
	return r.guard.Reconcile(ctx, brokerView, cashToleranceTicks)
}

func walFillGapDelta(e execution.OrderEntry, applied liveAppliedFill) (execution.FillDelta, bool, error) {
	gapQtyTicks, err := fixed.CheckedSub(e.FilledQty.Ticks(), applied.qtyTicks)
	if err != nil {
		return execution.FillDelta{}, false, err
	}
	if gapQtyTicks < 0 {
		return execution.FillDelta{}, false, fmt.Errorf("live: ledger snapshot applied %d qty ticks on %s but the WAL records only %d", applied.qtyTicks, e.ClientOrderID, e.FilledQty.Ticks())
	}
	if gapQtyTicks == 0 {
		return execution.FillDelta{}, false, nil
	}
	gapNotionalTicks, err := fixed.CheckedSub(e.FilledNotional.Ticks(), applied.notionalTicks)
	if err != nil {
		return execution.FillDelta{}, false, err
	}
	if gapNotionalTicks <= 0 {
		return execution.FillDelta{}, false, fmt.Errorf("live: WAL fill on %s is %d qty ticks ahead of the ledger snapshot without a positive notional gap", e.ClientOrderID, gapQtyTicks)
	}
	gapQty, err := fixed.NewQty(gapQtyTicks)
	if err != nil {
		return execution.FillDelta{}, false, err
	}
	gapNotional, err := fixed.NewNotional(gapNotionalTicks)
	if err != nil {
		return execution.FillDelta{}, false, err
	}
	pxTicks, err := fixed.MulDivTrunc(gapNotionalTicks, fixed.Scale, gapQtyTicks)
	if err != nil {
		return execution.FillDelta{}, false, err
	}
	px, err := fixed.NewPrice(pxTicks)
	if err != nil {
		return execution.FillDelta{}, false, err
	}
	return execution.FillDelta{
		ClientOrderID: e.ClientOrderID, IntentID: e.IntentID, Symbol: e.Symbol, Market: e.Market, Side: e.Side,
		DeltaQty: gapQty, DeltaNotional: gapNotional, CumFilledQty: e.FilledQty, FillPrice: px, State: e.State,
	}, true, nil
}

func (r *liveRunner) applyUnappliedWALFills(todayDate timeline.Date) error {
	entries := r.uniqueWALOrderEntries()
	inWAL := make(map[string]bool, len(entries))
	for _, e := range entries {
		inWAL[e.ClientOrderID] = true
		delta, hasGap, err := walFillGapDelta(e, r.state.appliedFills[e.ClientOrderID])
		if err != nil {
			return err
		}
		if !hasGap {
			continue
		}
		if err := r.applyFillDelta(todayDate, delta); err != nil {
			return err
		}
		r.logger.Info("re-applied WAL fill missing from ledger snapshot", "client_order_id", e.ClientOrderID, "qty_ticks", delta.DeltaQty.Ticks(), "notional_ticks", delta.DeltaNotional.Ticks())
	}
	for cid := range r.state.appliedFills {
		if !inWAL[cid] {
			return fmt.Errorf("live: ledger snapshot applied a fill for order %s that the WAL does not contain", cid)
		}
	}
	return nil
}
