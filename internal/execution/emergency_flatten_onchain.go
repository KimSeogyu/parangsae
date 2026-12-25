package execution

import (
	"context"
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func waitFlattenInflight(ctx context.Context, fc flattenCtx) error {
	if fc.signed == nil || !IsOnChainCLOBVenue(fc.reg, fc.realm.VenueID) {
		return nil
	}
	return WaitInflightExpired(ctx, WaitInflightReq{
		NowFn: flattenNowFn(fc), ClockOffsetUs: fc.clockOffsetUs,
		Orders: fc.state.WorkingOrders(), Realm: fc.realm,
	})
}

func tryOnChainFlattenCancelOnce(ctx context.Context, fc flattenCtx, s2 *Step2Context, wo runtime.WorkingOrderView) (bool, error) {
	nowUs := flattenNowFn(fc)()
	nonce, err := fc.onchain.NextCancelNonce(nowUs, fc.clockOffsetUs)
	if err != nil {
		return true, err
	}
	tx, err := fc.signed.PrepareAndSignCancel(CancelOrderReq{
		Realm: fc.realm, InstrumentID: wo.InstrumentID,
		ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID, Nonce: nonce,
	})
	if err != nil {
		return true, err
	}
	key := fc.interner.Intern(wo.InstrumentID, "")
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceEmergencyFlatten, OrderAction: timeline.OrderActionCancel,
		CancelStage: timeline.CancelStageDispatched, CancelSticky: true, Nonce: nonce,
		RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
	})
	if err := commitFlattenFact(fc, f, WALKindPreSubmit, spec.StateCancelSigned); err != nil {
		return true, err
	}
	_, berr := fc.signed.BroadcastSigned(ctx, tx)
	steps, _ := buildBroadcastCancelSteps(onchainOutcomeReq{
		realm: fc.realm, sleeve: wo.SleeveID, cid: wo.ClientOrderID,
		key: key, nonce: nonce, nowUs: nowUs, control: timeline.ControlSourceEmergencyFlatten,
	}, berr)
	for _, st := range steps {
		if cerr := commitFlattenFact(fc, st.fact, st.walKind, st.stateAfter); cerr != nil {
			return true, cerr
		}
	}
	rep, qerr := fc.exec.QueryOrder(ctx, QueryOrderReq{
		InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
		VenueOrderID: wo.VenueOrderID, SubmittedAtUs: wo.SubmittedAtUs,
	})
	if qerr == nil {
		if applyErr := s2.applyOrderStatusReport(ctx, wo, rep); applyErr != nil {
			return true, applyErr
		}
		return isTerminalState(rep.State), nil
	}
	if berr == nil || errors.Is(berr, ErrOrderNotFound) {
		return false, qerr
	}
	return false, berr
}

func reconcileFlattenNonAckedOnce(ctx context.Context, fc flattenCtx, s2 *Step2Context, wo runtime.WorkingOrderView) (bool, runtime.WorkingOrderView, error) {
	rep, qerr := fc.exec.QueryOrder(ctx, QueryOrderReq{
		InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
		VenueOrderID: wo.VenueOrderID, SubmittedAtUs: wo.SubmittedAtUs,
	})
	if qerr == nil {
		if applyErr := s2.applyOrderStatusReport(ctx, wo, rep); applyErr != nil {
			return true, wo, applyErr
		}
		cur, ok := s2.lookupOrder(wo.SleeveID, wo.ClientOrderID)
		if !ok || isTerminalState(cur.State) {
			return true, cur, nil
		}
		if cur.State == spec.StateAcked || cur.State == spec.StatePartialFill {
			return false, cur, nil
		}
		return true, cur, fmt.Errorf("execution: order %s remained non-cancelable (%s)", cur.ClientOrderID, cur.State)
	}
	if errors.Is(qerr, ErrOrderNotFound) {
		return reconcileFlattenNotFound(ctx, fc, s2, wo)
	}
	return false, wo, qerr
}

func reconcileFlattenNotFound(ctx context.Context, fc flattenCtx, s2 *Step2Context, wo runtime.WorkingOrderView) (bool, runtime.WorkingOrderView, error) {
	if action, nextState, ok := classifyInflightOrder(wo.State); ok {
		nowUs := flattenNowFn(fc)()
		key := fc.interner.Intern(wo.InstrumentID, "")
		ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
		uf := timeline.NewControlFact(ts, timeline.FactOrderUnknown, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: action,
			RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID,
			ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
		})
		if cerr := commitFlattenFact(fc, uf, WALKindEvent, nextState); cerr != nil {
			return true, wo, cerr
		}
		cur, okCur := s2.lookupOrder(wo.SleeveID, wo.ClientOrderID)
		if !okCur || isTerminalState(cur.State) {
			return true, cur, nil
		}
		wo = cur
	}
	if wo.State == spec.StateUnknownSubmit || wo.State == spec.StateUnknownCancel {
		if herr := s2.handleQueryNotFound(ctx, wo); herr != nil {
			return true, wo, herr
		}
		cur, _ := s2.lookupOrder(wo.SleeveID, wo.ClientOrderID)
		return true, cur, nil
	}
	return false, wo, ErrOrderNotFound
}

func submitOnChainFlattenOrder(ctx context.Context, fc flattenCtx, a flattenOrderArgs, req SubmitOrderReq) error {
	nowFn := flattenNowFn(fc)
	s2 := &Step2Context{
		Realm: fc.realm, State: fc.state, WAL: fc.wal, Interner: fc.interner, Registry: fc.reg,
		Exec: fc.exec, Signed: fc.signed, OnChain: fc.onchain, AlertSink: fc.alert,
		Sleeves: fc.sleeves, ClockOffsetUs: fc.clockOffsetUs, NowFn: nowFn,
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			*a.seq++
			req.ClientOrderID = runtime.DeriveExternalClientOrderID(fc.realm, flattenSleeveID(fc.sleeveID), *a.seq)
		}
		done, err := attemptOnChainFlattenOnce(ctx, fc, s2, &req)
		if done {
			return err
		}
		lastErr = err
		if werr := WaitInflightExpired(ctx, WaitInflightReq{
			NowFn: nowFn, ClockOffsetUs: fc.clockOffsetUs, Orders: fc.state.WorkingOrders(), Realm: fc.realm,
		}); werr != nil {
			return werr
		}
		if resolved, rerr := checkOnChainFlattenQuery(ctx, s2, req); resolved || rerr != nil {
			return rerr
		}
	}
	return lastErr
}

func attemptOnChainFlattenOnce(ctx context.Context, fc flattenCtx, s2 *Step2Context, req *SubmitOrderReq) (bool, error) {
	nowUs := flattenNowFn(fc)()
	nonce, exp, err := fc.onchain.NextOrderNonce(nowUs, fc.clockOffsetUs)
	if err != nil {
		return true, err
	}
	req.Nonce, req.ExpiresAfterMs = nonce, exp
	tx, err := fc.signed.PrepareAndSignOrder(*req)
	if err != nil {
		return true, err
	}
	key := fc.interner.Intern(req.InstrumentID, "")
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	pre := timeline.NewControlFact(ts, timeline.FactExternalOrderSubmitted, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceEmergencyFlatten, OrderAction: timeline.OrderActionSubmit,
		RealmKey: fc.realm.String(), SleeveID: fc.sleeveID, ClientOrderID: req.ClientOrderID,
		Side: encodeSideUint8(req.Side), OrderType: encodeOrderTypeUint8(req.OrderType), TIF: encodeTIFUint8(req.TIF),
		ReduceOnly: true, Qty: req.Qty, LimitPrice: req.LimitPrice, SubmittedAtUs: nowUs,
		Nonce: nonce, ExpiresAfterMs: exp,
	})
	if err := commitFlattenFact(fc, pre, WALKindPreSubmit, spec.StateSigned); err != nil {
		return true, err
	}
	resp, berr := fc.signed.BroadcastSigned(ctx, tx)
	for _, st := range buildBroadcastSubmitSteps(onchainOutcomeReq{
		realm: fc.realm, sleeve: fc.sleeveID, cid: req.ClientOrderID, key: key,
		nonce: nonce, nowUs: nowUs, control: timeline.ControlSourceEmergencyFlatten,
	}, resp, berr) {
		if cerr := commitFlattenFact(fc, st.fact, st.walKind, st.stateAfter); cerr != nil {
			return true, cerr
		}
	}
	if _, isRej := isVenueOrderReject(berr); isRej {
		return true, berr
	}
	if berr == nil {
		return true, applyFlattenBroadcastQuery(ctx, s2, *req)
	}
	return false, berr
}

func applyFlattenBroadcastQuery(ctx context.Context, s2 *Step2Context, req SubmitOrderReq) error {
	wo, ok := s2.lookupOrder(req.ClientOrderID, req.ClientOrderID)
	if !ok {
		wo = s2.collectOrderByCID(req.ClientOrderID)
	}
	rep, qerr := s2.Exec.QueryOrder(ctx, QueryOrderReq{
		InstrumentID: req.InstrumentID, ClientOrderID: req.ClientOrderID, SubmittedAtUs: s2.nowUs(),
	})
	if qerr == nil && wo.ClientOrderID != "" {
		return s2.applyOrderStatusReport(ctx, wo, rep)
	}
	return nil
}

func checkOnChainFlattenQuery(ctx context.Context, s2 *Step2Context, req SubmitOrderReq) (bool, error) {
	wo := s2.collectOrderByCID(req.ClientOrderID)
	if wo.ClientOrderID == "" {
		return false, nil
	}
	if wo.State == spec.StateFilled || wo.State == spec.StateCanceled {
		return wo.State == spec.StateFilled, nil
	}
	if wo.State == spec.StateUnknownSubmit {
		if err := s2.reconcileOneUnknown(ctx, wo); err != nil {
			return false, err
		}
		cur := s2.collectOrderByCID(req.ClientOrderID)
		if cur.State == spec.StateFilled {
			return true, nil
		}
	}
	return false, nil
}

func (c *Step2Context) collectOrderByCID(cid string) runtime.WorkingOrderView {
	if c.State != nil {
		if wo, ok := c.State.OrderIncludingTerminal(cid); ok {
			return wo
		}
	}
	if c.Sleeves != nil {
		for _, sid := range c.Sleeves.SortedSleeveIDs() {
			if wo, ok := c.Sleeves.Sleeves[sid].State.OrderIncludingTerminal(cid); ok {
				return wo
			}
		}
	}
	return runtime.WorkingOrderView{}
}

func verifyNoOpenOrUnknownFlattenOrders(ctx context.Context, fc flattenCtx) error {
	if err := verifyNoOpenFlattenOrders(ctx, fc); err != nil {
		return err
	}
	if err := reconcileFlattenUnknowns(ctx, fc); err != nil {
		return err
	}
	for _, wo := range fc.state.WorkingOrders() {
		if wo.Realm != fc.realm {
			continue
		}
		if wo.State == spec.StateUnknownSubmit || wo.State == spec.StateUnknownCancel {
			return fmt.Errorf("execution: unresolved unknown order %s (%s) remained after flatten", wo.ClientOrderID, wo.State)
		}
	}
	return nil
}

func reconcileFlattenUnknowns(ctx context.Context, fc flattenCtx) error {
	if fc.signed == nil || !IsOnChainCLOBVenue(fc.reg, fc.realm.VenueID) {
		return nil
	}
	if err := waitFlattenInflight(ctx, fc); err != nil {
		return err
	}
	s2 := &Step2Context{
		Realm: fc.realm, State: fc.state, WAL: fc.wal, Interner: fc.interner, Registry: fc.reg,
		Exec: fc.exec, Signed: fc.signed, OnChain: fc.onchain, AlertSink: fc.alert,
		Sleeves: fc.sleeves, ClockOffsetUs: fc.clockOffsetUs, NowFn: flattenNowFn(fc),
	}
	for _, wo := range fc.state.WorkingOrders() {
		if wo.Realm != fc.realm {
			continue
		}
		if wo.State == spec.StateUnknownSubmit || wo.State == spec.StateUnknownCancel {
			if err := s2.reconcileOneUnknown(ctx, wo); err != nil {
				return err
			}
		}
	}
	return nil
}
