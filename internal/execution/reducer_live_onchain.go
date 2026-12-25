package execution

import (
	"context"
	"errors"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (h *singleHost) sendOnChainSubmitIntent(ctx context.Context, bi runtime.BoundIntent, dispatchEpoch uint64, nowUs int64) error {
	nonce, exp, err := h.onchain.NextOrderNonce(nowUs, h.clockOffsetUs)
	if err != nil {
		if errors.Is(err, ErrClockDrift) {
			_ = h.triggerWatchdogHalt(ctx, "clock_drift", err.Error(), runtime.HaltClockDrift)
			return h.emitEngineOrderReject(bi, nowUs, "clock_drift")
		}
		return h.emitEngineOrderReject(bi, nowUs, err.Error())
	}
	h.nonces[h.cfg.Realm.VenueID] = nonce
	req := SubmitOrderReq{
		Realm: bi.Intent.Realm, InstrumentID: bi.Intent.InstrumentID,
		ClientOrderID: bi.ClientOrderID, Side: bi.Intent.Side, OrderType: bi.Intent.OrderType,
		TIF: bi.Intent.TIF, Qty: bi.Intent.Qty, LimitPrice: bi.Intent.LimitPrice,
		StopPrice: bi.Intent.StopPrice, MarkPrice: h.state.LastMarks()[bi.Intent.InstrumentID].Price,
		MaxSlippageBps: h.cfg.MaxSlippageBps, ReduceOnly: bi.Intent.ReduceOnly,
		LocateID: bi.Intent.LocateID, Nonce: nonce, ExpiresAfterMs: exp,
	}
	tx, err := h.ports.Signed.PrepareAndSignOrder(req)
	if err != nil {
		return h.emitEngineOrderReject(bi, nowUs, err.Error())
	}
	key := h.interner.Intern(bi.Intent.InstrumentID, h.cfg.Boards[bi.Intent.InstrumentID])
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	pre := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: bi.Intent.Realm.String(), SleeveID: bi.Intent.SleeveID, IntentID: bi.Intent.IntentID,
		ClientOrderID: bi.ClientOrderID, DecisionTimeUs: nowUs, SubmittedAtUs: nowUs,
		Nonce: nonce, ExpiresAfterMs: exp, Side: encodeSideUint8(bi.Intent.Side),
		OrderType: encodeOrderTypeUint8(bi.Intent.OrderType), TIF: encodeTIFUint8(bi.Intent.TIF),
		ReduceOnly: bi.Intent.ReduceOnly, Qty: bi.Intent.Qty, LimitPrice: bi.Intent.LimitPrice,
		StopPrice: bi.Intent.StopPrice, LocateID: bi.Intent.LocateID,
	})
	if err := h.commitAndStepControl(pre, WALKindPreSubmit, spec.StateSigned); err != nil {
		return err
	}
	if h.state.IsHalted(h.cfg.Realm) || h.state.HaltEpoch() != dispatchEpoch {
		return h.emitEngineOrderReject(bi, h.nowUs(), "halted_before_send")
	}
	resp, berr := h.ports.Signed.BroadcastSigned(ctx, tx)
	for _, st := range buildBroadcastSubmitSteps(onchainOutcomeReq{
		realm: bi.Intent.Realm, sleeve: bi.Intent.SleeveID, cid: bi.ClientOrderID,
		key: key, nonce: nonce, nowUs: h.nowUs(), control: timeline.ControlSourceOperator,
	}, resp, berr) {
		if err := h.commitAndStepControl(st.fact, st.walKind, st.stateAfter); err != nil {
			return err
		}
	}
	return nil
}

func (h *singleHost) sendOnChainWorkingCancel(ctx context.Context, wo runtime.WorkingOrderView, key uint32, ts timeline.Timestamps) error {
	nonce, err := h.onchain.NextCancelNonce(ts.SourceAvailable, h.clockOffsetUs)
	if err != nil {
		_ = h.triggerWatchdogHalt(ctx, "clock_drift", err.Error(), runtime.HaltClockDrift)
		return nil
	}
	h.nonces[h.cfg.Realm.VenueID] = nonce
	tx, err := h.ports.Signed.PrepareAndSignCancel(CancelOrderReq{
		Realm: h.cfg.Realm, InstrumentID: wo.InstrumentID,
		ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID, Nonce: nonce,
	})
	if err != nil {
		return err
	}
	f := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
		CancelStage: timeline.CancelStageDispatched, CancelSticky: true, Nonce: nonce,
		RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
	})
	if err := h.commitAndStepControl(f, WALKindPreSubmit, spec.StateCancelSigned); err != nil {
		return err
	}
	_, berr := h.ports.Signed.BroadcastSigned(ctx, tx)
	if berr == nil {
		delete(h.cancelRetry, wo.ClientOrderID)
	}
	steps, needQ := buildBroadcastCancelSteps(onchainOutcomeReq{
		realm: wo.Realm, sleeve: wo.SleeveID, cid: wo.ClientOrderID,
		key: key, nonce: nonce, nowUs: ts.SourceAvailable, control: timeline.ControlSourceOperator,
	}, berr)
	if needQ {
		return h.reconcileCancelNotFound(ctx, wo, key, ts)
	}
	if berr != nil && !errors.Is(berr, ErrCancelRejected) {
		h.scheduleCancelRetry(wo.ClientOrderID, ts.SourceAvailable)
	}
	for _, st := range steps {
		if err := h.commitAndStepControl(st.fact, st.walKind, st.stateAfter); err != nil {
			return err
		}
	}
	return nil
}
