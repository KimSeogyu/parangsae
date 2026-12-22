package execution

func AllowedTransitions(cur OrderState, ev LifecycleEvent) []OrderState {
	if !cur.IsValid() || !ev.IsValid() {
		return nil
	}
	switch ev {
	case EvAck, EvFill, EvRaceFill:
		return allowedAckOrFillTransitions(cur, ev)
	case EvCancelRequested, EvCancelDenied, EvCancelConfirmed:
		return allowedCancelTransitions(cur, ev)
	case EvReject, EvExpire, EvTimeout:
		return allowedSimpleTransitions(cur, ev)
	case EvQueryFilled, EvQueryCanceled, EvQueryExpired, EvQueryNotFound:
		return allowedQueryTransitions(cur, ev)
	default:
		return nil
	}
}

func allowedAckOrFillTransitions(cur OrderState, ev LifecycleEvent) []OrderState {
	switch ev {
	case EvAck:
		if cur == StatePendingNew {
			return []OrderState{StateAcked}
		}
		if cur == StateAcked || cur == StatePartiallyFilled || cur == StatePendingCancel {
			return []OrderState{cur}
		}
	case EvFill:
		if cur == StatePendingNew || cur == StateAcked || cur == StatePartiallyFilled {
			return []OrderState{StateFilled, StatePartiallyFilled}
		}
		if cur == StatePendingCancel {
			return []OrderState{StateFilled, StatePendingCancel}
		}
	case EvRaceFill:
		if cur == StateCanceled {
			return []OrderState{StateCanceled}
		}
	}
	return nil
}

func allowedCancelTransitions(cur OrderState, ev LifecycleEvent) []OrderState {
	switch ev {
	case EvCancelRequested:
		if cur == StatePendingNew {
			return []OrderState{StateCanceled, StatePendingCancel}
		}
		if cur.IsWorking() {
			return []OrderState{StatePendingCancel}
		}
		if cur == StateUnknown {
			return []OrderState{StateUnknown}
		}
	case EvCancelDenied:
		if cur == StatePendingCancel {
			return []OrderState{StateAcked, StatePartiallyFilled, StateUnknown}
		}
	case EvCancelConfirmed:
		if cur == StatePendingCancel {
			return []OrderState{StateCanceled}
		}
	}
	return nil
}

func allowedSimpleTransitions(cur OrderState, ev LifecycleEvent) []OrderState {
	switch ev {
	case EvReject:
		if cur == StatePendingNew {
			return []OrderState{StateRejected}
		}
	case EvExpire:
		if cur.IsWorking() {
			return []OrderState{StateExpired}
		}
	case EvTimeout:
		if cur.IsWorking() || cur == StateUnknown {
			return []OrderState{StateUnknown}
		}
	}
	return nil
}

func allowedQueryTransitions(cur OrderState, ev LifecycleEvent) []OrderState {
	if cur != StateUnknown {
		return nil
	}
	switch ev {
	case EvQueryFilled:
		return []OrderState{StateFilled}
	case EvQueryCanceled:
		return []OrderState{StateCanceled}
	case EvQueryExpired:
		return []OrderState{StateExpired}
	case EvQueryNotFound:
		return []OrderState{StatePendingNew, StateRejected, StateUnknown}
	}
	return nil
}

func containsOrderState(allowed []OrderState, target OrderState) bool {
	for _, s := range allowed {
		if s == target {
			return true
		}
	}
	return false
}
