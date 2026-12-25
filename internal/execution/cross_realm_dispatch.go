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
	bi      runtime.BoundIntent
	key     uint32
	pre     timeline.Fact
	req     SubmitOrderReq
	tx      SignedTx
	nonce   uint64
	epoch   uint64
	onchain bool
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
	pendingNonce := make(map[spec.VenueID]uint64)
	for _, bi := range intents {
		if bi.Intent.Action != runtime.IntentSubmit {
			continue
		}
		item, ok, err := h.validateAndSignBatchItem(ctx, bi, nowUs, pendingNonce)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, nil
		}
		batch = append(batch, item)
	}
	return h.commitBatchPreSubmits(batch)
}

func (h *groupHost) validateAndSignBatchItem(ctx context.Context, bi runtime.BoundIntent, nowUs int64, pendingNonce map[spec.VenueID]uint64) (groupBatchSubmit, bool, error) {
	if !bi.Intent.ReduceOnly {
		ok, err := h.checkSubmitAllowed(ctx, bi, nowUs)
		if err != nil || !ok {
			return groupBatchSubmit{}, false, err
		}
	}
	r := bi.Intent.Realm
	onchain := h.ports[r].Signed != nil && IsOnChainCLOBVenue(h.reg, r.VenueID) && h.onchain[r.VenueID] != nil
	var nonce, exp uint64
	if onchain {
		var err error
		nonce, exp, err = h.onchain[r.VenueID].PeekNextOrderNonce(nowUs, h.clockOffsets[r], pendingNonce[r.VenueID])
		if err != nil {
			if errors.Is(err, ErrClockDrift) {
				_ = h.latchRealmHalt(r, runtime.HaltClockDrift, err.Error(), nowUs)
				h.coord.EntryHalted = true
				h.coord.EntryHaltReason = "clock_drift"
				sendAlert(ctx, h.cfg.AlertSink, AlertEvent{
					Severity: "CRITICAL", Code: "clock_drift", Message: err.Error(),
					Realm: r, HedgeGroupID: h.doc.HedgeGroupID, AvailUs: nowUs,
					Correlation: spec.CorrelationEnvelope{Realm: r},
				})
				_ = h.persistCoordIfChanged(nowUs)
				_ = h.emitGroupReject(bi, nowUs, "clock_drift")
				return groupBatchSubmit{}, false, nil
			}
			return groupBatchSubmit{}, false, h.emitGroupReject(bi, nowUs, err.Error())
		}
		pendingNonce[r.VenueID] = nonce
	} else {
		prev := max(h.nonces[r.VenueID], pendingNonce[r.VenueID])
		nonce = prev + 1
		pendingNonce[r.VenueID] = nonce
	}
	return h.prepareSignedBatchStruct(batchPrepReq{bi: bi, nonce: nonce, exp: exp, nowUs: nowUs, onchain: onchain})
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
		wg.Add(1)
		go func(idx int, it groupBatchSubmit, p VenuePorts) {
			defer wg.Done()
			if it.onchain {
				resp, err := p.Signed.BroadcastSigned(ctx, it.tx)
				results[idx] = groupSubmitResult{item: it, resp: resp, err: err}
				return
			}
			resp, err := p.Exec.SubmitOrder(ctx, it.req)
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
	bi := res.item.bi
	if res.item.onchain {
		for _, st := range buildBroadcastSubmitSteps(onchainOutcomeReq{
			realm: bi.Intent.Realm, sleeve: bi.Intent.SleeveID, cid: bi.ClientOrderID,
			key: res.item.key, nonce: res.item.nonce, nowUs: nowUs, control: timeline.ControlSourceOperator,
		}, res.resp, res.err) {
			if err := h.commitAndStepControlFact(st.fact, st.walKind, st.stateAfter); err != nil {
				return err
			}
		}
		return nil
	}
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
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
	if h.ports[wo.Realm].Signed != nil && IsOnChainCLOBVenue(h.reg, wo.Realm.VenueID) && h.onchain[wo.Realm.VenueID] != nil {
		return h.sendOnChainGroupWorkingCancel(ctx, wo, nowUs)
	}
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
