package execution

import (
	"context"
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (m *multiHost) dispatchMultiIntents(ctx context.Context, intents []runtime.BoundIntent) error {
	for _, bi := range intents {
		if bi.Intent.Action == runtime.IntentCancel {
			if err := m.dispatchMultiCancel(ctx, bi); err != nil {
				return err
			}
		}
	}
	for _, bi := range intents {
		if bi.Intent.Action == runtime.IntentSubmit {
			if err := m.dispatchMultiSubmit(ctx, bi); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *multiHost) dispatchMultiCancel(ctx context.Context, bi runtime.BoundIntent) error {
	sl, ok := m.host.Sleeves[bi.Intent.SleeveID]
	if !ok {
		return nil
	}
	targetCID := bi.Intent.TargetClientOrderID
	if targetCID == "" {
		targetCID = bi.ClientOrderID
	}
	wo, ok := sl.State.OrderIncludingTerminal(targetCID)
	if !ok || isTerminalState(wo.State) {
		return nil
	}
	nowUs := m.nowFn()
	key := m.host.Interner.Intern(wo.InstrumentID, "")
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	if wo.State != spec.StateAcked && wo.State != spec.StatePartialFill {
		f := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
			CancelStage: timeline.CancelStageLatched, CancelSticky: true,
			RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
		})
		return m.host.CommitAndStepControl(m.wal, f, WALKindEvent, wo.State)
	}
	return m.sendMultiWorkingCancel(ctx, wo, key, ts)
}

func (m *multiHost) sendMultiWorkingCancel(ctx context.Context, wo runtime.WorkingOrderView, key uint32, ts timeline.Timestamps) error {
	f := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
		CancelStage: timeline.CancelStageDispatched, CancelSticky: true,
		RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
	})
	if err := m.host.CommitAndStepControl(m.wal, f, WALKindPreSubmit, spec.StateCancelPending); err != nil {
		return err
	}
	m.nonces[m.cfg.Realm.VenueID]++
	err := m.ports.Exec.CancelOrder(ctx, CancelOrderReq{
		Realm: m.cfg.Realm, InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
		VenueOrderID: wo.VenueOrderID, Nonce: m.nonces[m.cfg.Realm.VenueID],
	})
	if err == nil {
		delete(m.cancelRetry, wo.ClientOrderID)
		return nil
	}
	if errors.Is(err, ErrCancelRejected) {
		rf := timeline.NewControlFact(ts, timeline.FactOrderCancelReject, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: wo.Realm.String(),
			SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID, ReasonCode: err.Error(),
		})
		return m.host.CommitAndStepControl(m.wal, rf, WALKindEvent, spec.StateAcked)
	}
	if errors.Is(err, ErrOrderNotFound) {
		return m.reconcileMultiCancelNotFound(ctx, wo, key, ts)
	}
	uf := timeline.NewControlFact(ts, timeline.FactOrderUnknown, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
		RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
	})
	return m.host.CommitAndStepControl(m.wal, uf, WALKindEvent, spec.StateUnknownCancel)
}

func (m *multiHost) dispatchMultiSubmit(ctx context.Context, bi runtime.BoundIntent) error {
	nowUs := m.nowFn()
	sl, ok := m.host.Sleeves[bi.Intent.SleeveID]
	if !ok {
		return UsageError(fmt.Sprintf("unknown sleeve %q on submit", bi.Intent.SleeveID))
	}
	if sl.State.IsHalted(m.cfg.Realm) {
		return m.host.emitQueueReject(m.wal, bi, nowUs, "halted_before_send")
	}
	if err := m.host.Queue.DropOppositeSide(m.wal, m.host, dropOppositeReq{id: bi.Intent.InstrumentID, side: bi.Intent.Side, nowUs: nowUs}); err != nil {
		return err
	}
	if okG, reason := CheckSleeveGuard(m.host, bi); !okG {
		return m.host.EmitSleeveGuardReject(m.wal, bi, nowUs, reason)
	}
	if AnyUnassignedODNO(m.host) {
		return m.host.Queue.Enqueue(m.wal, PendingDispatchItem{
			BoundIntent: bi, DispatchHaltEpoch: sl.State.HaltEpoch(), BarrierAvailUs: nowUs,
		}, nowUs)
	}
	if okF, reason := CheckSleeveDispatchFunds(m.host, sl, bi, nowUs); !okF {
		return m.host.emitQueueReject(m.wal, bi, nowUs, reason)
	}
	return m.executeMultiSubmit(ctx, sl, bi, nowUs)
}

func (m *multiHost) executeMultiSubmit(ctx context.Context, sl *SleeveHost, bi runtime.BoundIntent, nowUs int64) error {
	if !bi.Intent.ReduceOnly {
		if err := CheckDiskFree(m.realmDir, 0); err != nil {
			_ = m.host.emitQueueReject(m.wal, bi, nowUs, "disk_space_low")
			if errors.Is(err, ErrDiskFull) {
				return m.triggerMultiHalt(ctx, "disk_space_low", err.Error(), runtime.HaltManual)
			}
			return err
		}
	}
	if mc := m.metaCaches[sl.SleeveID]; mc != nil {
		if err := mc.EnsureDynamicSpecOK(ctx, bi.Intent.InstrumentID, sl.Boards[bi.Intent.InstrumentID], nowUs); err != nil {
			return m.host.emitQueueReject(m.wal, bi, nowUs, err.Error())
		}
	}
	dispatchEpoch := sl.State.HaltEpoch()
	key := m.host.Interner.Intern(bi.Intent.InstrumentID, sl.Boards[bi.Intent.InstrumentID])
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	m.nonces[m.cfg.Realm.VenueID]++
	nonce := m.nonces[m.cfg.Realm.VenueID]
	pre := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: m.cfg.Realm.String(), SleeveID: sl.SleeveID, IntentID: bi.Intent.IntentID,
		ClientOrderID: bi.ClientOrderID, DecisionTimeUs: nowUs, SubmittedAtUs: nowUs, Nonce: nonce,
		Side: encodeSideUint8(bi.Intent.Side), OrderType: encodeOrderTypeUint8(bi.Intent.OrderType), TIF: encodeTIFUint8(bi.Intent.TIF),
		ReduceOnly: bi.Intent.ReduceOnly, Qty: bi.Intent.Qty, LimitPrice: bi.Intent.LimitPrice,
		StopPrice: bi.Intent.StopPrice, LocateID: bi.Intent.LocateID,
	})
	if err := m.host.CommitAndStepControl(m.wal, pre, WALKindPreSubmit, spec.StateDispatching); err != nil {
		return err
	}
	if sl.State.IsHalted(m.cfg.Realm) || sl.State.HaltEpoch() != dispatchEpoch {
		return m.host.emitQueueReject(m.wal, bi, m.nowFn(), "halted_before_send")
	}
	resp, err := m.ports.Exec.SubmitOrder(ctx, SubmitOrderReq{
		Realm: m.cfg.Realm, InstrumentID: bi.Intent.InstrumentID,
		ClientOrderID: bi.ClientOrderID, Side: bi.Intent.Side, OrderType: bi.Intent.OrderType,
		TIF: bi.Intent.TIF, Qty: bi.Intent.Qty, LimitPrice: bi.Intent.LimitPrice,
		StopPrice: bi.Intent.StopPrice, MarkPrice: sl.State.LastMarks()[bi.Intent.InstrumentID].Price,
		MaxSlippageBps: sl.MaxSlippageBps, ReduceOnly: bi.Intent.ReduceOnly,
		LocateID: bi.Intent.LocateID, Nonce: nonce,
	})
	return m.handleMultiSubmitResp(bi, key, resp, err)
}

func (m *multiHost) handleMultiSubmitResp(bi runtime.BoundIntent, key uint32, resp SubmitOrderResp, err error) error {
	nowUs := m.nowFn()
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	if err != nil {
		var rej *VenueRejectError
		if errors.As(err, &rej) || errors.Is(err, ErrOrderRejected) {
			reason := ErrOrderRejected.Error()
			if rej != nil && rej.Code != "" {
				reason = rej.Code
			}
			f := timeline.NewControlFact(ts, timeline.FactOrderReject, key, timeline.ControlMeta{
				ControlSource: timeline.ControlSourceReconcile, RealmKey: m.cfg.Realm.String(),
				SleeveID: bi.Intent.SleeveID, ClientOrderID: bi.ClientOrderID, ReasonCode: reason,
			})
			return m.host.CommitAndStepControl(m.wal, f, WALKindEvent, spec.StateRejected)
		}
		f := timeline.NewControlFact(ts, timeline.FactOrderUnknown, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
			RealmKey: m.cfg.Realm.String(), SleeveID: bi.Intent.SleeveID, ClientOrderID: bi.ClientOrderID,
		})
		return m.host.CommitAndStepControl(m.wal, f, WALKindEvent, spec.StateUnknownSubmit)
	}
	if resp.VenueOrderID != "" {
		f := timeline.NewControlFact(ts, timeline.FactOrderAck, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: m.cfg.Realm.String(),
			SleeveID: bi.Intent.SleeveID, ClientOrderID: bi.ClientOrderID, VenueOrderID: resp.VenueOrderID,
		})
		return m.host.CommitAndStepControl(m.wal, f, WALKindEvent, spec.StateAcked)
	}
	return nil
}

func (m *multiHost) runMultiMaintenance(ctx context.Context) error {
	nowUs := m.nowFn()
	if err := m.pollMultiOrders(ctx); err != nil {
		return err
	}
	if err := m.pollMultiDowntimeLedger(ctx); err != nil {
		return err
	}
	if err := m.drainPendingQueue(ctx, nowUs); err != nil {
		return err
	}
	if err := m.evaluateMultiSafety(ctx, nowUs); err != nil {
		return err
	}
	return m.maybeCompactMulti(nowUs)
}

func (m *multiHost) newMultiStep2Context() *Step2Context {
	return &Step2Context{
		Realm: m.cfg.Realm, WAL: m.wal, Interner: m.host.Interner, Registry: m.reg,
		Exec: m.ports.Exec, AlertSink: m.cfg.AlertSink, Universe: m.host.AllInstruments(),
		CashTolerance: m.cfg.CashTolerance, LastReconciledLedgerUs: m.lastReconcile,
		PollTimeout: m.cfg.PollTimeout, ClockOffsetUs: m.cfg.ClockOffsetUs,
		PositionRules: m.cfg.PositionRiskRules, NowFn: m.nowFn, Sleeves: m.host,
	}
}

func (m *multiHost) reconcileMultiCancelNotFound(ctx context.Context, wo runtime.WorkingOrderView, key uint32, ts timeline.Timestamps) error {
	s2 := m.newMultiStep2Context()
	rep, err := m.ports.Exec.QueryOrder(ctx, QueryOrderReq{
		InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
		VenueOrderID: wo.VenueOrderID, SubmittedAtUs: wo.SubmittedAtUs,
	})
	if err == nil {
		delete(m.cancelRetry, wo.ClientOrderID)
		return s2.applyOrderStatusReport(ctx, wo, rep)
	}
	uf := timeline.NewControlFact(ts, timeline.FactOrderUnknown, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
		RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
	})
	return m.host.CommitAndStepControl(m.wal, uf, WALKindEvent, spec.StateUnknownCancel)
}

func (m *multiHost) pollMultiDowntimeLedger(ctx context.Context) error {
	s2 := m.newMultiStep2Context()
	var bal AccountBalanceReport
	if m.cfg.Realm.VenueID == spec.VenueIDKRX {
		if b, _, err := m.ports.Exec.QueryAccountState(ctx, m.host.AllInstruments()); err == nil {
			bal = b
		}
	}
	return s2.reconcileDowntimeLedger(ctx, bal)
}

func (m *multiHost) pollMultiOrders(ctx context.Context) error {
	s2 := m.newMultiStep2Context()
	for _, wo := range s2.collectAllWorkingOrders() {
		if isTerminalState(wo.State) {
			continue
		}
		rep, err := m.ports.Exec.QueryOrder(ctx, QueryOrderReq{
			InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
			VenueOrderID: wo.VenueOrderID, SubmittedAtUs: wo.SubmittedAtUs,
		})
		if err == nil {
			if err := s2.applyOrderStatusReport(ctx, wo, rep); err != nil {
				return err
			}
			continue
		}
		if errors.Is(err, ErrOrderNotFound) && wo.State == spec.StateUnknownSubmit {
			if err := s2.commitQueryNotFound(wo, s2.isWindowElapsed(wo)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *multiHost) drainPendingQueue(ctx context.Context, nowUs int64) error {
	for m.host.Queue.Len() > 0 && !AnyUnassignedODNO(m.host) {
		item, ready, err := m.host.Queue.PopHeadIfReady(m.wal, m.host, nowUs)
		if err != nil {
			return err
		}
		if ready && item != nil {
			sl := m.host.Sleeves[item.BoundIntent.Intent.SleeveID]
			if err := m.executeMultiSubmit(ctx, sl, item.BoundIntent, nowUs); err != nil {
				return err
			}
		}
	}
	return nil
}
