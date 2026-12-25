package spec

import (
	"errors"
	"fmt"
)

var ErrInvalidOrderEnum = errors.New("spec: invalid order enum")

type Side string

const (
	SideBuy  Side = "buy"
	SideSell Side = "sell"
)

func (s Side) Valid() bool {
	return s == SideBuy || s == SideSell
}

type OrderType string

const (
	OrderMarket    OrderType = "market"
	OrderLimit     OrderType = "limit"
	OrderStopLimit OrderType = "stop_limit"
)

func (o OrderType) Valid() bool {
	return o == OrderMarket || o == OrderLimit || o == OrderStopLimit
}

type TimeInForce string

const (
	TIFGTC      TimeInForce = "gtc"
	TIFIOC      TimeInForce = "ioc"
	TIFFOK      TimeInForce = "fok"
	TIFPostOnly TimeInForce = "post_only"
	TIFDay      TimeInForce = "day"
	TIFMOO      TimeInForce = "moo"
	TIFMOC      TimeInForce = "moc"
)

func (t TimeInForce) Valid() bool {
	switch t {
	case TIFGTC, TIFIOC, TIFFOK, TIFPostOnly, TIFDay, TIFMOO, TIFMOC:
		return true
	default:
		return false
	}
}

type MarginMode string

const (
	MarginCashOnly MarginMode = "cash_only"
	MarginCross    MarginMode = "cross"
	MarginIsolated MarginMode = "isolated"
)

func (m MarginMode) Valid() bool {
	return m == MarginCashOnly || m == MarginCross || m == MarginIsolated
}

type ProtocolClass string

const (
	OrderBookProtocol   ProtocolClass = "order_book"
	OnChainCLOBProtocol ProtocolClass = "onchain_clob"
)

func (p ProtocolClass) Valid() bool {
	return p == OrderBookProtocol || p == OnChainCLOBProtocol
}

type SettlementCycle string

const (
	SettlementT0              SettlementCycle = "T+0"
	SettlementT1              SettlementCycle = "T+1"
	SettlementT2              SettlementCycle = "T+2"
	SettlementSingleSlotFinal SettlementCycle = "single_slot_final"
)

func (s SettlementCycle) Valid() bool {
	switch s {
	case SettlementT0, SettlementT1, SettlementT2, SettlementSingleSlotFinal:
		return true
	default:
		return false
	}
}

type OrderState uint8

const (
	StateNone OrderState = iota
	StateDispatching
	StateSigned
	StateCancelSigned
	StateSubmitted
	StateAcked
	StatePartialFill
	StateFilled
	StateCancelPending
	StateCanceled
	StateRejected
	StateUnknownSubmit
	StateUnknownCancel
)

func (s OrderState) Valid() bool {
	return s <= StateUnknownCancel
}

func (s OrderState) String() string {
	switch s {
	case StateNone:
		return "StateNone"
	case StateDispatching:
		return "StateDispatching"
	case StateSigned:
		return "StateSigned"
	case StateCancelSigned:
		return "StateCancelSigned"
	case StateSubmitted:
		return "StateSubmitted"
	case StateAcked:
		return "StateAcked"
	case StatePartialFill:
		return "StatePartialFill"
	case StateFilled:
		return "StateFilled"
	case StateCancelPending:
		return "StateCancelPending"
	case StateCanceled:
		return "StateCanceled"
	case StateRejected:
		return "StateRejected"
	case StateUnknownSubmit:
		return "StateUnknownSubmit"
	case StateUnknownCancel:
		return "StateUnknownCancel"
	default:
		return ""
	}
}

func ParseOrderState(raw string) (OrderState, error) {
	switch raw {
	case "StateNone":
		return StateNone, nil
	case "StateDispatching":
		return StateDispatching, nil
	case "StateSigned":
		return StateSigned, nil
	case "StateCancelSigned":
		return StateCancelSigned, nil
	case "StateSubmitted":
		return StateSubmitted, nil
	case "StateAcked":
		return StateAcked, nil
	case "StatePartialFill":
		return StatePartialFill, nil
	case "StateFilled":
		return StateFilled, nil
	case "StateCancelPending":
		return StateCancelPending, nil
	case "StateCanceled":
		return StateCanceled, nil
	case "StateRejected":
		return StateRejected, nil
	case "StateUnknownSubmit":
		return StateUnknownSubmit, nil
	case "StateUnknownCancel":
		return StateUnknownCancel, nil
	default:
		return 0, fmt.Errorf("%w: %q", ErrInvalidOrderEnum, raw)
	}
}

func (s OrderState) MarshalText() ([]byte, error) {
	str := s.String()
	if str == "" {
		return nil, fmt.Errorf("%w: %d", ErrInvalidOrderEnum, s)
	}
	return []byte(str), nil
}

func (s *OrderState) UnmarshalText(text []byte) error {
	parsed, err := ParseOrderState(string(text))
	if err != nil {
		return err
	}
	*s = parsed
	return nil
}
