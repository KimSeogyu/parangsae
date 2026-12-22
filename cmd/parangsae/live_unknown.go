package main

import (
	"context"
	"strings"
	"time"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/ledger"
	"parangsae/internal/timeline"
)

const (
	liveUnknownNotFoundBound   = 2 * time.Minute
	liveUnknownRequeryInterval = time.Minute
)

type liveUnknownResolution struct {
	before execution.OrderEntry
	after  execution.OrderEntry
	err    error
}

func walRecordedUnknown(wal *execution.WAL) map[string]bool {
	recorded := make(map[string]bool)
	for _, rec := range wal.Records() {
		if rec.Kind == "TIMEOUT" || rec.State == execution.StateUnknown {
			recorded[rec.ClientOrderID] = true
		}
	}
	return recorded
}

func resolveUnknownWALOrders(ctx context.Context, wal *execution.WAL, guard *execution.GuardedExecutor, due func(clientOrderID string) bool) []liveUnknownResolution {
	recordedUnknown := walRecordedUnknown(wal)
	var out []liveUnknownResolution
	for _, e := range walOrderEntries(wal, guard) {
		if e.State != execution.StateUnknown || !due(e.ClientOrderID) {
			continue
		}
		notFoundAuthoritative := recordedUnknown[e.ClientOrderID] && !e.Acked && strings.TrimSpace(e.BrokerOrderID) == "" && e.FilledQty.IsZero()
		var queryDate timeline.Date
		if e.SentAtMicros > 0 {
			queryDate = timeline.DateFromKSTMicros(e.SentAtMicros)
		}
		_, err := guard.ResolveUnknown(ctx, e.ClientOrderID, queryDate, notFoundAuthoritative)
		after, _ := guard.Order(e.ClientOrderID)
		out = append(out, liveUnknownResolution{before: e, after: after, err: err})
	}
	return out
}

func (r *liveRunner) resolveUnknownOrders(ctx context.Context, now time.Time, todayDate timeline.Date) (bool, error) {
	if r.unknownRequery == nil {
		r.unknownRequery = make(map[string]time.Time)
	}
	results := resolveUnknownWALOrders(ctx, r.wal, r.guard, func(cid string) bool {
		return !now.Before(r.unknownRequery[cid])
	})
	stateDirty := false
	var firstErr error
	for _, res := range results {
		cid := res.before.ClientOrderID
		if res.err != nil {
			r.logger.Error("resolve Unknown order failed", "client_order_id", cid, "err", res.err)
			if firstErr == nil {
				firstErr = res.err
			}
		}
		r.scheduleUnknownRequery(cid, res.after, now)
		if err := r.applyResolvedFillGap(res, todayDate); err != nil {
			return stateDirty, err
		}
		if r.rearmUnsentEntry(res.after) {
			stateDirty = true
		}
	}
	return stateDirty, firstErr
}

func (r *liveRunner) scheduleUnknownRequery(cid string, after execution.OrderEntry, now time.Time) {
	if after.State == execution.StateUnknown {
		r.unknownRequery[cid] = now.Add(liveUnknownRequeryInterval)
		return
	}
	delete(r.unknownRequery, cid)
	r.logger.Info("resolved Unknown order against broker", "client_order_id", cid, "state", after.State.String(), "attempt", after.Attempt)
}

func (r *liveRunner) applyResolvedFillGap(res liveUnknownResolution, todayDate timeline.Date) error {
	gapQtyTicks := res.after.FilledQty.Ticks() - res.before.FilledQty.Ticks()
	if gapQtyTicks <= 0 {
		return nil
	}
	gapQty, err := fixed.NewQty(gapQtyTicks)
	if err != nil {
		return err
	}
	gapNotional, err := fixed.NewNotional(res.after.FilledNotional.Ticks() - res.before.FilledNotional.Ticks())
	if err != nil {
		return err
	}
	return r.applyFillDelta(todayDate, execution.FillDelta{
		ClientOrderID: res.before.ClientOrderID, IntentID: res.after.IntentID, Symbol: res.after.Symbol,
		Market: res.after.Market, Side: res.after.Side, DeltaQty: gapQty, DeltaNotional: gapNotional,
		CumFilledQty: res.after.FilledQty, State: res.after.State,
	})
}

func (r *liveRunner) rearmUnsentEntry(after execution.OrderEntry) bool {
	if after.State != execution.StatePendingNew || after.Sent || after.Side != ledger.SideBuy {
		return false
	}
	rc := r.state.pendingRcept[after.Symbol]
	if rc == "" || !r.state.seenRcept[rc] {
		return false
	}
	delete(r.state.seenRcept, rc)
	return true
}

func (r *liveRunner) approvedIntentQty(intentID string) (fixed.Qty, bool) {
	var approved fixed.Qty
	found := false
	for _, e := range r.uniqueWALOrderEntries() {
		if e.IntentID == intentID && e.OrderQty.Ticks() > approved.Ticks() {
			approved = e.OrderQty
			found = true
		}
	}
	return approved, found
}
