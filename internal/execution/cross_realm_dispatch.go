package execution

import (
	"context"
	"errors"
	"sync"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type groupBatchSubmit struct {
	bi    runtime.BoundIntent
	key   uint32
	pre   timeline.Fact
	nonce uint64
	epoch uint64
}

type groupSubmitResult struct {
	item groupBatchSubmit
	resp SubmitOrderResp
	err  error
}

func (h *groupHost) dispatchGroupIntents(ctx context.Context, intents []runtime.BoundIntent) error {
	for _, bi := range intents {
		if bi.Intent.Action == runtime.IntentCancel {
			if err := h.dispatchGroupCancel(ctx, bi); err != nil {
				return err
			}
		}
	}
	batch, err := h.prepareGroupSubmitBatch(ctx, intents)
	if err != nil {
		return err
	}
	if len(batch) == 0 {
		return nil
	}
	if err := h.wal.FlushAndSync(); err != nil {
		return err
	}
	active, err := h.stepGroupPreSubmits(batch)
	if err != nil || len(active) == 0 {
		return err
	}
	return h.fanOutAndReconcileBatch(ctx, active)
}

func (h *groupHost) prepareGroupSubmitBatch(ctx context.Context, intents []runtime.BoundIntent) ([]groupBatchSubmit, error) {
	var batch []groupBatchSubmit
	nowUs := h.nowFn()
	for _, bi := range intents {
		if bi.Intent.Action != runtime.IntentSubmit {
			continue
		}
		item, ok, err := h.validateAndStageSubmit(ctx, bi, nowUs)
		if err != nil {
			return nil, err
		}
		if ok {
			batch = append(batch, item)
		}
	}
	return batch, nil
}

func (h *groupHost) validateAndStageSubmit(ctx context.Context, bi runtime.BoundIntent, nowUs int64) (groupBatchSubmit, bool, error) {
	if !bi.Intent.ReduceOnly {
		ok, err := h.checkSubmitAllowed(ctx, bi, nowUs)
		if err != nil || !ok {
			return groupBatchSubmit{}, false, err
		}
	}
	return h.appendGroupPreSubmit(bi, nowUs)
}

func (h *groupHost) checkSubmitAllowed(ctx context.Context, bi runtime.BoundIntent, nowUs int64) (bool, error) {
	leg, found := h.findLegConfig(bi.Intent.Realm, bi.Intent.InstrumentID)
	if found && h.isEntryBlockedByCoordinator(leg) {
		return false, h.emitGroupReject(bi, nowUs, "coord_entry_blocked")
	}
	if h.state.IsHalted(bi.Intent.Realm) {
		return false, h.emitGroupReject(bi, nowUs, "halted_before_send")
	}
	if err := CheckDiskFree(h.groupDir, 0); err != nil {
		_ = h.emitGroupReject(bi, nowUs, "disk_space_low")
		if errors.Is(err, ErrDiskFull) {
			return false, h.latchRealmHalt(bi.Intent.Realm, runtime.HaltManual, err.Error(), nowUs)
		}
		return false, err
	}
	if mc := h.metaCaches[bi.Intent.Realm]; mc != nil {
		if err := mc.EnsureDynamicSpecOK(ctx, bi.Intent.InstrumentID, "", nowUs); err != nil {
			return false, h.emitGroupReject(bi, nowUs, err.Error())
		}
	}
	return true, nil
}

func (h *groupHost) appendGroupPreSubmit(bi runtime.BoundIntent, nowUs int64) (groupBatchSubmit, bool, error) {
	key := h.interner.Intern(bi.Intent.InstrumentID, "")
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	h.nonces[bi.Intent.Realm.VenueID]++
	nonce := h.nonces[bi.Intent.Realm.VenueID]
	h.ingestSeq++
	ts.IngestSeq = h.ingestSeq
	pre := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: bi.Intent.Realm.String(), SleeveID: bi.Intent.SleeveID, IntentID: bi.Intent.IntentID,
		ClientOrderID: bi.ClientOrderID, DecisionTimeUs: nowUs, SubmittedAtUs: nowUs, Nonce: nonce,
		Side: encodeSideUint8(bi.Intent.Side), OrderType: encodeOrderTypeUint8(bi.Intent.OrderType), TIF: encodeTIFUint8(bi.Intent.TIF),
		ReduceOnly: bi.Intent.ReduceOnly, Qty: bi.Intent.Qty, LimitPrice: bi.Intent.LimitPrice,
		StopPrice: bi.Intent.StopPrice, LocateID: bi.Intent.LocateID,
	})
	if err := prevalidateStateFact(h.state, pre); err != nil {
		return groupBatchSubmit{}, false, err
	}
	rec, err := EncodeFactWALRecord(pre, WALTransition{Kind: WALKindPreSubmit, After: spec.StateDispatching}, h.interner)
	if err != nil {
		return groupBatchSubmit{}, false, err
	}
	if _, err := h.wal.Append(rec); err != nil {
		return groupBatchSubmit{}, false, err
	}
	return groupBatchSubmit{bi: bi, key: key, pre: pre, nonce: nonce, epoch: h.state.HaltEpoch()}, true, nil
}

func (h *groupHost) stepGroupPreSubmits(batch []groupBatchSubmit) ([]groupBatchSubmit, error) {
	active := make([]groupBatchSubmit, 0, len(batch))
	for _, item := range batch {
		if _, err := runtime.Step(h.state, item.pre); err != nil {
			return nil, err
		}
		halted := h.state.IsHalted(item.bi.Intent.Realm) || h.state.HaltEpoch() != item.epoch
		if halted && !item.bi.Intent.ReduceOnly {
			if err := h.emitGroupReject(item.bi, h.nowFn(), "halted_before_send"); err != nil {
				return nil, err
			}
			continue
		}
		active = append(active, item)
	}
	return active, nil
}

func (h *groupHost) fanOutAndReconcileBatch(ctx context.Context, active []groupBatchSubmit) error {
	results := make([]groupSubmitResult, len(active))
	var wg sync.WaitGroup
	for i, item := range active {
		ports := h.ports[item.bi.Intent.Realm]
		markPx := h.state.LastMarks()[item.bi.Intent.InstrumentID].Price
		slip := h.doc.MaxSlippageBps
		wg.Add(1)
		go func(idx int, it groupBatchSubmit, p VenuePorts) {
			defer wg.Done()
			req := SubmitOrderReq{
				Realm: it.bi.Intent.Realm, InstrumentID: it.bi.Intent.InstrumentID,
				ClientOrderID: it.bi.ClientOrderID, Side: it.bi.Intent.Side, OrderType: it.bi.Intent.OrderType,
				TIF: it.bi.Intent.TIF, Qty: it.bi.Intent.Qty, LimitPrice: it.bi.Intent.LimitPrice,
				StopPrice: it.bi.Intent.StopPrice, MarkPrice: markPx, MaxSlippageBps: slip,
				ReduceOnly: it.bi.Intent.ReduceOnly, LocateID: it.bi.Intent.LocateID, Nonce: it.nonce,
			}
			resp, err := p.Exec.SubmitOrder(ctx, req)
			results[idx] = groupSubmitResult{item: it, resp: resp, err: err}
		}(i, item, ports)
	}
	wg.Wait()
	for _, res := range results {
		if err := h.handleGroupSubmitResp(res); err != nil {
			return err
		}
	}
	return nil
}

func (h *groupHost) handleGroupSubmitResp(res groupSubmitResult) error {
	nowUs := h.nowFn()
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	bi := res.item.bi
	if res.err != nil {
		if code, isRej := extractVenueRejectCode(res.err); isRej {
			f := timeline.NewControlFact(ts, timeline.FactOrderReject, res.item.key, timeline.ControlMeta{
				ControlSource: timeline.ControlSourceReconcile, RealmKey: bi.Intent.Realm.String(),
				SleeveID: bi.Intent.SleeveID, ClientOrderID: bi.ClientOrderID, ReasonCode: code,
			})
			return h.commitAndStepControlFact(f, WALKindEvent, spec.StateRejected)
		}
		f := timeline.NewControlFact(ts, timeline.FactOrderUnknown, res.item.key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
			RealmKey: bi.Intent.Realm.String(), SleeveID: bi.Intent.SleeveID, ClientOrderID: bi.ClientOrderID,
		})
		return h.commitAndStepControlFact(f, WALKindEvent, spec.StateUnknownSubmit)
	}
	if res.resp.VenueOrderID != "" {
		f := timeline.NewControlFact(ts, timeline.FactOrderAck, res.item.key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: bi.Intent.Realm.String(),
			SleeveID: bi.Intent.SleeveID, ClientOrderID: bi.ClientOrderID, VenueOrderID: res.resp.VenueOrderID,
		})
		return h.commitAndStepControlFact(f, WALKindEvent, spec.StateAcked)
	}
	return nil
}

func (h *groupHost) emitGroupReject(bi runtime.BoundIntent, nowUs int64, reason string) error {
	key := h.interner.Intern(bi.Intent.InstrumentID, "")
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactOrderReject, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceBackpressure, ReasonCode: reason,
		RealmKey: bi.Intent.Realm.String(), SleeveID: bi.Intent.SleeveID,
		IntentID: bi.Intent.IntentID, ClientOrderID: bi.ClientOrderID,
	})
	return h.commitAndStepControlFact(f, WALKindEvent, spec.StateRejected)
}

func (h *groupHost) dispatchGroupCancel(ctx context.Context, bi runtime.BoundIntent) error {
	targetCID := bi.Intent.TargetClientOrderID
	if targetCID == "" {
		targetCID = bi.ClientOrderID
	}
	wo, ok := h.state.OrderIncludingTerminal(targetCID)
	if !ok || isTerminalState(wo.State) {
		return nil
	}
	nowUs := h.nowFn()
	if wo.State != spec.StateAcked && wo.State != spec.StatePartialFill {
		key := h.interner.Intern(wo.InstrumentID, "")
		ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
		f := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
			CancelStage: timeline.CancelStageLatched, CancelSticky: true,
			RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
		})
		return h.commitAndStepControlFact(f, WALKindEvent, wo.State)
	}
	return h.sendGroupWorkingCancel(ctx, wo, nowUs)
}

func (h *groupHost) sendGroupWorkingCancel(ctx context.Context, wo runtime.WorkingOrderView, nowUs int64) error {
	key := h.interner.Intern(wo.InstrumentID, "")
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
		CancelStage: timeline.CancelStageDispatched, CancelSticky: true,
		RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
	})
	if err := h.commitAndStepControlFact(f, WALKindPreSubmit, spec.StateCancelPending); err != nil {
		return err
	}
	h.nonces[wo.Realm.VenueID]++
	err := h.ports[wo.Realm].Exec.CancelOrder(ctx, CancelOrderReq{
		Realm: wo.Realm, InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
		VenueOrderID: wo.VenueOrderID, Nonce: h.nonces[wo.Realm.VenueID],
	})
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrCancelRejected) {
		rf := timeline.NewControlFact(ts, timeline.FactOrderCancelReject, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: wo.Realm.String(),
			SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID, ReasonCode: err.Error(),
		})
		return h.commitAndStepControlFact(rf, WALKindEvent, spec.StateAcked)
	}
	if errors.Is(err, ErrOrderNotFound) {
		rep, qerr := h.ports[wo.Realm].Exec.QueryOrder(ctx, QueryOrderReq{
			InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
			VenueOrderID: wo.VenueOrderID, SubmittedAtUs: wo.SubmittedAtUs,
		})
		if qerr == nil {
			return h.newStep2CtxForRealm(wo.Realm).applyOrderStatusReport(ctx, wo, rep)
		}
	}
	uf := timeline.NewControlFact(ts, timeline.FactOrderUnknown, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
		RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
	})
	return h.commitAndStepControlFact(uf, WALKindEvent, spec.StateUnknownCancel)
}

func (h *groupHost) findLegConfig(r spec.Realm, id spec.InstrumentID) (HedgeGroupLegConfig, bool) {
	for _, leg := range h.doc.Legs {
		if leg.Realm == r && leg.InstrumentID == id {
			return leg, true
		}
	}
	return HedgeGroupLegConfig{}, false
}

func extractVenueRejectCode(err error) (string, bool) {
	var rej *VenueRejectError
	if errors.As(err, &rej) {
		if rej.Code != "" {
			return rej.Code, true
		}
		return ErrOrderRejected.Error(), true
	}
	if errors.Is(err, ErrOrderRejected) {
		return ErrOrderRejected.Error(), true
	}
	return "", false
}
