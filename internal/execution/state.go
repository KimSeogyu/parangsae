package execution

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	MaxReceiptBytes               = 1 << 20
	maxWALLineBytes               = 4 * 1024 * 1024
	DefaultMaxAttempts            = 2
	DefaultNotFoundAuthorityBound = 30 * time.Second
	maxConsecutiveStatusMisses    = 3
)

type Mode uint8

const (
	ModeBacktest Mode = iota + 1
	ModePaper
	ModeLive
)

func (m Mode) String() string {
	switch m {
	case ModeBacktest:
		return "backtest"
	case ModePaper:
		return "paper"
	case ModeLive:
		return "live"
	default:
		return "unknown"
	}
}

type OrderType uint8

const (
	OrderMarket OrderType = iota + 1
	OrderLimit
	OrderStop
	OrderStopLimit
)

type TimeInForce uint8

const (
	TIFDay TimeInForce = iota + 1
	TIFGTC
	TIFMOO
	TIFMOC
	TIFIOC
	TIFFOK
)

type OrderState uint8

const (
	StatePendingNew OrderState = iota + 1
	StateAcked
	StatePartiallyFilled
	StateFilled
	StatePendingCancel
	StateCanceled
	StateRejected
	StateExpired
	StateUnknown
)

func (s OrderState) IsValid() bool {
	return s >= StatePendingNew && s <= StateUnknown
}

func (s OrderState) IsWorking() bool {
	return s == StatePendingNew || s == StateAcked || s == StatePartiallyFilled || s == StatePendingCancel
}

func (s OrderState) IsTerminal() bool {
	return s == StateFilled || s == StateCanceled || s == StateRejected || s == StateExpired
}

func (s OrderState) String() string {
	switch s {
	case StatePendingNew:
		return "PendingNew"
	case StateAcked:
		return "Acked"
	case StatePartiallyFilled:
		return "PartiallyFilled"
	case StateFilled:
		return "Filled"
	case StatePendingCancel:
		return "PendingCancel"
	case StateCanceled:
		return "Canceled"
	case StateRejected:
		return "Rejected"
	case StateExpired:
		return "Expired"
	case StateUnknown:
		return "Unknown"
	default:
		return ""
	}
}

func ParseOrderState(raw string) (OrderState, error) {
	switch raw {
	case "PendingNew":
		return StatePendingNew, nil
	case "Acked":
		return StateAcked, nil
	case "PartiallyFilled":
		return StatePartiallyFilled, nil
	case "Filled":
		return StateFilled, nil
	case "PendingCancel":
		return StatePendingCancel, nil
	case "Canceled":
		return StateCanceled, nil
	case "Rejected":
		return StateRejected, nil
	case "Expired":
		return StateExpired, nil
	case "Unknown":
		return StateUnknown, nil
	default:
		return 0, fmt.Errorf("%w: unknown order state %q", ErrInvalidTransition, raw)
	}
}

func (s OrderState) MarshalJSON() ([]byte, error) {
	if s == 0 {
		return []byte("null"), nil
	}
	if !s.IsValid() {
		return nil, fmt.Errorf("%w: invalid order state %d", ErrInvalidTransition, s)
	}
	return json.Marshal(s.String())
}

func (s *OrderState) UnmarshalJSON(raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var str string
	if err := json.Unmarshal(trimmed, &str); err != nil {
		return err
	}
	parsed, err := ParseOrderState(str)
	if err != nil {
		return err
	}
	*s = parsed
	return nil
}

type LifecycleEvent uint8

const (
	EvAck LifecycleEvent = iota + 1
	EvFill
	EvCancelRequested
	EvCancelDenied
	EvCancelConfirmed
	EvReject
	EvExpire
	EvTimeout
	EvQueryFilled
	EvQueryCanceled
	EvQueryExpired
	EvQueryNotFound
	EvRaceFill
)

func (e LifecycleEvent) IsValid() bool {
	return e >= EvAck && e <= EvRaceFill
}

func (e LifecycleEvent) String() string {
	switch e {
	case EvAck:
		return "Ack"
	case EvFill:
		return "Fill"
	case EvCancelRequested:
		return "CancelRequested"
	case EvCancelDenied:
		return "CancelDenied"
	case EvCancelConfirmed:
		return "CancelConfirmed"
	case EvReject:
		return "Reject"
	case EvExpire:
		return "Expire"
	case EvTimeout:
		return "Timeout"
	case EvQueryFilled:
		return "QueryFilled"
	case EvQueryCanceled:
		return "QueryCanceled"
	case EvQueryExpired:
		return "QueryExpired"
	case EvQueryNotFound:
		return "QueryNotFound"
	case EvRaceFill:
		return "RaceFill"
	default:
		return ""
	}
}

func ParseLifecycleEvent(raw string) (LifecycleEvent, error) {
	switch raw {
	case "Ack":
		return EvAck, nil
	case "Fill":
		return EvFill, nil
	case "CancelRequested":
		return EvCancelRequested, nil
	case "CancelDenied":
		return EvCancelDenied, nil
	case "CancelConfirmed":
		return EvCancelConfirmed, nil
	case "Reject":
		return EvReject, nil
	case "Expire":
		return EvExpire, nil
	case "Timeout":
		return EvTimeout, nil
	case "QueryFilled":
		return EvQueryFilled, nil
	case "QueryCanceled":
		return EvQueryCanceled, nil
	case "QueryExpired":
		return EvQueryExpired, nil
	case "QueryNotFound":
		return EvQueryNotFound, nil
	case "RaceFill":
		return EvRaceFill, nil
	default:
		return 0, fmt.Errorf("%w: unknown lifecycle event %q", ErrInvalidTransition, raw)
	}
}

var (
	ErrInvalidTransition     = errors.New("execution: invalid order lifecycle transition")
	ErrPayloadInvalid        = errors.New("execution: invalid order report payload")
	ErrOrderRejected         = errors.New("execution: order rejected by broker")
	ErrCancelDenied          = errors.New("execution: cancel denied by broker")
	ErrOrderNotFound         = errors.New("execution: order not found at broker")
	ErrUnsafeLiveFlags       = errors.New("execution: live safety flags incomplete")
	ErrInvalidReceipt        = errors.New("execution: invalid or unverified proven receipt")
	ErrWALLocked             = errors.New("execution: wal file is locked by another process")
	ErrWALClosed             = errors.New("execution: wal is closed")
	ErrWALVenue              = errors.New("execution: wal belongs to another venue")
	ErrCorruptWAL            = errors.New("execution: corrupt wal record")
	ErrEmptyClientOrderID    = errors.New("execution: client order id required")
	ErrInvalidOrder          = errors.New("execution: invalid order request")
	ErrStaleApprovalEpoch    = errors.New("execution: stale approval halt epoch")
	ErrIntentConflict        = errors.New("execution: intent already has a live or unknown order")
	ErrNotReconciled         = errors.New("execution: broker reconciliation required before live dispatch")
	ErrReconcileMismatch     = errors.New("execution: local ledger diverges from broker account")
	ErrHalted                = errors.New("execution: executor is halted")
	ErrOperatorResetBlocked  = errors.New("execution: operator reset preconditions not met")
	ErrReduceOnlyViolation   = errors.New("execution: reduce-only order violates strict known exposure reduction")
	ErrMissingReferencePrice = errors.New("execution: positive expected reference price required")
	ErrDuplicateOrder        = errors.New("execution: duplicate client order id")
	ErrOrderNotionalCap      = errors.New("execution: order exceeds max-order-krw cap")
	ErrDailyLossKillSwitch   = errors.New("execution: daily loss kill-switch active")
	ErrAmbiguousOrder        = errors.New("execution: ambiguous unattributed broker order")
	ErrOrderNotSent          = errors.New("execution: order request never reached the broker")
	ErrStatusUnavailable     = errors.New("execution: broker order status temporarily unavailable")
	ErrStatusUnconfirmed     = errors.New("execution: working order status unconfirmed by the last sync")
)
