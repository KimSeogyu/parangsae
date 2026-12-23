package execution

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (g *GuardedExecutor) SyncWorkingOrders(ctx context.Context, date timeline.Date) ([]FillDelta, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	g.opMu.Lock()
	defer g.opMu.Unlock()

	cids := g.beginWorkingOrderSync()
	var deltas []FillDelta
	var unavailable error
	for _, cid := range cids {
		if ctxErr := ctx.Err(); ctxErr != nil {
			g.markStatusUnconfirmed()
			return deltas, firstError(unavailable, ctxErr)
		}
		delta, hasDelta, err := g.syncSingleWorkingOrder(ctx, cid, date)
		if hasDelta {
			deltas = append(deltas, delta)
		}
		var miss *statusMissError
		if errors.As(err, &miss) {
			unavailable = firstError(unavailable, miss.err)
			continue
		}
		if err != nil {
			return deltas, err
		}
	}
	return deltas, unavailable
}

func (g *GuardedExecutor) workingOrderCIDsLocked() []string {
	var cids []string
	for cid, e := range g.orders {
		if e != nil && e.State != StateUnknown && isOpenAtVenueLocal(e) {
			cids = append(cids, cid)
		}
	}
	sort.Strings(cids)
	return cids
}

func (g *GuardedExecutor) syncSingleWorkingOrder(ctx context.Context, cid string, date timeline.Date) (FillDelta, bool, error) {
	prep := g.loadSyncQuery(cid, date)
	if !prep.ok {
		return FillDelta{}, false, nil
	}
	qRep, qErr := g.executeOrderQuery(ctx, prep.pq)
	e := prep.entry

	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	if qErr != nil {
		return FillDelta{}, false, g.handleSyncQueryErrorLocked(e, qErr, date, prep.qDate)
	}
	delete(g.statusMisses, e.ClientOrderID)
	if err := g.validateSyncQueryReportLocked(e, qRep); err != nil {
		return FillDelta{}, false, err
	}
	boundChanged := bindSyncBrokerIDs(e, qRep)
	if err := g.applySyncAckLocked(e, qRep, &boundChanged); err != nil {
		return FillDelta{}, false, err
	}
	delta, hasDelta, err := g.applySyncFillLocked(e, qRep, &boundChanged)
	if err != nil {
		return FillDelta{}, false, err
	}
	if err := g.applySyncTerminalLocked(e, qRep, &boundChanged); err != nil {
		return delta, hasDelta, err
	}
	if hasDelta && e.State.IsTerminal() {
		delta.State = e.State
	}
	if boundChanged {
		g.reconciled = false
		if err := g.appendOrderWALLocked("BIND", e, 0, ""); err != nil {
			return delta, hasDelta, err
		}
	}
	return delta, hasDelta, nil
}

type syncQueryPrep struct {
	entry *OrderEntry
	pq    preparedOrderQuery
	qDate timeline.Date
	ok    bool
}

func (g *GuardedExecutor) loadSyncQuery(cid string, date timeline.Date) syncQueryPrep {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	e := g.orders[cid]
	if e == nil || e.State == StateUnknown || !isOpenAtVenueLocal(e) {
		return syncQueryPrep{}
	}
	qDate := date
	if e.SentAtMicros > 0 {
		if sd := timeline.DateFromKSTMicros(e.SentAtMicros); !sd.IsZero() {
			qDate = sd
		}
	}
	return syncQueryPrep{entry: e, pq: g.prepareOrderQueryLocked(e, qDate), qDate: qDate, ok: true}
}

func (g *GuardedExecutor) handleSyncQueryErrorLocked(e *OrderEntry, qErr error, date, qDate timeline.Date) error {
	cid := e.ClientOrderID
	priorDayExpired := errors.Is(qErr, ErrOrderNotFound) && !date.IsZero() && !qDate.IsZero() && qDate.Before(date) && e.TIF == TIFDay && e.FilledQty.IsZero()
	if priorDayExpired {
		if _, err := StepOrder(e, EvExpire, StepOrderOptions{MaxAttempts: g.maxAttempts}); err != nil {
			_ = g.latchHaltLocked("sync_expire_invalid:" + cid)
			return err
		}
		g.reconciled = false
		if err := g.appendOrderWALLocked("EXPIRE", e, 0, "prior_day_not_found"); err != nil {
			_ = g.latchHaltLocked("wal_append_sync_expire:" + cid)
			return err
		}
		delete(g.statusMisses, cid)
		return nil
	}
	haltReason := "sync_working_timeout:" + cid
	if e.Acked && trimNotEmpty(e.BrokerOrderID) && isTransientStatusError(qErr) {
		misses := g.recordStatusMissLocked(cid)
		if misses < maxConsecutiveStatusMisses {
			return &statusMissError{err: qErr}
		}
		qErr = fmt.Errorf("execution: status of %s unavailable for %d consecutive syncs: %w", cid, misses, qErr)
		haltReason = "sync_status_unavailable:" + cid
	}
	delete(g.statusMisses, cid)
	_, _ = StepOrder(e, EvTimeout, StepOrderOptions{MaxAttempts: g.maxAttempts})
	g.reconciled = false
	_ = g.appendOrderWALLocked("TIMEOUT", e, 0, qErr.Error())
	_ = g.latchHaltLocked(haltReason)
	return qErr
}

func (g *GuardedExecutor) validateSyncQueryReportLocked(e *OrderEntry, qRep OrderReport) error {
	cid := e.ClientOrderID
	invalidQty := qRep.FilledQty.Ticks() > e.OrderQty.Ticks() ||
		qRep.FilledQty.Ticks() < e.FilledQty.Ticks() ||
		(qRep.State == StateFilled && qRep.FilledQty.Ticks() != e.OrderQty.Ticks())
	if invalidQty {
		return g.haltSyncOrderLocked(e, "invalid_query_payload", "sync_working_payload:"+cid, ErrPayloadInvalid)
	}
	if qRep.BrokerOrderID != "" && g.isBrokerOrderIDBoundToOtherLocked(cid, qRep.BrokerOrderID) {
		return g.haltSyncOrderLocked(e, "duplicate_broker_order_id", "sync_working_dup_broker_id:"+cid, ErrIntentConflict)
	}
	return nil
}

func (g *GuardedExecutor) haltSyncOrderLocked(e *OrderEntry, walReason, haltReason string, retErr error) error {
	_, _ = StepOrder(e, EvTimeout, StepOrderOptions{MaxAttempts: g.maxAttempts})
	g.reconciled = false
	_ = g.appendOrderWALLocked("TIMEOUT", e, 0, walReason)
	_ = g.latchHaltLocked(haltReason)
	return retErr
}

func bindSyncBrokerIDs(e *OrderEntry, qRep OrderReport) bool {
	changed := false
	if qRep.BrokerOrgNo != "" && e.BrokerOrgNo == "" {
		e.BrokerOrgNo = qRep.BrokerOrgNo
		changed = true
	}
	if qRep.BrokerOrderID != "" && e.BrokerOrderID == "" {
		e.BrokerOrderID = qRep.BrokerOrderID
		changed = true
	}
	return changed
}

func (g *GuardedExecutor) applySyncAckLocked(e *OrderEntry, qRep OrderReport, boundChanged *bool) error {
	if e.State != StatePendingNew || (qRep.State != StateAcked && qRep.State != StatePartiallyFilled) {
		return nil
	}
	if _, err := StepOrder(e, EvAck, StepOrderOptions{MaxAttempts: g.maxAttempts}); err != nil {
		_ = g.latchHaltLocked("sync_ack_invalid:" + e.ClientOrderID)
		return err
	}
	g.reconciled = false
	*boundChanged = false
	return g.appendOrderWALLocked("REPORT", e, 0, "")
}

func (g *GuardedExecutor) applySyncFillLocked(e *OrderEntry, qRep OrderReport, boundChanged *bool) (FillDelta, bool, error) {
	if qRep.FilledQty.Ticks() <= e.FilledQty.Ticks() {
		return FillDelta{}, false, nil
	}
	cid := e.ClientOrderID
	fd, err := computeFillDelta(e, qRep.FilledQty, qRep.AvgFillPrice, qRep.CumFillNotional)
	if err != nil {
		return FillDelta{}, false, g.haltSyncOrderLocked(e, "invalid_query_fill_notional", "sync_working_payload:"+cid, ErrPayloadInvalid)
	}
	if _, err := StepOrder(e, EvFill, StepOrderOptions{FillTargetQty: qRep.FilledQty, MaxAttempts: g.maxAttempts}); err != nil {
		_ = g.latchHaltLocked("sync_fill_invalid:" + cid)
		return FillDelta{}, false, err
	}
	e.FilledNotional = fd.newCumNotional
	e.AvgFillPrice = fd.effAvgPx
	g.reconciled = false
	*boundChanged = false
	if err := g.appendOrderWALLocked("POST_FILL", e, fd.slicePx.Ticks(), ""); err != nil {
		_ = g.latchHaltLocked("wal_append_sync_fill:" + cid)
		return FillDelta{}, false, err
	}
	if e.State == StateFilled && e.AvgFillPrice.Ticks() > 0 && e.ExpectedPrice.Ticks() > 0 {
		g.recordResidualLocked(residualInput{
			clientOrderID: cid,
			symbol:        e.Symbol,
			side:          e.Side,
			expectedPrice: e.ExpectedPrice,
			actualPrice:   e.AvgFillPrice,
			expectedCost:  e.ExpectedCost,
			fee:           qRep.Fee,
			tax:           qRep.Tax,
		})
	}
	return FillDelta{
		ClientOrderID: cid,
		IntentID:      e.IntentID,
		Symbol:        e.Symbol,
		Market:        e.Market,
		Side:          e.Side,
		DeltaQty:      fd.deltaQty,
		DeltaNotional: fd.deltaNotional,
		CumFilledQty:  e.FilledQty,
		FillPrice:     fd.slicePx,
		State:         e.State,
	}, true, nil
}

func (g *GuardedExecutor) applySyncTerminalLocked(e *OrderEntry, qRep OrderReport, boundChanged *bool) error {
	if e.State.IsTerminal() {
		return nil
	}
	switch qRep.State {
	case StateCanceled:
		return g.applySyncCanceledLocked(e, qRep, boundChanged)
	case StateExpired:
		return g.applySyncExpiredLocked(e, qRep, boundChanged)
	}
	return nil
}

func (g *GuardedExecutor) applySyncCanceledLocked(e *OrderEntry, qRep OrderReport, boundChanged *bool) error {
	cid := e.ClientOrderID
	if e.State != StatePendingCancel {
		if _, err := StepOrder(e, EvCancelRequested, StepOrderOptions{MaxAttempts: g.maxAttempts}); err != nil {
			_ = g.latchHaltLocked("sync_cancel_req_invalid:" + cid)
			return err
		}
		g.reconciled = false
		if err := g.appendOrderWALLocked("CANCEL_REQ", e, 0, ""); err != nil {
			return err
		}
	}
	if _, err := StepOrder(e, EvCancelConfirmed, StepOrderOptions{MaxAttempts: g.maxAttempts}); err != nil {
		_ = g.latchHaltLocked("sync_cancel_conf_invalid:" + cid)
		return err
	}
	g.reconciled = false
	*boundChanged = false
	return g.appendOrderWALLocked("CANCEL_CONFIRMED", e, qRep.AvgFillPrice.Ticks(), "")
}

func (g *GuardedExecutor) applySyncExpiredLocked(e *OrderEntry, qRep OrderReport, boundChanged *bool) error {
	cid := e.ClientOrderID
	if _, err := StepOrder(e, EvExpire, StepOrderOptions{MaxAttempts: g.maxAttempts}); err != nil {
		_ = g.latchHaltLocked("sync_expire_step_invalid:" + cid)
		return err
	}
	g.reconciled = false
	*boundChanged = false
	if err := g.appendOrderWALLocked("EXPIRE", e, qRep.AvgFillPrice.Ticks(), ""); err != nil {
		_ = g.latchHaltLocked("wal_append_sync_expire:" + cid)
		return err
	}
	return nil
}
