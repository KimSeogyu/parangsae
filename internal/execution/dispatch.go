package execution

import (
	"context"
	"errors"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (g *GuardedExecutor) Dispatch(ctx context.Context, local *ledger.Ledger, req OrderRequest) (OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	g.opMu.Lock()
	defer g.opMu.Unlock()

	entry, err := g.prepareDispatchLocked(ctx, local, req)
	if err != nil {
		return OrderReport{}, err
	}

	rep, submitErr := g.port.SubmitOrder(ctx, req)

	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	g.reconciled = false
	if submitErr != nil {
		return g.handleSubmitErrorLocked(entry, req, rep, submitErr)
	}
	return g.handleSubmitReportLocked(entry, req, rep)
}

func (g *GuardedExecutor) prepareDispatchLocked(ctx context.Context, local *ledger.Ledger, req OrderRequest) (*OrderEntry, error) {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()

	refPrice, err := g.validateDispatchLocked(local, req)
	if err != nil {
		return nil, err
	}
	attempt, unsentRetryPrev, err := g.resolveIntentAttemptLocked(req)
	if err != nil {
		return nil, err
	}
	if err := g.preflightSubmitLocked(ctx, req); err != nil {
		return nil, err
	}
	if unsentRetryPrev != nil {
		if err := g.cancelUnsentRetryLocked(unsentRetryPrev); err != nil {
			return nil, err
		}
	}
	sentUs := g.nowMicrosLocked()
	entry := newPendingOrderEntry(req, attempt, refPrice, sentUs)
	if err := g.appendPreSubmitWALLocked(entry, sentUs); err != nil {
		return nil, err
	}
	if req.IntentID != "" && g.intentApproved[req.IntentID] == 0 {
		g.intentApproved[req.IntentID] = req.Qty.Ticks()
	}
	g.orders[req.ClientOrderID] = entry
	g.reconciled = false
	return entry, nil
}

func (g *GuardedExecutor) cancelUnsentRetryLocked(prev *OrderEntry) error {
	if _, err := StepOrder(prev, EvCancelRequested, StepOrderOptions{MaxAttempts: g.maxAttempts}); err != nil {
		return err
	}
	g.reconciled = false
	if g.wal == nil {
		return nil
	}
	return g.wal.Append(WALRecord{
		Kind:          "CANCEL_CONFIRMED",
		TimestampUs:   g.nowMicrosLocked(),
		ClientOrderID: prev.ClientOrderID,
		IntentID:      prev.IntentID,
		Attempt:       prev.Attempt,
		Symbol:        prev.Symbol,
		State:         prev.State,
		Sent:          false,
		OrderQtyTicks: prev.OrderQty.Ticks(),
		FillQtyTicks:  prev.FilledQty.Ticks(),
		HaltEpoch:     g.haltEpoch,
	})
}

func newPendingOrderEntry(req OrderRequest, attempt int, refPrice fixed.Price, sentUs timeline.UtcMicros) *OrderEntry {
	return &OrderEntry{
		ClientOrderID: req.ClientOrderID,
		IntentID:      req.IntentID,
		Attempt:       attempt,
		Symbol:        req.Symbol,
		Market:        req.Market,
		Side:          req.Side,
		Type:          req.Type,
		TIF:           req.TIF,
		OrderQty:      req.Qty,
		LimitPrice:    req.LimitPrice,
		StopPrice:     req.StopPrice,
		RefPrice:      refPrice,
		ExpectedPrice: req.ExpectedPrice,
		ExpectedCost:  req.ExpectedCost,
		ReduceOnly:    req.ReduceOnly,
		LocateID:      req.LocateID,
		ApprovalEpoch: req.ApprovalEpoch,
		State:         StatePendingNew,
		Sent:          true,
		SentAtMicros:  sentUs,
	}
}

func (g *GuardedExecutor) appendPreSubmitWALLocked(e *OrderEntry, sentUs timeline.UtcMicros) error {
	if g.wal == nil {
		return nil
	}
	return g.wal.Append(WALRecord{
		Kind:               "PRE_SUBMIT",
		TimestampUs:        sentUs,
		ClientOrderID:      e.ClientOrderID,
		IntentID:           e.IntentID,
		Attempt:            e.Attempt,
		Symbol:             e.Symbol,
		Market:             e.Market,
		Side:               e.Side,
		OrderType:          e.Type,
		TIF:                e.TIF,
		ReduceOnly:         e.ReduceOnly,
		LocateID:           e.LocateID,
		ApprovalEpoch:      e.ApprovalEpoch,
		State:              StatePendingNew,
		Sent:               true,
		OrderQtyTicks:      e.OrderQty.Ticks(),
		LimitPriceTicks:    e.LimitPrice.Ticks(),
		StopPriceTicks:     e.StopPrice.Ticks(),
		PriceTicks:         e.RefPrice.Ticks(),
		ExpectedPriceTicks: e.ExpectedPrice.Ticks(),
		ExpectedCostTicks:  e.ExpectedCost.Ticks(),
		HaltEpoch:          g.haltEpoch,
	})
}

func (g *GuardedExecutor) handleSubmitErrorLocked(entry *OrderEntry, req OrderRequest, rep OrderReport, submitErr error) (OrderReport, error) {
	if errors.Is(submitErr, ErrOrderRejected) {
		if _, stepErr := StepOrder(entry, EvReject, StepOrderOptions{MaxAttempts: g.maxAttempts}); stepErr != nil {
			_ = g.latchHaltLocked("submit_reject_illegal:" + req.ClientOrderID)
			return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, stepErr
		}
		if wErr := g.appendOrderReportWALLocked("REPORT", entry, rep.RejectReason); wErr != nil {
			_ = g.latchHaltLocked("wal_append_reject:" + req.ClientOrderID)
		}
		rep.ClientOrderID = req.ClientOrderID
		rep.State = StateRejected
		return rep, submitErr
	}
	if errors.Is(submitErr, ErrOrderNotSent) {
		return g.handleNotSentLocked(entry, req.ClientOrderID, submitErr)
	}
	_, _ = StepOrder(entry, EvTimeout, StepOrderOptions{MaxAttempts: g.maxAttempts})
	_ = g.appendOrderReportWALLocked("TIMEOUT", entry, submitErr.Error())
	_ = g.latchHaltLocked("submit_timeout:" + req.ClientOrderID)
	return OrderReport{ClientOrderID: req.ClientOrderID, State: StateUnknown}, submitErr
}

func (g *GuardedExecutor) handleSubmitReportLocked(entry *OrderEntry, req OrderRequest, rep OrderReport) (OrderReport, error) {
	entry.BrokerOrgNo = rep.BrokerOrgNo
	entry.BrokerOrderID = rep.BrokerOrderID
	if err := g.applySubmitReportStateLocked(entry, req.ClientOrderID, rep); err != nil {
		return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, err
	}
	rep.ClientOrderID = req.ClientOrderID
	rep.BrokerOrgNo = entry.BrokerOrgNo
	rep.BrokerOrderID = entry.BrokerOrderID
	rep.State = entry.State
	rep.FilledQty = entry.FilledQty
	rep.AvgFillPrice = entry.AvgFillPrice
	rep.CumFillNotional = entry.FilledNotional
	if err := g.appendOrderReportWALLocked("REPORT", entry, rep.RejectReason); err != nil {
		_ = g.latchHaltLocked("wal_append_report:" + req.ClientOrderID)
		return rep, err
	}
	if entry.FilledQty.Ticks() > 0 {
		g.recordResidualLocked(residualInput{
			clientOrderID: req.ClientOrderID,
			symbol:        req.Symbol,
			side:          req.Side,
			expectedPrice: req.ExpectedPrice,
			actualPrice:   entry.AvgFillPrice,
			expectedCost:  req.ExpectedCost,
			fee:           rep.Fee,
			tax:           rep.Tax,
		})
	}
	return rep, nil
}

func (g *GuardedExecutor) applySubmitReportStateLocked(entry *OrderEntry, cid string, rep OrderReport) error {
	switch rep.State {
	case StateAcked:
		return g.applySubmitAckLocked(entry, cid, rep)
	case StatePartiallyFilled, StateFilled:
		return g.applySubmitFillLocked(entry, cid, rep)
	case StateRejected:
		if rep.FilledQty.Ticks() != 0 {
			_ = g.latchHaltLocked("rejected_nonzero_fill:" + cid)
			return ErrPayloadInvalid
		}
		if _, err := StepOrder(entry, EvReject, StepOrderOptions{MaxAttempts: g.maxAttempts}); err != nil {
			_ = g.latchHaltLocked("submit_reject_step:" + cid)
			return err
		}
		return nil
	case StateExpired:
		return g.applySubmitExpireLocked(entry, cid, rep)
	default:
		_ = g.latchHaltLocked("submit_invalid_report_state:" + cid)
		return ErrPayloadInvalid
	}
}

func (g *GuardedExecutor) applySubmitAckLocked(entry *OrderEntry, cid string, rep OrderReport) error {
	if rep.FilledQty.Ticks() != 0 {
		_ = g.latchHaltLocked("acked_nonzero_fill:" + cid)
		return ErrPayloadInvalid
	}
	if strings.TrimSpace(rep.BrokerOrderID) == "" {
		_ = g.latchHaltLocked("acked_empty_broker_id:" + cid)
		return ErrPayloadInvalid
	}
	if _, err := StepOrder(entry, EvAck, StepOrderOptions{MaxAttempts: g.maxAttempts}); err != nil {
		_ = g.latchHaltLocked("submit_ack_step:" + cid)
		return err
	}
	return nil
}

func (g *GuardedExecutor) applySubmitFillLocked(entry *OrderEntry, cid string, rep OrderReport) error {
	if rep.State == StateFilled && rep.FilledQty.Ticks() != entry.OrderQty.Ticks() {
		_ = g.latchHaltLocked("filled_qty_mismatch:" + cid)
		return ErrPayloadInvalid
	}
	if rep.State == StatePartiallyFilled && rep.FilledQty.Ticks() == entry.OrderQty.Ticks() {
		_ = g.latchHaltLocked("partial_fill_full_qty:" + cid)
		return ErrPayloadInvalid
	}
	fd, err := computeFillDelta(entry, rep.FilledQty, rep.AvgFillPrice, rep.CumFillNotional)
	if err != nil {
		_ = g.latchHaltLocked("submit_fill_payload:" + cid)
		return err
	}
	if _, err := StepOrder(entry, EvFill, StepOrderOptions{FillTargetQty: rep.FilledQty, MaxAttempts: g.maxAttempts}); err != nil {
		_ = g.latchHaltLocked("submit_fill_step:" + cid)
		return err
	}
	entry.FilledNotional = fd.newCumNotional
	entry.AvgFillPrice = fd.effAvgPx
	return nil
}

func (g *GuardedExecutor) applySubmitExpireLocked(entry *OrderEntry, cid string, rep OrderReport) error {
	if rep.FilledQty.Ticks() > 0 {
		if rep.FilledQty.Ticks() >= entry.OrderQty.Ticks() {
			_ = g.latchHaltLocked("expired_overfill:" + cid)
			return ErrPayloadInvalid
		}
		fd, err := computeFillDelta(entry, rep.FilledQty, rep.AvgFillPrice, rep.CumFillNotional)
		if err != nil {
			_ = g.latchHaltLocked("submit_expire_payload:" + cid)
			return err
		}
		if _, err := StepOrder(entry, EvFill, StepOrderOptions{FillTargetQty: rep.FilledQty, MaxAttempts: g.maxAttempts}); err != nil {
			_ = g.latchHaltLocked("submit_expire_fill:" + cid)
			return err
		}
		entry.FilledNotional = fd.newCumNotional
		entry.AvgFillPrice = fd.effAvgPx
	}
	if _, err := StepOrder(entry, EvExpire, StepOrderOptions{MaxAttempts: g.maxAttempts}); err != nil {
		_ = g.latchHaltLocked("submit_expire_step:" + cid)
		return err
	}
	return nil
}
