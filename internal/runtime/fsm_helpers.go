package runtime

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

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

func perpInitialMarginReq(st *RuntimeState, in Intent, px fixed.Int128, env preTradeEnv) fixed.Int128 {
	if im, ok := rulePerpInitialMargin(st, in, px, env); ok {
		return im
	}
	notional, _ := in.Qty.MulDivCeil(px, fixed.ScaleInt128)
	imBps := fixed.MustBps(1000)
	if len(env.listing.MarginTiers) > 0 {
		imBps = env.listing.MarginTiers[0].IMRBps
	}
	imReq, _ := notional.FeeCeil(imBps)
	return imReq
}

func rulePerpInitialMargin(st *RuntimeState, in Intent, px fixed.Int128, env preTradeEnv) (fixed.Int128, bool) {
	rule := st.marginRules[in.Realm.VenueID]
	if rule == nil {
		return fixed.Int128{}, false
	}
	delta := in.Qty
	if in.Side == spec.SideSell {
		delta, _ = delta.Neg()
	}
	postQty, err := st.View().Position(in.Realm, in.InstrumentID).NetQty.Add(delta)
	if err != nil {
		return fixed.Int128{}, false
	}
	mctx := spec.MarginContext{
		Realm: in.Realm, Venue: env.venue, Listing: env.listing, MarginMode: env.listing.MarginMode,
		PositionQty: postQty, OrderDeltaQty: delta, MarkPrice: px,
	}
	postIM, err := rule.InitialMargin(mctx)
	if err != nil {
		return fixed.Int128{}, false
	}
	curIM := st.View().LockedCollateral(in.Realm, env.listing.MarginAsset)
	if diff, err := postIM.Sub(curIM); err == nil && diff.Sign() > 0 {
		return diff, true
	}
	return postIM, true
}
