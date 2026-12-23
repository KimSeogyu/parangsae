package execution

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type StepOrderOptions struct {
	FillTargetQty         fixed.Qty
	NotFoundAuthoritative bool
	MaxAttempts           int
}

func StepOrder(e *OrderEntry, ev LifecycleEvent, opts StepOrderOptions) (OrderState, error) {
	if e == nil {
		return 0, ErrInvalidTransition
	}
	allowed := AllowedTransitions(e.State, ev)
	if len(allowed) == 0 {
		return e.State, ErrInvalidTransition
	}
	switch ev {
	case EvAck:
		return stepAck(e, allowed)
	case EvReject:
		return stepReject(e, allowed)
	case EvFill:
		return stepFill(e, allowed, opts.FillTargetQty)
	case EvRaceFill:
		return stepRaceFill(e, allowed, opts.FillTargetQty)
	case EvCancelRequested:
		return stepCancelRequested(e, allowed)
	case EvCancelDenied:
		return stepCancelDenied(e, allowed)
	case EvCancelConfirmed:
		return stepSimpleState(e, allowed, StateCanceled)
	case EvExpire:
		return stepSimpleState(e, allowed, StateExpired)
	case EvTimeout:
		return stepSimpleState(e, allowed, StateUnknown)
	case EvQueryFilled, EvQueryCanceled, EvQueryExpired, EvQueryNotFound:
		return stepQueryEvent(e, ev, allowed, opts)
	default:
		return e.State, ErrInvalidTransition
	}
}

func stepQueryEvent(e *OrderEntry, ev LifecycleEvent, allowed []OrderState, opts StepOrderOptions) (OrderState, error) {
	switch ev {
	case EvQueryFilled:
		return stepQueryFilled(e, allowed, opts.FillTargetQty)
	case EvQueryCanceled:
		return stepQueryClosed(e, allowed, StateCanceled, opts.FillTargetQty)
	case EvQueryExpired:
		return stepQueryClosed(e, allowed, StateExpired, opts.FillTargetQty)
	case EvQueryNotFound:
		return stepQueryNotFound(e, allowed, opts)
	default:
		return e.State, ErrInvalidTransition
	}
}

func stepAck(e *OrderEntry, allowed []OrderState) (OrderState, error) {
	next := e.State
	if e.State == StatePendingNew {
		next = StateAcked
	}
	if !containsOrderState(allowed, next) {
		return e.State, ErrInvalidTransition
	}
	e.State = next
	e.Acked = true
	return next, nil
}

func stepReject(e *OrderEntry, allowed []OrderState) (OrderState, error) {
	if e.FilledQty.Ticks() > 0 {
		return e.State, ErrInvalidTransition
	}
	if !containsOrderState(allowed, StateRejected) {
		return e.State, ErrInvalidTransition
	}
	e.State = StateRejected
	e.Sent = false
	return StateRejected, nil
}

func stepFill(e *OrderEntry, allowed []OrderState, target fixed.Qty) (OrderState, error) {
	if e.OrderQty.Ticks() <= 0 || target.Ticks() <= e.FilledQty.Ticks() || target.Ticks() > e.OrderQty.Ticks() {
		return e.State, ErrPayloadInvalid
	}
	next := StatePartiallyFilled
	if target.Ticks() == e.OrderQty.Ticks() {
		next = StateFilled
	} else if e.State == StatePendingCancel {
		next = StatePendingCancel
	}
	if !containsOrderState(allowed, next) {
		return e.State, ErrInvalidTransition
	}
	e.FilledQty = target
	e.State = next
	return next, nil
}

func stepRaceFill(e *OrderEntry, allowed []OrderState, target fixed.Qty) (OrderState, error) {
	if e.OrderQty.Ticks() <= 0 || target.Ticks() <= e.FilledQty.Ticks() || target.Ticks() > e.OrderQty.Ticks() {
		return e.State, ErrPayloadInvalid
	}
	if !containsOrderState(allowed, StateCanceled) {
		return e.State, ErrInvalidTransition
	}
	e.FilledQty = target
	e.State = StateCanceled
	return StateCanceled, nil
}

func stepCancelRequested(e *OrderEntry, allowed []OrderState) (OrderState, error) {
	next := StatePendingCancel
	markCancelReq := true
	if e.State == StatePendingNew && !e.Sent {
		next = StateCanceled
		markCancelReq = false
	} else if e.State == StateUnknown {
		next = StateUnknown
	}
	if !containsOrderState(allowed, next) {
		return e.State, ErrInvalidTransition
	}
	e.State = next
	if markCancelReq {
		e.CancelReq = true
	}
	return next, nil
}

func stepCancelDenied(e *OrderEntry, allowed []OrderState) (OrderState, error) {
	next := StateUnknown
	if e.FilledQty.Ticks() > 0 {
		next = StatePartiallyFilled
	} else if e.Acked {
		next = StateAcked
	}
	if !containsOrderState(allowed, next) {
		return e.State, ErrInvalidTransition
	}
	e.State = next
	return next, nil
}

func stepSimpleState(e *OrderEntry, allowed []OrderState, next OrderState) (OrderState, error) {
	if !containsOrderState(allowed, next) {
		return e.State, ErrInvalidTransition
	}
	e.State = next
	return next, nil
}

func stepQueryFilled(e *OrderEntry, allowed []OrderState, target fixed.Qty) (OrderState, error) {
	if e.OrderQty.Ticks() <= 0 || target.Ticks() != e.OrderQty.Ticks() || target.Ticks() < e.FilledQty.Ticks() {
		return e.State, ErrPayloadInvalid
	}
	if !containsOrderState(allowed, StateFilled) {
		return e.State, ErrInvalidTransition
	}
	e.FilledQty = target
	e.State = StateFilled
	return StateFilled, nil
}

func stepQueryClosed(e *OrderEntry, allowed []OrderState, next OrderState, target fixed.Qty) (OrderState, error) {
	if target.Ticks() < e.FilledQty.Ticks() || target.Ticks() > e.OrderQty.Ticks() {
		return e.State, ErrPayloadInvalid
	}
	if !containsOrderState(allowed, next) {
		return e.State, ErrInvalidTransition
	}
	e.FilledQty = target
	e.State = next
	return next, nil
}

func stepQueryNotFound(e *OrderEntry, allowed []OrderState, opts StepOrderOptions) (OrderState, error) {
	if opts.FillTargetQty.Ticks() > 0 {
		return e.State, ErrPayloadInvalid
	}
	if !opts.NotFoundAuthoritative {
		if !containsOrderState(allowed, StateUnknown) {
			return e.State, ErrInvalidTransition
		}
		return StateUnknown, nil
	}
	if e.FilledQty.Ticks() > 0 || e.Acked || strings.TrimSpace(e.BrokerOrderID) != "" {
		return e.State, ErrPayloadInvalid
	}
	if e.Attempt+1 < opts.MaxAttempts {
		if !containsOrderState(allowed, StatePendingNew) {
			return e.State, ErrInvalidTransition
		}
		resetOrderForRetry(e)
		return StatePendingNew, nil
	}
	if !containsOrderState(allowed, StateRejected) {
		return e.State, ErrInvalidTransition
	}
	e.State = StateRejected
	e.Sent = false
	e.CancelReq = false
	return StateRejected, nil
}

func resetOrderForRetry(e *OrderEntry) {
	e.State = StatePendingNew
	e.Attempt++
	e.FilledQty = fixed.Qty{}
	e.FilledNotional = fixed.Notional{}
	e.AvgFillPrice = fixed.Price{}
	e.Sent = false
	e.Acked = false
	e.CancelReq = false
	e.BrokerOrgNo = ""
	e.BrokerOrderID = ""
	e.SentAtMicros = 0
}
