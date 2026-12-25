package execution

import (
	"context"
	"errors"
	"time"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type cancelRetryState struct {
	attempts    int
	nextRetryUs int64
}

func (h *singleHost) runLoop(ctx context.Context) error {
	pollDur := h.cfg.PollInterval
	if pollDur <= 0 {
		pollDur = 500 * time.Millisecond
	}
	if h.cfg.Once || h.ports.Feed == nil {
		return h.drainOnce(ctx)
	}
	feedCh, errCh := h.ports.Feed.Stream(ctx)
	ticker := time.NewTicker(pollDur)
	defer ticker.Stop()
	return streamFeedLoop(ctx, streamLoopOpts{
		feedCh: feedCh, errCh: &errCh, tick: ticker.C,
		onErr:  func(err error) { _ = h.triggerWatchdogHalt(ctx, "feed_stream_error", err.Error(), runtime.HaltManual) },
		onEv:   func(ev FeedEvent) error { return h.processFeedEvent(ctx, ev) },
		onTick: func() error { return h.runPeriodicMaintenance(ctx) },
	})
}

func (h *singleHost) drainOnce(ctx context.Context) error {
	if h.ports.Feed != nil {
		feedCh, errCh := h.ports.Feed.Stream(ctx)
		if err := drainStreamChannel(ctx, feedCh, errCh, func(ev FeedEvent) error {
			return h.processFeedEvent(ctx, ev)
		}); err != nil {
			return err
		}
	}
	return h.runPeriodicMaintenance(ctx)
}

func (h *singleHost) runPeriodicMaintenance(ctx context.Context) error {
	nowUs := h.nowUs()
	if err := h.pollActiveOrders(ctx); err != nil {
		return err
	}
	if err := h.pollDowntimeLedger(ctx); err != nil {
		return err
	}
	if err := h.processCancelRetries(ctx, nowUs); err != nil {
		return err
	}
	if h.ports.ScheduleCancel != nil && !h.state.IsHalted(h.cfg.Realm) {
		_ = h.ports.ScheduleCancel.ScheduleCancel(ctx, h.cfg.Universe, 10_000)
	}
	if err := h.evaluatePostFeedSafety(ctx, nowUs); err != nil {
		return err
	}
	return h.maybeCompact(nowUs)
}

func (h *singleHost) dispatchStepIntents(intents []runtime.BoundIntent) error {
	for _, bi := range intents {
		if bi.Intent.Action == runtime.IntentCancel {
			if err := h.dispatchCancelIntent(context.Background(), bi); err != nil {
				return err
			}
		}
	}
	for _, bi := range intents {
		if bi.Intent.Action == runtime.IntentSubmit {
			if err := h.dispatchSubmitIntent(context.Background(), bi); err != nil {
				return err
			}
		}
	}
	return nil
}

const maxOutboundSubmits = 64

func (h *singleHost) dispatchSubmitIntent(ctx context.Context, bi runtime.BoundIntent) error {
	nowUs := h.nowUs()
	if !bi.Intent.ReduceOnly {
		if err := CheckDiskFree(h.realmDir, 0); err != nil {
			_ = h.emitEngineOrderReject(bi, nowUs, "disk_space_low")
			if errors.Is(err, ErrDiskFull) {
				return h.triggerWatchdogHalt(ctx, "disk_space_low", err.Error(), runtime.HaltManual)
			}
			return err
		}
		if len(h.state.WorkingOrders()) >= maxOutboundSubmits {
			return h.emitEngineOrderReject(bi, nowUs, "outbound_queue_full")
		}
	}
	if h.cfg.SelectsByFilings && h.metaCache != nil {
		if err := h.metaCache.EnsureDynamicSpecOK(ctx, bi.Intent.InstrumentID, h.cfg.Boards[bi.Intent.InstrumentID], nowUs); err != nil {
			return h.emitEngineOrderReject(bi, nowUs, err.Error())
		}
	}
	dispatchEpoch := h.state.HaltEpoch()
	if h.state.IsHalted(h.cfg.Realm) {
		return h.emitEngineOrderReject(bi, nowUs, "halted_before_send")
	}
	return h.sendSubmitIntent(ctx, bi, dispatchEpoch, nowUs)
}

func (h *singleHost) sendSubmitIntent(ctx context.Context, bi runtime.BoundIntent, dispatchEpoch uint64, nowUs int64) error {
	key := h.interner.Intern(bi.Intent.InstrumentID, h.cfg.Boards[bi.Intent.InstrumentID])
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	h.nonces[h.cfg.Realm.VenueID]++
	nonce := h.nonces[h.cfg.Realm.VenueID]
	pre := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: bi.Intent.Realm.String(), SleeveID: bi.Intent.SleeveID, IntentID: bi.Intent.IntentID,
		ClientOrderID: bi.ClientOrderID, DecisionTimeUs: nowUs, SubmittedAtUs: nowUs, Nonce: nonce,
		Side: encodeSideUint8(bi.Intent.Side), OrderType: encodeOrderTypeUint8(bi.Intent.OrderType), TIF: encodeTIFUint8(bi.Intent.TIF),
		ReduceOnly: bi.Intent.ReduceOnly, Qty: bi.Intent.Qty, LimitPrice: bi.Intent.LimitPrice,
		StopPrice: bi.Intent.StopPrice, LocateID: bi.Intent.LocateID,
	})
	if err := h.commitAndStepControl(pre, WALKindPreSubmit, spec.StateDispatching); err != nil {
		return err
	}
	if h.state.IsHalted(h.cfg.Realm) || h.state.HaltEpoch() != dispatchEpoch {
		return h.emitEngineOrderReject(bi, h.nowUs(), "halted_before_send")
	}
	resp, err := h.execSubmitOnPort(ctx, bi, nonce)
	return h.handleSubmitResponse(bi, key, resp, err)
}

func (h *singleHost) execSubmitOnPort(ctx context.Context, bi runtime.BoundIntent, nonce uint64) (SubmitOrderResp, error) {
	req := SubmitOrderReq{
		Realm: bi.Intent.Realm, InstrumentID: bi.Intent.InstrumentID,
		ClientOrderID: bi.ClientOrderID, Side: bi.Intent.Side, OrderType: bi.Intent.OrderType,
		TIF: bi.Intent.TIF, Qty: bi.Intent.Qty, LimitPrice: bi.Intent.LimitPrice,
		StopPrice: bi.Intent.StopPrice, MarkPrice: h.state.LastMarks()[bi.Intent.InstrumentID].Price,
		MaxSlippageBps: h.cfg.MaxSlippageBps, ReduceOnly: bi.Intent.ReduceOnly,
		LocateID: bi.Intent.LocateID, Nonce: nonce,
	}
	if h.ports.Signed != nil {
		tx, err := h.ports.Signed.PrepareAndSignOrder(req)
		if err != nil {
			return SubmitOrderResp{}, err
		}
		nowUs := h.nowUs()
		ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
		key := h.interner.Intern(bi.Intent.InstrumentID, "")
		signedFact := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
			RealmKey: bi.Intent.Realm.String(), SleeveID: bi.Intent.SleeveID,
			ClientOrderID: bi.ClientOrderID, Nonce: nonce, ExpiresAfterMs: tx.ExpiresAfterMs,
		})
		_ = h.commitAndStepControl(signedFact, WALKindPreSubmit, spec.StateSigned)
		return h.ports.Signed.BroadcastSigned(ctx, tx)
	}
	return h.ports.Exec.SubmitOrder(ctx, req)
}

func (h *singleHost) handleSubmitResponse(bi runtime.BoundIntent, key uint32, resp SubmitOrderResp, err error) error {
	nowUs := h.nowUs()
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	if err != nil {
		var rej *VenueRejectError
		if errors.As(err, &rej) || errors.Is(err, ErrOrderRejected) {
			reason := ErrOrderRejected.Error()
			if rej != nil && rej.Code != "" {
				reason = rej.Code
			}
			f := timeline.NewControlFact(ts, timeline.FactOrderReject, key, timeline.ControlMeta{
				ControlSource: timeline.ControlSourceReconcile, RealmKey: bi.Intent.Realm.String(),
				SleeveID: bi.Intent.SleeveID, ClientOrderID: bi.ClientOrderID, ReasonCode: reason,
			})
			return h.commitAndStepControl(f, WALKindEvent, spec.StateRejected)
		}
		f := timeline.NewControlFact(ts, timeline.FactOrderUnknown, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
			RealmKey: bi.Intent.Realm.String(), SleeveID: bi.Intent.SleeveID, ClientOrderID: bi.ClientOrderID,
		})
		return h.commitAndStepControl(f, WALKindEvent, spec.StateUnknownSubmit)
	}
	if resp.VenueOrderID != "" {
		f := timeline.NewControlFact(ts, timeline.FactOrderAck, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: bi.Intent.Realm.String(),
			SleeveID: bi.Intent.SleeveID, ClientOrderID: bi.ClientOrderID, VenueOrderID: resp.VenueOrderID,
		})
		return h.commitAndStepControl(f, WALKindEvent, spec.StateAcked)
	}
	return nil
}

func (h *singleHost) emitEngineOrderReject(bi runtime.BoundIntent, nowUs int64, reason string) error {
	key := h.interner.Intern(bi.Intent.InstrumentID, "")
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactOrderReject, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceBackpressure, ReasonCode: reason,
		RealmKey: bi.Intent.Realm.String(), SleeveID: bi.Intent.SleeveID,
		IntentID: bi.Intent.IntentID, ClientOrderID: bi.ClientOrderID,
	})
	return h.commitAndStepControl(f, WALKindEvent, spec.StateRejected)
}

func (h *singleHost) dispatchCancelIntent(ctx context.Context, bi runtime.BoundIntent) error {
	targetCID := bi.Intent.TargetClientOrderID
	if targetCID == "" {
		targetCID = bi.ClientOrderID
	}
	wo, ok := h.state.OrderIncludingTerminal(targetCID)
	if !ok || isTerminalState(wo.State) {
		return nil
	}
	nowUs := h.nowUs()
	key := h.interner.Intern(wo.InstrumentID, "")
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	switch wo.State {
	case spec.StateDispatching, spec.StateSigned, spec.StateSubmitted, spec.StateUnknownSubmit, spec.StateUnknownCancel:
		f := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
			CancelStage: timeline.CancelStageLatched, CancelSticky: true,
			RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
		})
		return h.commitAndStepControl(f, WALKindEvent, wo.State)
	case spec.StateAcked, spec.StatePartialFill:
		return h.sendWorkingCancel(ctx, wo, key, ts)
	default:
		return nil
	}
}

func (h *singleHost) sendWorkingCancel(ctx context.Context, wo runtime.WorkingOrderView, key uint32, ts timeline.Timestamps) error {
	f := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
		CancelStage: timeline.CancelStageDispatched, CancelSticky: true,
		RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
	})
	if err := h.commitAndStepControl(f, WALKindPreSubmit, spec.StateCancelPending); err != nil {
		return err
	}
	err := h.execCancelOnPort(ctx, wo)
	if err == nil {
		delete(h.cancelRetry, wo.ClientOrderID)
		return nil
	}
	if errors.Is(err, ErrCancelRejected) {
		rf := timeline.NewControlFact(ts, timeline.FactOrderCancelReject, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: wo.Realm.String(),
			SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID, ReasonCode: err.Error(),
		})
		return h.commitAndStepControl(rf, WALKindEvent, spec.StateAcked)
	}
	if errors.Is(err, ErrOrderNotFound) {
		return h.reconcileCancelNotFound(ctx, wo, key, ts)
	}
	h.scheduleCancelRetry(wo.ClientOrderID, ts.SourceAvailable)
	uf := timeline.NewControlFact(ts, timeline.FactOrderUnknown, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
		RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
	})
	return h.commitAndStepControl(uf, WALKindEvent, spec.StateUnknownCancel)
}

func (h *singleHost) execCancelOnPort(ctx context.Context, wo runtime.WorkingOrderView) error {
	h.nonces[h.cfg.Realm.VenueID]++
	req := CancelOrderReq{
		Realm: h.cfg.Realm, InstrumentID: wo.InstrumentID,
		ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID, Nonce: h.nonces[h.cfg.Realm.VenueID],
	}
	if h.ports.Signed != nil {
		tx, err := h.ports.Signed.PrepareAndSignCancel(req)
		if err != nil {
			return err
		}
		_, err = h.ports.Signed.BroadcastSigned(ctx, tx)
		return err
	}
	return h.ports.Exec.CancelOrder(ctx, req)
}
