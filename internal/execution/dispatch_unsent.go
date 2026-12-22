package execution

import (
	"context"
	"fmt"
)

func (g *GuardedExecutor) preflightSubmitLocked(ctx context.Context, req OrderRequest) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrOrderNotSent, err)
	}
	if v, ok := g.port.(OrderValidator); ok {
		return v.ValidateOrder(req)
	}
	return nil
}

func (g *GuardedExecutor) handleNotSentLocked(entry *OrderEntry, cid string, submitErr error) (OrderReport, error) {
	entry.Sent = false
	if _, err := StepOrder(entry, EvCancelRequested, StepOrderOptions{MaxAttempts: g.maxAttempts}); err != nil {
		_ = g.latchHaltLocked("submit_not_sent_illegal:" + cid)
		return OrderReport{ClientOrderID: cid, State: entry.State}, err
	}
	if err := g.appendOrderReportWALLocked("CANCEL_CONFIRMED", entry, "not_sent: "+submitErr.Error()); err != nil {
		_ = g.latchHaltLocked("wal_append_not_sent:" + cid)
	}
	return OrderReport{ClientOrderID: cid, State: entry.State}, submitErr
}

func attemptsConsumed(e *OrderEntry) int {
	if !e.Sent && (e.State == StatePendingNew || e.State == StateCanceled) {
		return e.Attempt
	}
	return e.Attempt + 1
}

func wasNeverSentPending(e *OrderEntry) bool {
	return e.State == StatePendingNew && !e.Acked && !trimNotEmpty(e.BrokerOrderID) && e.FilledQty.Ticks() == 0
}

func isNotSentCancelReplay(rec WALRecord, e *OrderEntry, neverSentPending bool) bool {
	return rec.Kind == "CANCEL_CONFIRMED" && !rec.Sent && e.State == StateCanceled && neverSentPending
}
