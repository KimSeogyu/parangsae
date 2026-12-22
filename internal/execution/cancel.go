package execution

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"parangsae/internal/timeline"
)

func (g *GuardedExecutor) CancelOrder(ctx context.Context, clientOrderID string) (OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(clientOrderID) == "" {
		return OrderReport{}, ErrEmptyClientOrderID
	}
	g.opMu.Lock()
	defer g.opMu.Unlock()

	prep, err := g.prepareCancelStepLocked(clientOrderID)
	if prep.done || err != nil {
		return prep.early, err
	}

	rep, cancelErr := g.port.CancelOrder(ctx, prep.creq)

	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	g.reconciled = false
	if prep.entry.State == StateUnknown {
		return OrderReport{
			ClientOrderID: clientOrderID,
			BrokerOrgNo:   prep.entry.BrokerOrgNo,
			BrokerOrderID: prep.entry.BrokerOrderID,
			State:         StateUnknown,
			FilledQty:     prep.entry.FilledQty,
		}, cancelErr
	}
	if cancelErr != nil {
		return g.handleCancelErrorLocked(prep.entry, cancelErr)
	}
	return g.handleCancelReportLocked(prep.entry, rep)
}

func (g *GuardedExecutor) prepareCancelStepLocked(clientOrderID string) (cancelPrep, error) {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()

	entry, ok := g.orders[clientOrderID]
	if !ok || entry == nil {
		return cancelPrep{}, fmt.Errorf("%w: unknown order %s", ErrInvalidOrder, clientOrderID)
	}
	wasUnsent := entry.State == StatePendingNew && !entry.Sent
	next, stepErr := StepOrder(entry, EvCancelRequested, StepOrderOptions{MaxAttempts: g.maxAttempts})
	if stepErr != nil {
		return cancelPrep{early: OrderReport{ClientOrderID: clientOrderID, State: entry.State}, done: true}, stepErr
	}
	g.reconciled = false
	if wasUnsent && next == StateCanceled {
		return g.finishUnsentCancelLocked(entry)
	}
	if err := g.appendOrderReportWALLocked("CANCEL_REQ", entry, ""); err != nil {
		return cancelPrep{}, err
	}
	cancelDate := g.resolveCancelDateLocked(entry)
	return cancelPrep{
		entry: entry,
		creq: CancelRequest{
			ClientOrderID: entry.ClientOrderID,
			BrokerOrgNo:   entry.BrokerOrgNo,
			BrokerOrderID: entry.BrokerOrderID,
			Symbol:        entry.Symbol,
			Date:          cancelDate,
		},
	}, nil
}

type cancelPrep struct {
	entry *OrderEntry
	creq  CancelRequest
	early OrderReport
	done  bool
}

func (g *GuardedExecutor) finishUnsentCancelLocked(entry *OrderEntry) (cancelPrep, error) {
	if g.wal != nil {
		if err := g.wal.Append(WALRecord{
			Kind:          "CANCEL_CONFIRMED",
			TimestampUs:   g.nowMicrosLocked(),
			ClientOrderID: entry.ClientOrderID,
			IntentID:      entry.IntentID,
			Attempt:       entry.Attempt,
			Symbol:        entry.Symbol,
			State:         entry.State,
			Sent:          false,
			OrderQtyTicks: entry.OrderQty.Ticks(),
			FillQtyTicks:  entry.FilledQty.Ticks(),
			HaltEpoch:     g.haltEpoch,
		}); err != nil {
			return cancelPrep{}, err
		}
	}
	return cancelPrep{
		done: true,
		early: OrderReport{
			ClientOrderID: entry.ClientOrderID,
			State:         StateCanceled,
			FilledQty:     entry.FilledQty,
		},
	}, nil
}

func (g *GuardedExecutor) resolveCancelDateLocked(entry *OrderEntry) timeline.Date {
	if entry.SentAtMicros > 0 {
		if d := timeline.DateFromKSTMicros(entry.SentAtMicros); !d.IsZero() {
			return d
		}
	}
	return timeline.DateFromKSTMicros(g.nowMicrosLocked())
}

func (g *GuardedExecutor) handleCancelErrorLocked(entry *OrderEntry, cancelErr error) (OrderReport, error) {
	cid := entry.ClientOrderID
	if errors.Is(cancelErr, ErrCancelDenied) {
		deniedNext, dErr := StepOrder(entry, EvCancelDenied, StepOrderOptions{MaxAttempts: g.maxAttempts})
		_ = g.appendOrderReportWALLocked("CANCEL_DENIED", entry, cancelErr.Error())
		if dErr != nil || deniedNext == StateUnknown {
			_ = g.latchHaltLocked("cancel_denied_unknown:" + cid)
		}
		return OrderReport{
			ClientOrderID:   cid,
			BrokerOrgNo:     entry.BrokerOrgNo,
			BrokerOrderID:   entry.BrokerOrderID,
			State:           entry.State,
			FilledQty:       entry.FilledQty,
			AvgFillPrice:    entry.AvgFillPrice,
			CumFillNotional: entry.FilledNotional,
		}, cancelErr
	}
	_, _ = StepOrder(entry, EvTimeout, StepOrderOptions{MaxAttempts: g.maxAttempts})
	_ = g.appendOrderReportWALLocked("TIMEOUT", entry, cancelErr.Error())
	_ = g.latchHaltLocked("cancel_timeout:" + cid)
	return OrderReport{
		ClientOrderID:   cid,
		BrokerOrgNo:     entry.BrokerOrgNo,
		BrokerOrderID:   entry.BrokerOrderID,
		State:           StateUnknown,
		FilledQty:       entry.FilledQty,
		AvgFillPrice:    entry.AvgFillPrice,
		CumFillNotional: entry.FilledNotional,
	}, cancelErr
}

func (g *GuardedExecutor) handleCancelReportLocked(entry *OrderEntry, rep OrderReport) (OrderReport, error) {
	cid := entry.ClientOrderID
	if rep.FilledQty.Ticks() > entry.OrderQty.Ticks() || (rep.State == StateFilled && rep.FilledQty.Ticks() != entry.OrderQty.Ticks()) {
		_ = g.latchHaltLocked("cancel_overfill:" + cid)
		return OrderReport{ClientOrderID: cid, State: entry.State}, ErrPayloadInvalid
	}
	if rep.BrokerOrgNo != "" && entry.BrokerOrgNo == "" {
		entry.BrokerOrgNo = rep.BrokerOrgNo
	}
	if rep.BrokerOrderID != "" && entry.BrokerOrderID == "" {
		entry.BrokerOrderID = rep.BrokerOrderID
	}
	if rep.FilledQty.Ticks() > entry.FilledQty.Ticks() {
		if outRep, err := g.applyCancelPostFillLocked(entry, rep); err != nil {
			return outRep, err
		}
	}
	if entry.State == StatePendingCancel {
		if outRep, err := g.finalizePendingCancelLocked(entry, rep); err != nil {
			return outRep, err
		}
	}
	outAvgPx := entry.AvgFillPrice
	if outAvgPx.IsZero() {
		outAvgPx = rep.AvgFillPrice
	}
	return OrderReport{
		ClientOrderID:   cid,
		BrokerOrgNo:     entry.BrokerOrgNo,
		BrokerOrderID:   entry.BrokerOrderID,
		State:           entry.State,
		FilledQty:       entry.FilledQty,
		AvgFillPrice:    outAvgPx,
		CumFillNotional: entry.FilledNotional,
		Fee:             rep.Fee,
		Tax:             rep.Tax,
	}, nil
}

func (g *GuardedExecutor) applyCancelPostFillLocked(entry *OrderEntry, rep OrderReport) (OrderReport, error) {
	cid := entry.ClientOrderID
	prevFilledTicks := entry.FilledQty.Ticks()
	fd, err := computeFillDelta(entry, rep.FilledQty, rep.AvgFillPrice, rep.CumFillNotional)
	if err != nil {
		_ = g.latchHaltLocked("cancel_fill_payload:" + cid)
		return OrderReport{ClientOrderID: cid, State: entry.State}, err
	}
	if _, err := StepOrder(entry, EvFill, StepOrderOptions{FillTargetQty: rep.FilledQty, MaxAttempts: g.maxAttempts}); err != nil {
		_ = g.latchHaltLocked("cancel_fill_step:" + cid)
		return OrderReport{ClientOrderID: cid, State: entry.State}, err
	}
	entry.FilledNotional = fd.newCumNotional
	entry.AvgFillPrice = fd.effAvgPx
	if err := g.appendOrderReportPriceWALLocked("POST_FILL", entry, fd.slicePx.Ticks(), ""); err != nil {
		_ = g.latchHaltLocked("wal_append_post_fill:" + cid)
		return OrderReport{
			ClientOrderID:   cid,
			BrokerOrgNo:     entry.BrokerOrgNo,
			BrokerOrderID:   entry.BrokerOrderID,
			State:           entry.State,
			FilledQty:       entry.FilledQty,
			AvgFillPrice:    entry.AvgFillPrice,
			CumFillNotional: entry.FilledNotional,
		}, err
	}
	g.recordFillResidualIfFirst(entry, prevFilledTicks, rep)
	return OrderReport{}, nil
}

func (g *GuardedExecutor) finalizePendingCancelLocked(entry *OrderEntry, rep OrderReport) (OrderReport, error) {
	cid := entry.ClientOrderID
	switch rep.State {
	case StateCanceled:
		if _, err := StepOrder(entry, EvCancelConfirmed, StepOrderOptions{MaxAttempts: g.maxAttempts}); err != nil {
			_ = g.latchHaltLocked("cancel_confirm_step:" + cid)
			return OrderReport{ClientOrderID: cid, State: entry.State}, err
		}
		if err := g.appendOrderReportWALLocked("CANCEL_CONFIRMED", entry, ""); err != nil {
			return OrderReport{}, err
		}
	case StateExpired:
		if _, err := StepOrder(entry, EvExpire, StepOrderOptions{MaxAttempts: g.maxAttempts}); err != nil {
			_ = g.latchHaltLocked("cancel_expire_step:" + cid)
			return OrderReport{ClientOrderID: cid, State: entry.State}, err
		}
		if err := g.appendOrderReportWALLocked("EXPIRE", entry, ""); err != nil {
			return OrderReport{}, err
		}
	case StatePendingNew, StateAcked, StatePartiallyFilled, StatePendingCancel:
	default:
		_, _ = StepOrder(entry, EvTimeout, StepOrderOptions{MaxAttempts: g.maxAttempts})
		_ = g.appendOrderReportWALLocked("TIMEOUT", entry, "unexpected cancel response state:"+rep.State.String())
		_ = g.latchHaltLocked("cancel_unexpected_state:" + cid)
		return OrderReport{
			ClientOrderID:   cid,
			BrokerOrgNo:     entry.BrokerOrgNo,
			BrokerOrderID:   entry.BrokerOrderID,
			State:           StateUnknown,
			FilledQty:       entry.FilledQty,
			AvgFillPrice:    entry.AvgFillPrice,
			CumFillNotional: entry.FilledNotional,
		}, ErrPayloadInvalid
	}
	return OrderReport{}, nil
}

func (g *GuardedExecutor) appendOrderReportPriceWALLocked(kind string, e *OrderEntry, priceTicks int64, reason string) error {
	if g.wal == nil {
		return nil
	}
	return g.wal.Append(WALRecord{
		Kind:              kind,
		TimestampUs:       g.nowMicrosLocked(),
		ClientOrderID:     e.ClientOrderID,
		IntentID:          e.IntentID,
		Attempt:           e.Attempt,
		Symbol:            e.Symbol,
		State:             e.State,
		Sent:              e.Sent,
		Acked:             e.Acked,
		OrderQtyTicks:     e.OrderQty.Ticks(),
		FillQtyTicks:      e.FilledQty.Ticks(),
		FillNotionalTicks: e.FilledNotional.Ticks(),
		AvgFillPriceTicks: e.AvgFillPrice.Ticks(),
		PriceTicks:        priceTicks,
		BrokerOrgNo:       e.BrokerOrgNo,
		BrokerOrderID:     e.BrokerOrderID,
		Reason:            reason,
		HaltEpoch:         g.haltEpoch,
	})
}
