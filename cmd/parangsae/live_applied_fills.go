package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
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

func walLoggedLoss(wal *execution.WAL) (map[string]int64, error) {
	out := make(map[string]int64)
	for _, rec := range wal.Records() {
		if rec.Kind != "DAILY_LOSS" || rec.LossTicks == 0 {
			continue
		}
		total, err := fixed.CheckedAdd(out[rec.Date], rec.LossTicks)
		if err != nil {
			return nil, err
		}
		out[rec.Date] = total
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

var errFillNotBooked = errors.New("live: a broker-confirmed fill is missing from the ledger; new decisions and buys stay blocked until it can be booked, or until --ledger-state is recreated with --bootstrap-from-broker")

func (r *liveRunner) isFillUnbooked(e execution.OrderEntry) bool {
	return e.FilledQty.Ticks() > r.state.appliedFills[e.ClientOrderID].qtyTicks
}

func (r *liveRunner) hasUnbookedFill() bool {
	return slices.ContainsFunc(r.uniqueWALOrderEntries(), r.isFillUnbooked)
}

func (r *liveRunner) hasNoSymbolExposure(sym string) bool {
	if !livePosQty(r.led, sym).IsZero() || r.hasActiveSymbolOrder(sym) {
		return false
	}
	return !slices.ContainsFunc(r.uniqueWALOrderEntries(), func(e execution.OrderEntry) bool {
		return e.Symbol == sym && e.Side == ledger.SideBuy && r.isFillUnbooked(e)
	})
}

func (r *liveRunner) bookFillGap(todayDate timeline.Date, e execution.OrderEntry) (bool, error) {
	delta, hasGap, err := walFillGapDelta(e, r.state.appliedFills[e.ClientOrderID])
	if err != nil || !hasGap {
		return false, err
	}
	if err := r.applyFillDelta(todayDate, delta); err != nil {
		return false, err
	}
	r.logger.Info("booked WAL fill into the ledger", "client_order_id", e.ClientOrderID, "qty_ticks", delta.DeltaQty.Ticks(), "notional_ticks", delta.DeltaNotional.Ticks())
	return true, nil
}

func (r *liveRunner) bookMissingFills(todayDate timeline.Date) error {
	for {
		progressed := false
		var firstErr error
		for _, e := range r.uniqueWALOrderEntries() {
			booked, err := r.bookFillGap(todayDate, e)
			progressed = progressed || booked
			if err != nil && firstErr == nil {
				firstErr = fmt.Errorf("%w: order %s: %w", errFillNotBooked, e.ClientOrderID, err)
			}
		}
		if firstErr == nil || !progressed {
			return firstErr
		}
	}
}

func bookConfirmedFill(led *ledger.Ledger, ev ledger.FillEvent) error {
	err := led.ApplyFill(ev)
	if ev.Side != ledger.SideBuy || !errors.Is(err, ledger.ErrInsufficientCash) {
		return err
	}
	pending, err := led.PendingCash()
	if err != nil {
		return err
	}
	settled := led.Cash
	withPending, err := settled.Add(pending)
	if err != nil {
		return err
	}
	led.Cash = withPending
	if err := led.ApplyFill(ev); err != nil {
		led.Cash = settled
		return err
	}
	led.Cash, err = led.Cash.Sub(pending)
	return err
}

func (r *liveRunner) applyUnappliedWALFills(todayDate timeline.Date) error {
	if err := r.bookMissingFills(todayDate); err != nil {
		return err
	}
	inWAL := make(map[string]bool)
	for _, e := range r.uniqueWALOrderEntries() {
		inWAL[e.ClientOrderID] = true
	}
	for cid := range r.state.appliedFills {
		if !inWAL[cid] {
			return fmt.Errorf("live: ledger snapshot applied a fill for order %s that the WAL does not contain", cid)
		}
	}
	return nil
}
