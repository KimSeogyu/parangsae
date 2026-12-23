package execution

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (g *GuardedExecutor) ResolveUnknown(ctx context.Context, clientOrderID string, date timeline.Date, notFoundAuthoritative bool) (OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(clientOrderID) == "" {
		return OrderReport{}, ErrEmptyClientOrderID
	}
	g.opMu.Lock()
	defer g.opMu.Unlock()

	prep, err := g.loadResolveTargetLocked(clientOrderID, date)
	if err != nil {
		return OrderReport{ClientOrderID: clientOrderID, State: prep.state}, err
	}

	rep, queryErr := g.executeOrderQuery(ctx, prep.pq)

	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	g.reconciled = false
	if queryErr != nil {
		return g.handleResolveQueryErrorLocked(prep.entry, queryErr, notFoundAuthoritative)
	}
	return g.handleResolveQueryReportLocked(prep.entry, rep)
}

type resolvePrep struct {
	entry *OrderEntry
	pq    preparedOrderQuery
	state OrderState
}

func (g *GuardedExecutor) loadResolveTargetLocked(clientOrderID string, date timeline.Date) (resolvePrep, error) {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	entry, ok := g.orders[clientOrderID]
	if !ok || entry == nil {
		return resolvePrep{}, fmt.Errorf("%w: unknown order %s", ErrInvalidOrder, clientOrderID)
	}
	if entry.State != StateUnknown {
		return resolvePrep{state: entry.State}, ErrInvalidTransition
	}
	return resolvePrep{entry: entry, pq: g.prepareOrderQueryLocked(entry, date)}, nil
}

func (g *GuardedExecutor) handleResolveQueryErrorLocked(entry *OrderEntry, queryErr error, notFoundAuthoritative bool) (OrderReport, error) {
	cid := entry.ClientOrderID
	if errors.Is(queryErr, ErrOrderNotFound) {
		return g.handleResolveNotFoundLocked(entry, notFoundAuthoritative)
	}
	_, _ = StepOrder(entry, EvTimeout, StepOrderOptions{MaxAttempts: g.maxAttempts})
	_ = g.latchHaltLocked("query_timeout:" + cid)
	return OrderReport{
		ClientOrderID: cid,
		BrokerOrgNo:   entry.BrokerOrgNo,
		BrokerOrderID: entry.BrokerOrderID,
		State:         StateUnknown,
		FilledQty:     entry.FilledQty,
	}, queryErr
}

func (g *GuardedExecutor) handleResolveNotFoundLocked(entry *OrderEntry, notFoundAuthoritative bool) (OrderReport, error) {
	cid := entry.ClientOrderID
	nowUs := g.nowMicrosLocked()
	elapsedUs := int64(nowUs) - int64(entry.SentAtMicros)
	boundOK := elapsedUs > g.notFoundBoundMicros
	if g.notFoundBoundMicros <= 0 {
		boundOK = elapsedUs >= 0
	}
	effectiveAuth := notFoundAuthoritative && entry.SentAtMicros > 0 && boundOK
	next, stepErr := StepOrder(entry, EvQueryNotFound, StepOrderOptions{NotFoundAuthoritative: effectiveAuth, MaxAttempts: g.maxAttempts})
	if stepErr != nil {
		_ = g.latchHaltLocked("query_not_found_invalid:" + cid)
		return OrderReport{ClientOrderID: cid, State: entry.State}, stepErr
	}
	if g.wal != nil {
		if err := g.wal.Append(WALRecord{
			Kind:              "QUERY",
			TimestampUs:       nowUs,
			ClientOrderID:     cid,
			IntentID:          entry.IntentID,
			Attempt:           entry.Attempt,
			Symbol:            entry.Symbol,
			State:             next,
			Sent:              entry.Sent,
			Acked:             entry.Acked,
			OrderQtyTicks:     entry.OrderQty.Ticks(),
			FillQtyTicks:      entry.FilledQty.Ticks(),
			FillNotionalTicks: entry.FilledNotional.Ticks(),
			AvgFillPriceTicks: entry.AvgFillPrice.Ticks(),
			BrokerOrgNo:       entry.BrokerOrgNo,
			BrokerOrderID:     entry.BrokerOrderID,
			HaltEpoch:         g.haltEpoch,
		}); err != nil {
			return OrderReport{}, err
		}
	}
	return OrderReport{ClientOrderID: cid, State: next, FilledQty: entry.FilledQty}, nil
}

func (g *GuardedExecutor) handleResolveQueryReportLocked(entry *OrderEntry, rep OrderReport) (OrderReport, error) {
	cid := entry.ClientOrderID
	if rep.BrokerOrderID != "" && g.isBrokerOrderIDBoundToOtherLocked(cid, rep.BrokerOrderID) {
		_ = g.latchHaltLocked("query_duplicate_broker_id:" + cid)
		return OrderReport{ClientOrderID: cid, State: StateUnknown}, ErrIntentConflict
	}
	if rep.BrokerOrgNo != "" {
		entry.BrokerOrgNo = rep.BrokerOrgNo
	}
	if rep.BrokerOrderID != "" {
		entry.BrokerOrderID = rep.BrokerOrderID
	}
	prevFilledTicks := entry.FilledQty.Ticks()
	if err := g.applyResolveStateLocked(entry, rep); err != nil {
		return OrderReport{ClientOrderID: cid, State: entry.State}, err
	}
	if err := g.appendOrderReportWALLocked("QUERY", entry, ""); err != nil {
		return OrderReport{}, err
	}
	g.recordFillResidualIfFirst(entry, prevFilledTicks, rep)
	return buildResolveOutputReport(entry, rep), nil
}

func (g *GuardedExecutor) applyResolveStateLocked(entry *OrderEntry, rep OrderReport) error {
	switch rep.State {
	case StateFilled:
		return g.applyQueryTerminalLocked(entry, rep, EvQueryFilled, "query_fill")
	case StateCanceled:
		return g.applyQueryTerminalLocked(entry, rep, EvQueryCanceled, "query_cancel")
	case StateExpired:
		return g.applyQueryTerminalLocked(entry, rep, EvQueryExpired, "query_expire")
	case StatePendingNew, StateAcked, StatePartiallyFilled, StatePendingCancel:
		return nil
	default:
		_ = g.latchHaltLocked("query_invalid_state:" + entry.ClientOrderID)
		return ErrPayloadInvalid
	}
}

func (g *GuardedExecutor) applyQueryTerminalLocked(entry *OrderEntry, rep OrderReport, ev LifecycleEvent, prefix string) error {
	cid := entry.ClientOrderID
	hasFillAdvance := rep.FilledQty.Ticks() > entry.FilledQty.Ticks()
	var fd fillDeltaResult
	if hasFillAdvance {
		var err error
		fd, err = computeFillDelta(entry, rep.FilledQty, rep.AvgFillPrice, rep.CumFillNotional)
		if err != nil {
			_ = g.latchHaltLocked(prefix + "_payload:" + cid)
			return err
		}
	}
	if _, err := StepOrder(entry, ev, StepOrderOptions{FillTargetQty: rep.FilledQty, MaxAttempts: g.maxAttempts}); err != nil {
		_ = g.latchHaltLocked(prefix + "_invalid:" + cid)
		return err
	}
	if hasFillAdvance {
		entry.FilledNotional = fd.newCumNotional
		entry.AvgFillPrice = fd.effAvgPx
	}
	return nil
}

func buildResolveOutputReport(entry *OrderEntry, rep OrderReport) OrderReport {
	outFilled := entry.FilledQty
	outAvgPx := entry.AvgFillPrice
	outNotional := entry.FilledNotional
	if entry.State == StateUnknown && rep.FilledQty.Ticks() > outFilled.Ticks() {
		outFilled = rep.FilledQty
		outAvgPx = rep.AvgFillPrice
		outNotional = rep.CumFillNotional
	} else if outAvgPx.IsZero() {
		outAvgPx = rep.AvgFillPrice
	}
	return OrderReport{
		ClientOrderID:   entry.ClientOrderID,
		BrokerOrgNo:     entry.BrokerOrgNo,
		BrokerOrderID:   entry.BrokerOrderID,
		State:           entry.State,
		FilledQty:       outFilled,
		AvgFillPrice:    outAvgPx,
		CumFillNotional: outNotional,
		Fee:             rep.Fee,
		Tax:             rep.Tax,
	}
}

func (g *GuardedExecutor) RecordRaceFill(clientOrderID string, cumFilledQty fixed.Qty, avgFillPrice fixed.Price) (FillDelta, error) {
	return g.RecordRaceFillWithNotional(clientOrderID, cumFilledQty, avgFillPrice, fixed.Notional{})
}

func (g *GuardedExecutor) RecordRaceFillWithNotional(clientOrderID string, cumFilledQty fixed.Qty, avgFillPrice fixed.Price, cumFillNotional fixed.Notional) (FillDelta, error) {
	cid := strings.TrimSpace(clientOrderID)
	if cid == "" {
		return FillDelta{}, ErrEmptyClientOrderID
	}
	g.opMu.Lock()
	defer g.opMu.Unlock()
	g.stateMu.Lock()
	defer g.stateMu.Unlock()

	entry, ok := g.orders[cid]
	if !ok || entry == nil {
		return FillDelta{}, fmt.Errorf("%w: unknown order %s", ErrInvalidOrder, cid)
	}
	if len(AllowedTransitions(entry.State, EvRaceFill)) == 0 {
		return FillDelta{}, ErrInvalidTransition
	}
	fd, err := computeFillDelta(entry, cumFilledQty, avgFillPrice, cumFillNotional)
	if err != nil {
		return FillDelta{}, err
	}
	if _, err := StepOrder(entry, EvRaceFill, StepOrderOptions{FillTargetQty: cumFilledQty, MaxAttempts: g.maxAttempts}); err != nil {
		return FillDelta{}, err
	}
	entry.FilledNotional = fd.newCumNotional
	entry.AvgFillPrice = fd.effAvgPx
	g.reconciled = false
	if err := g.appendOrderWALLocked("RACE_FILL", entry, fd.slicePx.Ticks(), ""); err != nil {
		return FillDelta{}, err
	}
	return FillDelta{
		ClientOrderID: cid,
		IntentID:      entry.IntentID,
		Symbol:        entry.Symbol,
		Market:        entry.Market,
		Side:          entry.Side,
		DeltaQty:      fd.deltaQty,
		DeltaNotional: fd.deltaNotional,
		CumFilledQty:  entry.FilledQty,
		FillPrice:     fd.slicePx,
		State:         entry.State,
	}, nil
}

func (g *GuardedExecutor) BindUnknownBrokerOrder(clientOrderID, brokerOrgNo, brokerOrderID string) error {
	cid := strings.TrimSpace(clientOrderID)
	if cid == "" {
		return ErrEmptyClientOrderID
	}
	ordID := strings.TrimSpace(brokerOrderID)
	if ordID == "" {
		return fmt.Errorf("%w: broker order id required", ErrInvalidOrder)
	}
	orgNo := strings.TrimSpace(brokerOrgNo)

	g.opMu.Lock()
	defer g.opMu.Unlock()
	g.stateMu.Lock()
	defer g.stateMu.Unlock()

	entry, ok := g.orders[cid]
	if !ok || entry == nil {
		return fmt.Errorf("%w: unknown order %s", ErrInvalidOrder, cid)
	}
	if entry.State != StateUnknown {
		return fmt.Errorf("%w: order %s state is %s, want Unknown", ErrInvalidTransition, cid, entry.State)
	}
	if strings.TrimSpace(entry.BrokerOrderID) != "" {
		return fmt.Errorf("%w: order %s already bound to broker order %s", ErrInvalidOrder, cid, entry.BrokerOrderID)
	}
	if g.isBrokerOrderIDBoundToOtherLocked(cid, ordID) {
		return fmt.Errorf("%w: broker order id %s already bound to another local order", ErrInvalidOrder, ordID)
	}
	prevOrg := entry.BrokerOrgNo
	entry.BrokerOrgNo = orgNo
	entry.BrokerOrderID = ordID
	if err := g.appendOrderWALLocked("BIND", entry, 0, "operator_bind"); err != nil {
		entry.BrokerOrgNo = prevOrg
		entry.BrokerOrderID = ""
		return err
	}
	g.reconciled = false
	return nil
}
