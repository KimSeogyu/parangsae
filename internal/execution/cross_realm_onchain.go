package execution

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type batchPrepReq struct {
	bi      runtime.BoundIntent
	nonce   uint64
	exp     uint64
	nowUs   int64
	onchain bool
}

type onchainROArgs struct {
	cid    string
	key    uint32
	px     fixed.Int128
	markPx fixed.Int128
}

func (h *groupHost) prepareSignedBatchStruct(p batchPrepReq) (groupBatchSubmit, bool, error) {
	bi := p.bi
	key := h.interner.Intern(bi.Intent.InstrumentID, "")
	req := SubmitOrderReq{
		Realm: bi.Intent.Realm, InstrumentID: bi.Intent.InstrumentID,
		ClientOrderID: bi.ClientOrderID, Side: bi.Intent.Side, OrderType: bi.Intent.OrderType,
		TIF: bi.Intent.TIF, Qty: bi.Intent.Qty, LimitPrice: bi.Intent.LimitPrice,
		StopPrice: bi.Intent.StopPrice, MarkPrice: h.state.LastMarks()[bi.Intent.InstrumentID].Price,
		MaxSlippageBps: h.doc.MaxSlippageBps, ReduceOnly: bi.Intent.ReduceOnly,
		LocateID: bi.Intent.LocateID, Nonce: p.nonce, ExpiresAfterMs: p.exp,
	}
	var tx SignedTx
	if p.onchain {
		var err error
		tx, err = h.ports[bi.Intent.Realm].Signed.PrepareAndSignOrder(req)
		if err != nil {
			return groupBatchSubmit{}, false, h.emitGroupReject(bi, p.nowUs, err.Error())
		}
	}
	ts := timeline.Timestamps{SourceEvent: p.nowUs, SourceAvailable: p.nowUs, LocalReceived: p.nowUs}
	pre := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: bi.Intent.Realm.String(), SleeveID: bi.Intent.SleeveID, IntentID: bi.Intent.IntentID,
		ClientOrderID: bi.ClientOrderID, DecisionTimeUs: p.nowUs, SubmittedAtUs: p.nowUs,
		Nonce: p.nonce, ExpiresAfterMs: p.exp, Side: encodeSideUint8(bi.Intent.Side),
		OrderType: encodeOrderTypeUint8(bi.Intent.OrderType), TIF: encodeTIFUint8(bi.Intent.TIF),
		ReduceOnly: bi.Intent.ReduceOnly, Qty: bi.Intent.Qty, LimitPrice: bi.Intent.LimitPrice,
		StopPrice: bi.Intent.StopPrice, LocateID: bi.Intent.LocateID,
	})
	if err := prevalidateStateFact(h.state, h.reg, pre); err != nil {
		return groupBatchSubmit{}, false, err
	}
	return groupBatchSubmit{bi: bi, key: key, pre: pre, req: req, tx: tx, nonce: p.nonce, epoch: h.state.HaltEpoch(), onchain: p.onchain}, true, nil
}

func (h *groupHost) commitBatchPreSubmits(batch []groupBatchSubmit) ([]groupBatchSubmit, error) {
	for i := range batch {
		it := &batch[i]
		r := it.bi.Intent.Realm
		h.ingestSeq++
		it.pre.TS.IngestSeq = h.ingestSeq
		preState := spec.StateDispatching
		if it.onchain {
			preState = spec.StateSigned
			h.onchain[r.VenueID].CommitNonce(it.nonce)
		}
		if it.nonce > h.nonces[r.VenueID] {
			h.nonces[r.VenueID] = it.nonce
		}
		rec, err := EncodeFactWALRecord(it.pre, WALTransition{Kind: WALKindPreSubmit, After: preState}, h.interner)
		if err != nil {
			return nil, err
		}
		if _, err := h.wal.Append(rec); err != nil {
			return nil, err
		}
	}
	return batch, nil
}

func (h *groupHost) sendOnChainGroupWorkingCancel(ctx context.Context, wo runtime.WorkingOrderView, nowUs int64) error {
	tr := h.onchain[wo.Realm.VenueID]
	nonce, err := tr.NextCancelNonce(nowUs, h.clockOffsets[wo.Realm])
	if err != nil {
		_ = h.latchRealmHalt(wo.Realm, runtime.HaltClockDrift, err.Error(), nowUs)
		return nil
	}
	h.nonces[wo.Realm.VenueID] = nonce
	tx, err := h.ports[wo.Realm].Signed.PrepareAndSignCancel(CancelOrderReq{
		Realm: wo.Realm, InstrumentID: wo.InstrumentID,
		ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID, Nonce: nonce,
	})
	if err != nil {
		return err
	}
	key := h.interner.Intern(wo.InstrumentID, "")
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
		CancelStage: timeline.CancelStageDispatched, CancelSticky: true, Nonce: nonce,
		RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
	})
	if err := h.commitAndStepControlFact(f, WALKindPreSubmit, spec.StateCancelSigned); err != nil {
		return err
	}
	_, berr := h.ports[wo.Realm].Signed.BroadcastSigned(ctx, tx)
	steps, needQ := buildBroadcastCancelSteps(onchainOutcomeReq{
		realm: wo.Realm, sleeve: wo.SleeveID, cid: wo.ClientOrderID,
		key: key, nonce: nonce, nowUs: nowUs, control: timeline.ControlSourceOperator,
	}, berr)
	if needQ {
		if rep, qerr := h.ports[wo.Realm].Exec.QueryOrder(ctx, QueryOrderReq{
			InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
			VenueOrderID: wo.VenueOrderID, SubmittedAtUs: wo.SubmittedAtUs,
		}); qerr == nil {
			return h.newStep2CtxForRealm(wo.Realm).applyOrderStatusReport(ctx, wo, rep)
		}
		steps, _ = buildBroadcastCancelSteps(onchainOutcomeReq{
			realm: wo.Realm, sleeve: wo.SleeveID, cid: wo.ClientOrderID,
			key: key, nonce: nonce, nowUs: nowUs, control: timeline.ControlSourceOperator,
		}, ErrOrderNotFound)
	}
	for _, st := range steps {
		if err := h.commitAndStepControlFact(st.fact, st.walKind, st.stateAfter); err != nil {
			return err
		}
	}
	return nil
}

func (h *groupHost) cancelAndConfirmOnChainBarrier(ctx context.Context, wo runtime.WorkingOrderView, nowUs int64) error {
	if err := h.sendOnChainGroupWorkingCancel(ctx, wo, nowUs); err != nil {
		return err
	}
	rep, qerr := h.ports[wo.Realm].Exec.QueryOrder(ctx, QueryOrderReq{
		InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
		VenueOrderID: wo.VenueOrderID, SubmittedAtUs: wo.SubmittedAtUs,
	})
	if qerr == nil {
		return h.newStep2CtxForRealm(wo.Realm).applyOrderStatusReport(ctx, wo, rep)
	}
	return nil
}

func (h *groupHost) submitOnChainReduceOnly(ctx context.Context, r reduceOnlyReq, signed SignedOrderPort, a onchainROArgs) (string, bool, error) {
	tr := h.onchain[r.leg.Realm.VenueID]
	nonce, exp, err := tr.NextOrderNonce(r.nowUs, h.clockOffsets[r.leg.Realm])
	if err != nil {
		_ = h.latchRealmHalt(r.leg.Realm, runtime.HaltClockDrift, err.Error(), r.nowUs)
		return a.cid, true, err
	}
	h.nonces[r.leg.Realm.VenueID] = nonce
	req := SubmitOrderReq{
		Realm: r.leg.Realm, InstrumentID: r.leg.InstrumentID, ClientOrderID: a.cid,
		Side: r.side, OrderType: spec.OrderLimit, TIF: spec.TIFIOC, Qty: r.qty,
		LimitPrice: a.px, MarkPrice: a.markPx, MaxSlippageBps: r.slip, ReduceOnly: true,
		Nonce: nonce, ExpiresAfterMs: exp,
	}
	tx, err := signed.PrepareAndSignOrder(req)
	if err != nil {
		return a.cid, true, err
	}
	ts := timeline.Timestamps{SourceEvent: r.nowUs, SourceAvailable: r.nowUs, LocalReceived: r.nowUs}
	pre := timeline.NewControlFact(ts, timeline.FactExternalOrderSubmitted, a.key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: r.leg.Realm.String(), SleeveID: r.leg.SleeveID, ClientOrderID: a.cid,
		Side: encodeSideUint8(r.side), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFIOC),
		ReduceOnly: true, Qty: r.qty, LimitPrice: a.px, SubmittedAtUs: r.nowUs, Nonce: nonce, ExpiresAfterMs: exp,
	})
	if err := h.commitAndStepControlFact(pre, WALKindPreSubmit, spec.StateSigned); err != nil {
		return a.cid, true, err
	}
	resp, berr := signed.BroadcastSigned(ctx, tx)
	if berr != nil {
		unk, rerr := h.recordDeleverageSubmitError(submitErrArgs{leg: r.leg, key: a.key, cid: a.cid, err: berr, nowUs: r.nowUs})
		return a.cid, unk, rerr
	}
	bf := timeline.NewControlFact(ts, timeline.FactOrderBroadcastAccepted, a.key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, RealmKey: r.leg.Realm.String(),
		SleeveID: r.leg.SleeveID, ClientOrderID: a.cid, Nonce: nonce,
	})
	if err := h.commitAndStepControlFact(bf, WALKindEvent, spec.StateSubmitted); err != nil {
		return a.cid, true, err
	}
	unk, rerr := h.reconcileReduceOnlyResp(ctx, roRespArgs{leg: r.leg, key: a.key, cid: a.cid, resp: resp, nowUs: r.nowUs})
	return a.cid, unk, rerr
}

func verifyGroupWALFlatForDissolve(a groupFlatCheckArgs, snap RealmSnapshot) error {
	segs, err := ListRotatedSegments(RealmWALDir(a.groupDir), "group")
	if err != nil {
		return err
	}
	walPath := HedgeGroupWALPath(a.groupDir)
	_, walErr := os.Lstat(walPath)
	if len(segs) == 0 && errors.Is(walErr, os.ErrNotExist) {
		return nil
	} else if walErr != nil && !errors.Is(walErr, os.ErrNotExist) {
		return walErr
	}
	recs, err := readWALRecordsAfterWithPrefix(a.groupDir, "group", walPath, snap.SnapshotWALSeq)
	if err != nil {
		return err
	}
	if len(recs) == 0 {
		return nil
	}
	interner := spec.NewMutableInternerFrom(nil)
	RestoreInternerFromEntries(interner, snap.InternedInstruments)
	reg, err := loadConfigRegistry(a.cfg.SpecDir, a.cfg.Registry)
	if err != nil {
		return err
	}
	st, _, err := restoreOfflineGroupState(groupWALFlattenReq{
		groupDir: a.groupDir, reg: reg, doc: a.doc, realms: a.realms,
	}, interner, snap, recs)
	if err != nil {
		return err
	}
	if len(st.WorkingOrders()) > 0 {
		return UsageError(fmt.Sprintf("cannot dissolve %s: uncompacted WAL has %d working/unknown order(s)", a.doc.HedgeGroupID, len(st.WorkingOrders())))
	}
	postSnap, err := st.Snapshot()
	if err != nil {
		return err
	}
	outSnap := RealmSnapshot{WorkingOrders: postSnap.WorkingOrders, Accounts: postSnap.Accounts}
	if !isSnapshotFlat(outSnap) {
		return UsageError(fmt.Sprintf("cannot dissolve %s: uncompacted WAL has non-flat positions or orders", a.doc.HedgeGroupID))
	}
	return nil
}

func (h *groupHost) pollAckedOrdersViaREST(ctx context.Context, r spec.Realm, exec ExecutionPort, s2 *Step2Context) error {
	for _, wo := range h.state.WorkingOrders() {
		if wo.Realm != r || (wo.State != spec.StateAcked && wo.State != spec.StatePartialFill) {
			continue
		}
		rep, err := exec.QueryOrder(ctx, QueryOrderReq{
			InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
			VenueOrderID: wo.VenueOrderID, SubmittedAtUs: wo.SubmittedAtUs,
		})
		if err != nil {
			if !errors.Is(err, ErrOrderNotFound) {
				return err
			}
			continue
		}
		if err := s2.applyOrderStatusReport(ctx, wo, rep); err != nil {
			return err
		}
	}
	return nil
}

func (h *groupHost) newStep2CtxForRealm(r spec.Realm) *Step2Context {
	return &Step2Context{
		Realm: r, State: h.state, WAL: h.wal, Interner: h.interner, Registry: h.reg,
		Exec: h.ports[r].Exec, Signed: h.ports[r].Signed, OnChain: h.onchain[r.VenueID],
		AlertSink: h.cfg.AlertSink, Universe: legIDs(legsByRealm(h.doc)[r]),
		CashTolerance: h.cfg.CashTolerance, LastReconciledLedgerUs: h.lastReconcile,
		PollTimeout: h.cfg.PollTimeout, ClockOffsetUs: h.clockOffsets[r],
		PositionRules: h.cfg.PositionRiskRules, NowFn: h.nowFn, OnLedgerFact: h.observeFactSideEffects,
	}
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
