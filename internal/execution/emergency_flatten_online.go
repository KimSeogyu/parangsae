package execution

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func flattenSingleStateOnline(ctx context.Context, h *singleHost, slip fixed.Bps) (EmergencyFlattenResult, error) {
	sent, err := executeStateFlatten(ctx, flattenCtx{
		realm: h.cfg.Realm, state: h.state, wal: h.wal, interner: h.interner, reg: h.reg,
		exec: h.ports.Exec, alert: h.cfg.AlertSink, slip: slip, nowUs: h.nowUs(),
	})
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	rem, err := countRemainingBrokerPositions(ctx, h.ports.Exec)
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	return EmergencyFlattenResult{FlattenedOrders: sent, RemainingPositions: map[spec.Realm]int{h.cfg.Realm: rem}}, nil
}

func flattenMultiHostOnline(ctx context.Context, m *multiHost, slip fixed.Bps) (EmergencyFlattenResult, error) {
	nowUs := m.nowFn()
	_ = m.host.Queue.DropAll(m.wal, m.host, "halted_before_send", nowUs)
	sent, err := flattenAllHostSleeves(ctx, multiFlattenExecReq{
		host: m.host, wal: m.wal, reg: m.reg, exec: m.ports.Exec, alert: m.cfg.AlertSink, slip: slip, nowUs: nowUs,
	})
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	rem, err := countRemainingBrokerPositions(ctx, m.ports.Exec)
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	return EmergencyFlattenResult{FlattenedOrders: sent, RemainingPositions: map[spec.Realm]int{m.cfg.Realm: rem}}, nil
}

type multiFlattenExecReq struct {
	host  *MultiSleeveHost
	wal   *FramedLog
	reg   *spec.Registry
	exec  ExecutionPort
	alert AlertSink
	slip  fixed.Bps
	nowUs int64
}

func flattenAllHostSleeves(ctx context.Context, r multiFlattenExecReq) (int, error) {
	sent := 0
	targets := append(r.host.SortedSleeveIDs(), SystemSleeveID)
	for _, sid := range targets {
		st := r.host.SystemState
		if sid != SystemSleeveID {
			st = r.host.Sleeves[sid].State
		}
		n, err := executeStateFlatten(ctx, flattenCtx{
			realm: r.host.Realm, state: st, wal: r.wal, interner: r.host.Interner, reg: r.reg,
			exec: r.exec, alert: r.alert, slip: r.slip, nowUs: r.nowUs, sleeves: r.host, sleeveID: sid,
		})
		if err != nil {
			return sent, err
		}
		sent += n
	}
	return sent, nil
}

type flattenCtx struct {
	realm    spec.Realm
	state    *runtime.RuntimeState
	wal      *FramedLog
	interner spec.MutableInterner
	reg      *spec.Registry
	exec     ExecutionPort
	alert    AlertSink
	slip     fixed.Bps
	nowUs    int64
	sleeves  *MultiSleeveHost
	sleeveID string
}

func executeStateFlatten(ctx context.Context, fc flattenCtx) (int, error) {
	ts := timeline.Timestamps{SourceEvent: fc.nowUs, SourceAvailable: fc.nowUs, LocalReceived: fc.nowUs}
	hf := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, ReasonCode: "halt_triggered",
		HaltReasonMask: uint16(runtime.HaltManual), RealmKey: fc.realm.String(), SleeveID: fc.sleeveID,
	})
	if err := commitFlattenFact(fc, hf, WALKindHalt, spec.StateNone); err != nil {
		return 0, err
	}
	for _, wo := range fc.state.WorkingOrders() {
		if wo.Realm != fc.realm || isTerminalState(wo.State) {
			continue
		}
		if err := cancelAndConfirmFlattenOrder(ctx, fc, wo); err != nil {
			return 0, err
		}
	}
	if err := verifyNoOpenFlattenOrders(ctx, fc); err != nil {
		return 0, err
	}
	return submitFlatReduceOnlyOrders(ctx, fc)
}

func cancelAndConfirmFlattenOrder(ctx context.Context, fc flattenCtx, wo runtime.WorkingOrderView) error {
	s2 := &Step2Context{
		Realm: fc.realm, State: fc.state, WAL: fc.wal, Interner: fc.interner, Registry: fc.reg,
		Exec: fc.exec, AlertSink: fc.alert, Sleeves: fc.sleeves, NowFn: func() int64 { return fc.nowUs },
	}
	for attempt := 0; attempt < 3; attempt++ {
		done, err := tryFlattenCancelOnce(ctx, fc, s2, wo)
		if err != nil && (attempt == 2 || done) {
			return err
		}
		if done {
			return nil
		}
		if err := sleepWithContext(ctx, 20*time.Millisecond); err != nil {
			return err
		}
	}
	return nil
}

func tryFlattenCancelOnce(ctx context.Context, fc flattenCtx, s2 *Step2Context, wo runtime.WorkingOrderView) (bool, error) {
	err := fc.exec.CancelOrder(ctx, CancelOrderReq{
		Realm: fc.realm, InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
	})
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
	if err == nil || errors.Is(err, ErrOrderNotFound) {
		return true, nil
	}
	return false, err
}

func verifyNoOpenFlattenOrders(ctx context.Context, fc flattenCtx) error {
	open, err := fc.exec.QueryOpenOrders(ctx, nil)
	if err != nil || len(open) == 0 {
		return err
	}
	for _, oo := range open {
		if wo, ok := fc.state.OrderIncludingTerminal(oo.ClientOrderID); ok && wo.Realm == fc.realm && wo.SleeveID == fc.sleeveID {
			return fmt.Errorf("execution: open order %s remained after cancel", oo.ClientOrderID)
		}
	}
	return nil
}

func submitFlatReduceOnlyOrders(ctx context.Context, fc flattenCtx) (int, error) {
	gl, ok := flattenGLForCtx(fc)
	if !ok {
		return 0, nil
	}
	snap, err := gl.Snapshot()
	if err != nil {
		return 0, err
	}
	sent := 0
	seq := fc.state.ExternalOrderSeq()
	for id, qty := range netPositionsByInstrument(snap, fc.sleeveID) {
		if qty.IsZero() {
			continue
		}
		seq++
		if err := submitOneFlattenOrder(ctx, fc, flattenOrderArgs{id: id, qty: qty, seq: seq}); err != nil {
			return sent, err
		}
		sent++
	}
	return sent, nil
}

type flattenOrderArgs struct {
	id  spec.InstrumentID
	qty fixed.Int128
	seq uint64
}

func submitOneFlattenOrder(ctx context.Context, fc flattenCtx, a flattenOrderArgs) error {
	side, absQty := flattenSideAndQty(a.qty)
	sid := fc.sleeveID
	if sid == "" {
		sid = "DEFAULT"
	}
	cid := runtime.DeriveExternalClientOrderID(fc.realm, sid, a.seq)
	markPx := resolveFlattenMarkPrice(fc, a.id)
	px := resolveFlattenLimitPx(flattenPxReq{
		reg: fc.reg, id: a.id, side: side, mark: markPx, slippage: fc.slip, nowUs: fc.nowUs,
	})
	key := fc.interner.Intern(a.id, "")
	ts := timeline.Timestamps{SourceEvent: fc.nowUs, SourceAvailable: fc.nowUs, LocalReceived: fc.nowUs}
	f := timeline.NewControlFact(ts, timeline.FactExternalOrderSubmitted, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceEmergencyFlatten, OrderAction: timeline.OrderActionSubmit,
		RealmKey: fc.realm.String(), SleeveID: fc.sleeveID, ClientOrderID: cid,
		Side: encodeSideUint8(side), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFIOC),
		ReduceOnly: true, Qty: absQty, LimitPrice: px, SubmittedAtUs: fc.nowUs,
	})
	if err := commitFlattenFact(fc, f, WALKindPreSubmit, spec.StateDispatching); err != nil {
		return err
	}
	return submitFlattenOrderWithRetry(ctx, fc.exec, SubmitOrderReq{
		Realm: fc.realm, InstrumentID: a.id, ClientOrderID: cid,
		Side: side, OrderType: spec.OrderLimit, TIF: spec.TIFIOC, Qty: absQty,
		LimitPrice: px, MarkPrice: markPx, MaxSlippageBps: fc.slip, ReduceOnly: true,
	})
}

func resolveFlattenMarkPrice(fc flattenCtx, id spec.InstrumentID) fixed.Int128 {
	if m, ok := fc.state.LastMarks()[id]; ok && m.Price.Sign() > 0 {
		return m.Price
	}
	if fc.sleeves != nil {
		for _, sid := range fc.sleeves.SortedSleeveIDs() {
			if m, ok := fc.sleeves.Sleeves[sid].State.LastMarks()[id]; ok && m.Price.Sign() > 0 {
				return m.Price
			}
		}
	}
	return fixed.Int128{}
}

func submitFlattenOrderWithRetry(ctx context.Context, exec ExecutionPort, req SubmitOrderReq) error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if _, lastErr = exec.SubmitOrder(ctx, req); lastErr == nil {
			return nil
		}
		if err := sleepWithContext(ctx, 10*time.Millisecond); err != nil {
			return err
		}
	}
	return lastErr
}

type flattenRestoreReq struct {
	reg      *spec.Registry
	interner spec.MutableInterner
	snap     RealmSnapshot
	recs     []WALRecord
	realm    spec.Realm
}

func restoreOfflineFlattenState(r flattenRestoreReq) (*runtime.RuntimeState, error) {
	rcfg := runtime.RunConfig{Mode: runtime.RunModeOnline, Registry: r.reg, Interner: r.interner, DefaultRealm: r.realm, DefaultSleeveID: "DEFAULT"}
	st, err := runtime.NewRuntimeState(rcfg, noopFlattenStrategy{})
	if err != nil {
		return nil, err
	}
	if err := st.Restore(stateSnapshotFromRealmSnapshot(r.snap)); err != nil {
		return nil, err
	}
	if err := replaySingleRealmStep1(st, r.interner, r.recs); err != nil {
		return nil, err
	}
	return st, nil
}
