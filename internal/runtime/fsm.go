package runtime

import (
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type OrderFSMEvent uint8

const (
	FSMEvOrderDispatched OrderFSMEvent = iota
	FSMEvExternalOrderSubmitted
	FSMEvOrderBroadcastAccepted
	FSMEvCancelBroadcastAccepted
	FSMEvOrderAck
	FSMEvOrderReject
	FSMEvPartialFill
	FSMEvFullFill
	FSMEvCancelRequested
	FSMEvCancelDispatched
	FSMEvCancelConfirmed
	FSMEvOrderCancelReject
	FSMEvSubmitTimeout
	FSMEvCancelTimeout
	FSMEvQueryWorking
	FSMEvQueryFilled
	FSMEvQueryCanceled
	FSMEvQueryRejected
	FSMEvQueryNotFound
)

var ErrIllegalTransition = errors.New("runtime: illegal order state transition")

var fsmEventNames = [19]string{
	"OrderDispatched", "ExternalOrderSubmitted", "OrderBroadcastAccepted", "CancelBroadcastAccepted",
	"OrderAck", "OrderReject", "PartialFill", "FullFill", "CancelRequested", "CancelDispatched",
	"CancelConfirmed", "OrderCancelReject", "SubmitTimeout", "CancelTimeout",
	"QueryWorking", "QueryFilled", "QueryCanceled", "QueryRejected", "QueryNotFound",
}

func (e OrderFSMEvent) Valid() bool { return e <= FSMEvQueryNotFound }
func (e OrderFSMEvent) String() string {
	if !e.Valid() {
		return ""
	}
	return fsmEventNames[e]
}
func ParseOrderFSMEvent(raw string) (OrderFSMEvent, error) {
	for i := range fsmEventNames {
		if fsmEventNames[i] == raw {
			return OrderFSMEvent(i), nil
		}
	}
	return 0, fmt.Errorf("%w: unknown event %q", ErrIllegalTransition, raw)
}
func (e OrderFSMEvent) MarshalText() ([]byte, error) {
	s := e.String()
	if s == "" {
		return nil, fmt.Errorf("%w: invalid event %d", ErrIllegalTransition, e)
	}
	return []byte(s), nil
}
func (e *OrderFSMEvent) UnmarshalText(text []byte) error {
	ev, err := ParseOrderFSMEvent(string(text))
	if err == nil {
		*e = ev
	}
	return err
}

const (
	rIll uint8 = 0
	rNop uint8 = 1
	rLch uint8 = 2
	rQry uint8 = 3
	rDsp uint8 = 10 + uint8(spec.StateDispatching)
	rSgn uint8 = 10 + uint8(spec.StateSigned)
	rCSg uint8 = 10 + uint8(spec.StateCancelSigned)
	rSub uint8 = 10 + uint8(spec.StateSubmitted)
	rAck uint8 = 10 + uint8(spec.StateAcked)
	rPrt uint8 = 10 + uint8(spec.StatePartialFill)
	rFil uint8 = 10 + uint8(spec.StateFilled)
	rCPn uint8 = 10 + uint8(spec.StateCancelPending)
	rCnc uint8 = 10 + uint8(spec.StateCanceled)
	rRej uint8 = 10 + uint8(spec.StateRejected)
	rUSb uint8 = 10 + uint8(spec.StateUnknownSubmit)
	rUCn uint8 = 10 + uint8(spec.StateUnknownCancel)
)

var orderbookTable = [13][19]uint8{
	spec.StateNone:          {rDsp, rDsp, rIll, rIll, rIll, rRej, rIll, rIll, rIll, rIll, rIll, rIll, rIll, rIll, rIll, rIll, rIll, rIll, rIll},
	spec.StateDispatching:   {rIll, rIll, rIll, rIll, rAck, rRej, rPrt, rFil, rLch, rIll, rCnc, rIll, rUSb, rIll, rQry, rFil, rCnc, rRej, rIll},
	spec.StateAcked:         {rIll, rIll, rIll, rIll, rNop, rIll, rPrt, rFil, rIll, rCPn, rCnc, rNop, rNop, rNop, rQry, rFil, rCnc, rIll, rIll},
	spec.StatePartialFill:   {rIll, rIll, rIll, rIll, rNop, rIll, rLch, rFil, rIll, rCPn, rCnc, rNop, rNop, rNop, rQry, rFil, rCnc, rIll, rIll},
	spec.StateFilled:        {rIll, rIll, rIll, rIll, rNop, rIll, rNop, rNop, rIll, rIll, rNop, rNop, rNop, rNop, rNop, rNop, rNop, rIll, rIll},
	spec.StateCancelPending: {rIll, rIll, rIll, rIll, rNop, rIll, rLch, rFil, rNop, rIll, rCnc, rQry, rNop, rUCn, rQry, rFil, rCnc, rIll, rIll},
	spec.StateCanceled:      {rIll, rIll, rIll, rIll, rNop, rIll, rLch, rFil, rIll, rIll, rNop, rNop, rNop, rNop, rNop, rFil, rNop, rIll, rIll},
	spec.StateRejected:      {rIll, rIll, rIll, rIll, rIll, rNop, rIll, rIll, rIll, rIll, rIll, rNop, rNop, rNop, rIll, rIll, rIll, rNop, rIll},
	spec.StateUnknownSubmit: {rIll, rIll, rIll, rIll, rAck, rRej, rPrt, rFil, rLch, rIll, rCnc, rIll, rNop, rIll, rQry, rFil, rCnc, rRej, rRej},
	spec.StateUnknownCancel: {rIll, rIll, rIll, rIll, rNop, rIll, rPrt, rFil, rNop, rIll, rCnc, rQry, rNop, rNop, rQry, rFil, rCnc, rIll, rIll},
}

var onchainTable = [13][19]uint8{
	spec.StateNone:          {rSgn, rSgn, rIll, rIll, rIll, rRej, rIll, rIll, rIll, rIll, rIll, rIll, rIll, rIll, rIll, rIll, rIll, rIll, rIll},
	spec.StateSigned:        {rIll, rIll, rSub, rIll, rAck, rRej, rPrt, rFil, rLch, rIll, rCnc, rIll, rUSb, rIll, rQry, rFil, rCnc, rRej, rIll},
	spec.StateCancelSigned:  {rIll, rIll, rNop, rCPn, rNop, rIll, rLch, rFil, rNop, rIll, rCnc, rQry, rNop, rUCn, rQry, rFil, rCnc, rIll, rIll},
	spec.StateSubmitted:     {rIll, rIll, rNop, rIll, rAck, rRej, rPrt, rFil, rLch, rIll, rCnc, rIll, rUSb, rIll, rQry, rFil, rCnc, rRej, rIll},
	spec.StateAcked:         {rIll, rIll, rNop, rNop, rNop, rIll, rPrt, rFil, rIll, rCSg, rCnc, rNop, rNop, rNop, rQry, rFil, rCnc, rIll, rIll},
	spec.StatePartialFill:   {rIll, rIll, rNop, rNop, rNop, rIll, rLch, rFil, rIll, rCSg, rCnc, rNop, rNop, rNop, rQry, rFil, rCnc, rIll, rIll},
	spec.StateFilled:        {rIll, rIll, rNop, rNop, rNop, rIll, rNop, rNop, rIll, rIll, rNop, rNop, rNop, rNop, rNop, rNop, rNop, rIll, rIll},
	spec.StateCancelPending: {rIll, rIll, rNop, rNop, rNop, rIll, rLch, rFil, rNop, rIll, rCnc, rQry, rNop, rUCn, rQry, rFil, rCnc, rIll, rIll},
	spec.StateCanceled:      {rIll, rIll, rNop, rNop, rNop, rIll, rLch, rFil, rIll, rIll, rNop, rNop, rNop, rNop, rNop, rFil, rNop, rIll, rIll},
	spec.StateRejected:      {rIll, rIll, rNop, rIll, rIll, rNop, rIll, rIll, rIll, rIll, rIll, rNop, rNop, rNop, rIll, rIll, rIll, rNop, rIll},
	spec.StateUnknownSubmit: {rIll, rIll, rNop, rIll, rAck, rRej, rPrt, rFil, rLch, rIll, rCnc, rIll, rNop, rIll, rQry, rFil, rCnc, rRej, rRej},
	spec.StateUnknownCancel: {rIll, rIll, rNop, rNop, rNop, rIll, rPrt, rFil, rNop, rIll, rCnc, rQry, rNop, rNop, rQry, rFil, rCnc, rIll, rIll},
}

func ApplyTransition(protocol spec.ProtocolClass, cur spec.OrderState, ev OrderFSMEvent, filledQty fixed.Int128) (spec.OrderState, bool, error) {
	if !protocol.Valid() || !cur.Valid() || !ev.Valid() {
		return cur, false, ErrIllegalTransition
	}
	code := orderbookTable[cur][ev]
	if protocol == spec.OnChainCLOBProtocol {
		code = onchainTable[cur][ev]
	}
	switch code {
	case rIll:
		return cur, false, ErrIllegalTransition
	case rNop:
		return cur, false, nil
	case rLch:
		return cur, true, nil
	case rQry:
		next := spec.StateAcked
		if filledQty.Sign() > 0 || cur == spec.StatePartialFill {
			next = spec.StatePartialFill
		}
		return next, next != cur, nil
	default:
		return spec.OrderState(code - 10), true, nil
	}
}

func FactToFSMEvent(f timeline.Fact, meta timeline.ControlMeta, isFull bool) (OrderFSMEvent, error) {
	switch f.Kind {
	case timeline.FactOrderDispatched, timeline.FactOrderUnknown:
		return specialFSMEvent(f.Kind, meta)
	case timeline.FactExternalOrderSubmitted:
		return FSMEvExternalOrderSubmitted, nil
	case timeline.FactOrderBroadcastAccepted:
		return FSMEvOrderBroadcastAccepted, nil
	case timeline.FactCancelBroadcastAccepted:
		return FSMEvCancelBroadcastAccepted, nil
	case timeline.FactOrderAck:
		return condEv(meta.ControlSource == timeline.ControlSourceReconcile, FSMEvQueryWorking, FSMEvOrderAck), nil
	case timeline.FactOrderReject:
		if meta.ReasonCode == "query_not_found" {
			return FSMEvQueryNotFound, nil
		}
		return condEv(meta.ControlSource == timeline.ControlSourceReconcile, FSMEvQueryRejected, FSMEvOrderReject), nil
	case timeline.FactOrderFill:
		if !isFull {
			return FSMEvPartialFill, nil
		}
		return condEv(meta.ControlSource == timeline.ControlSourceReconcile, FSMEvQueryFilled, FSMEvFullFill), nil
	case timeline.FactOrderCancel:
		return condEv(meta.ControlSource == timeline.ControlSourceReconcile, FSMEvQueryCanceled, FSMEvCancelConfirmed), nil
	case timeline.FactOrderCancelReject:
		return FSMEvOrderCancelReject, nil
	default:
		return 0, ErrIllegalTransition
	}
}

func specialFSMEvent(kind timeline.FactKind, meta timeline.ControlMeta) (OrderFSMEvent, error) {
	if kind == timeline.FactOrderUnknown {
		if meta.OrderAction == timeline.OrderActionSubmit {
			return FSMEvSubmitTimeout, nil
		}
		if meta.OrderAction == timeline.OrderActionCancel {
			return FSMEvCancelTimeout, nil
		}
		return 0, ErrIllegalTransition
	}
	if meta.OrderAction == timeline.OrderActionSubmit {
		return FSMEvOrderDispatched, nil
	}
	if meta.OrderAction == timeline.OrderActionCancel && meta.CancelStage == timeline.CancelStageLatched {
		return FSMEvCancelRequested, nil
	}
	if meta.OrderAction == timeline.OrderActionCancel && meta.CancelStage == timeline.CancelStageDispatched {
		return FSMEvCancelDispatched, nil
	}
	return 0, ErrIllegalTransition
}

func condEv(cond bool, t, f OrderFSMEvent) OrderFSMEvent {
	if cond {
		return t
	}
	return f
}

func (a *stepAcc) applyExecFact(f timeline.Fact) error {
	meta, ok := f.ControlMeta()
	if !ok {
		return fmt.Errorf("runtime: missing control meta on exec fact")
	}
	realm := a.resolveRealm(meta.RealmKey)
	venue, err := a.st.cfg.Registry.Venue(realm.VenueID)
	if err != nil {
		return err
	}
	id, _ := a.st.cfg.Interner.InstrumentByKey(f.InstrumentKey)
	wo, wasTerm := a.loadOrder(realm, id, meta)
	if skip, halt := a.precheckExecDedup(f.Kind, &wo, meta); skip {
		if halt {
			a.latchHalt(realm, HaltManual)
		}
		return nil
	}
	postFilled := wo.FilledQty
	if f.Kind == timeline.FactOrderFill {
		postFilled, _ = wo.FilledQty.Add(meta.Qty)
	}
	ev, err := FactToFSMEvent(f, meta, !wo.Qty.IsZero() && postFilled.Cmp(wo.Qty) >= 0)
	if err != nil {
		return err
	}
	next, changed, err := ApplyTransition(venue.ProtocolClass, wo.State, ev, postFilled)
	if err != nil {
		return err
	}
	if ev != FSMEvQueryNotFound {
		wo.NotFoundCount = 0
	}
	if !changed {
		if wo.State != spec.StateNone {
			a.storeOrder(wo, wasTerm)
		}
		return nil
	}
	return a.commitExec(commitExecReq{realm: realm, wo: wo, meta: meta, kind: f.Kind, ev: ev, next: next, postFilled: postFilled})
}

type commitExecReq struct {
	realm      spec.Realm
	wo         WorkingOrderView
	meta       timeline.ControlMeta
	kind       timeline.FactKind
	ev         OrderFSMEvent
	next       spec.OrderState
	postFilled fixed.Int128
}

func (a *stepAcc) commitExec(r commitExecReq) error {
	wo := r.wo
	wo.State = r.next
	a.applyExecOrderFlags(r, &wo)
	if r.kind == timeline.FactOrderFill {
		if err := a.applyOrderFillPosting(r.realm, &wo, r.meta, r.postFilled); err != nil {
			return err
		}
	}
	isTerm := r.next == spec.StateFilled || r.next == spec.StateCanceled || r.next == spec.StateRejected
	a.storeOrder(wo, isTerm)
	return nil
}

func (a *stepAcc) applyExecOrderFlags(r commitExecReq, wo *WorkingOrderView) {
	if r.meta.VenueOrderID != "" {
		wo.VenueOrderID = r.meta.VenueOrderID
	}
	if r.ev == FSMEvOrderDispatched || r.ev == FSMEvExternalOrderSubmitted {
		a.st.interner.observeID(wo.InstrumentID)
	}
	if r.ev == FSMEvExternalOrderSubmitted && a.st.cfg.Mode != RunModeSimulatedBacktest {
		a.st.externalOrderSeq++
	}
	if r.ev == FSMEvCancelRequested || r.ev == FSMEvCancelDispatched {
		wo.CancelRequested, wo.CancelSticky = true, wo.CancelSticky || r.meta.CancelSticky
	}
	if r.ev == FSMEvOrderCancelReject {
		wo.CancelRequested = a.st.IsHalted(r.realm) || a.st.dailyBaselines[r.realm].DailyLossBreached || wo.CancelSticky
	}
}

func (a *stepAcc) loadOrder(realm spec.Realm, id spec.InstrumentID, meta timeline.ControlMeta) (WorkingOrderView, bool) {
	if wo, ok := a.st.workingOrders[meta.ClientOrderID]; ok {
		return wo, false
	}
	if wo, ok := a.st.recentlyTerminalOrders[meta.ClientOrderID]; ok {
		return wo, true
	}
	return WorkingOrderView{
		ClientOrderID: meta.ClientOrderID, VenueOrderID: meta.VenueOrderID, Realm: realm, SleeveID: a.sleeveOrDefault(meta.SleeveID),
		InstrumentID: id, Side: decodeSide(meta.Side), OrderType: decodeOrderType(meta.OrderType), TIF: decodeTIF(meta.TIF),
		Qty: meta.Qty, LimitPrice: meta.LimitPrice, StopPrice: meta.StopPrice, ReduceOnly: meta.ReduceOnly,
		LocateID: meta.LocateID, CancelSticky: meta.CancelSticky, SubmittedAtUs: meta.SubmittedAtUs, ExpiresAfterMs: meta.ExpiresAfterMs,
	}, false
}

func (a *stepAcc) storeOrder(wo WorkingOrderView, terminal bool) {
	if !terminal {
		a.st.workingOrders[wo.ClientOrderID] = wo
		return
	}
	wo.CancelRequested, wo.CancelSticky, wo.TerminalAtUs = false, false, a.availUs
	delete(a.st.workingOrders, wo.ClientOrderID)
	rec := a.st.appliedFillIDs[wo.ClientOrderID]
	rec.TerminalAtUs = a.availUs
	a.st.appliedFillIDs[wo.ClientOrderID] = rec
	a.st.recentlyTerminalOrders[wo.ClientOrderID] = wo
}
