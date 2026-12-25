package execution

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func prevalidateStateFact(st *runtime.RuntimeState, reg *spec.Registry, f timeline.Fact) error {
	if !f.Kind.Valid() {
		return fmt.Errorf("invalid fact kind %d", f.Kind)
	}
	if f.TS.SourceAvailable > 0 && f.TS.SourceAvailable < st.LastAvailUs() {
		return fmt.Errorf("non-monotonic fact avail_us %d < %d", f.TS.SourceAvailable, st.LastAvailUs())
	}
	return prevalidateExecFSM(st, reg, f)
}

func isExecFactKind(k timeline.FactKind) bool {
	return (k >= timeline.FactOrderDispatched && k <= timeline.FactOrderUnknown) || k == timeline.FactExternalOrderSubmitted
}

func prevalidateExecFSM(st *runtime.RuntimeState, reg *spec.Registry, f timeline.Fact) error {
	if !isExecFactKind(f.Kind) || reg == nil {
		return nil
	}
	meta, ok := f.ControlMeta()
	if !ok {
		return fmt.Errorf("missing control meta on exec fact %s", f.Kind)
	}
	realm, err := spec.ParseRealm(meta.RealmKey)
	if err != nil {
		realm = st.View().DefaultRealm()
	}
	venue, err := reg.Venue(realm.VenueID)
	if err != nil {
		return err
	}
	if f.Kind == timeline.FactOrderFill && meta.VenueFillID != "" && st.HasAppliedFill(meta.ClientOrderID, meta.VenueFillID) {
		return nil
	}
	curState, postFilled, isFull := resolvePrevalidateOrderState(st, f.Kind, meta)
	ev, err := runtime.FactToFSMEvent(f, meta, isFull)
	if err != nil {
		return err
	}
	_, _, err = runtime.ApplyTransition(venue.ProtocolClass, curState, ev, postFilled)
	return err
}

func resolvePrevalidateOrderState(st *runtime.RuntimeState, kind timeline.FactKind, meta timeline.ControlMeta) (spec.OrderState, fixed.Int128, bool) {
	wo, found := st.OrderIncludingTerminal(meta.ClientOrderID)
	curState := spec.StateNone
	postFilled := fixed.Int128{}
	if found {
		curState, postFilled = wo.State, wo.FilledQty
	}
	if kind == timeline.FactOrderFill {
		postFilled, _ = postFilled.Add(meta.Qty)
	}
	isFull := found && !wo.Qty.IsZero() && postFilled.Cmp(wo.Qty) >= 0
	return curState, postFilled, isFull
}

func walKindForFeedFact(f timeline.Fact) string {
	switch f.Kind {
	case timeline.FactOrderFill:
		return WALKindFill
	case timeline.FactOrderDispatched, timeline.FactExternalOrderSubmitted:
		return WALKindPreSubmit
	case timeline.FactOrderAck, timeline.FactOrderCancel, timeline.FactOrderReject,
		timeline.FactOrderCancelReject, timeline.FactOrderUnknown,
		timeline.FactOrderBroadcastAccepted, timeline.FactCancelBroadcastAccepted:
		return WALKindEvent
	case timeline.FactLiquidationOrADL:
		return WALKindLedgerEvent
	case timeline.FactRiskControlEvent:
		return WALKindHalt
	case timeline.FactFundingRate:
		if f.Flags&timeline.FactFlagFundingSettledOverride != 0 {
			return WALKindLedgerEvent
		}
		return WALKindFACT
	case timeline.FactCorpAction:
		if f.Flags&timeline.FactFlagCorpActionSettled != 0 {
			return WALKindLedgerEvent
		}
		return WALKindFACT
	default:
		return WALKindFACT
	}
}

func encodeSideUint8(s spec.Side) uint8 {
	if s == spec.SideSell {
		return 2
	}
	return 1
}

func encodeOrderTypeUint8(o spec.OrderType) uint8 {
	switch o {
	case spec.OrderMarket:
		return 1
	case spec.OrderLimit:
		return 2
	case spec.OrderStopLimit:
		return 3
	default:
		return 2
	}
}

func encodeTIFUint8(t spec.TimeInForce) uint8 {
	switch t {
	case spec.TIFIOC:
		return 2
	case spec.TIFFOK:
		return 3
	case spec.TIFPostOnly:
		return 4
	case spec.TIFDay:
		return 5
	case spec.TIFMOO:
		return 6
	case spec.TIFMOC:
		return 7
	default:
		return 1
	}
}
