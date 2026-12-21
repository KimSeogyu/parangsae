package execution

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/timeline"
)

const (
	MaxReceiptBytes    = 1 << 20
	maxWALLineBytes    = 4 * 1024 * 1024
	DefaultMaxAttempts = 2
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
)

type TimeInForce uint8

const (
	TIFDay TimeInForce = iota + 1
	TIFGTC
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
)

func AllowedTransitions(cur OrderState, ev LifecycleEvent) []OrderState {
	if !cur.IsValid() || !ev.IsValid() {
		return nil
	}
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
	case EvQueryFilled:
		if cur == StateUnknown {
			return []OrderState{StateFilled}
		}
	case EvQueryCanceled:
		if cur == StateUnknown {
			return []OrderState{StateCanceled}
		}
	case EvQueryExpired:
		if cur == StateUnknown {
			return []OrderState{StateExpired}
		}
	case EvQueryNotFound:
		if cur == StateUnknown {
			return []OrderState{StatePendingNew, StateRejected, StateUnknown}
		}
	case EvRaceFill:
		if cur == StateCanceled {
			return []OrderState{StateCanceled}
		}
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

type OrderEntry struct {
	ClientOrderID string
	IntentID      string
	Attempt       int
	Symbol        string
	Market        instrument.Market
	Side          ledger.Side
	Type          OrderType
	TIF           TimeInForce
	OrderQty      fixed.Qty
	FilledQty     fixed.Qty
	LimitPrice    fixed.Price
	RefPrice      fixed.Price
	ExpectedPrice fixed.Price
	ExpectedCost  fixed.Notional
	ReduceOnly    bool
	ApprovalEpoch uint64
	State         OrderState
	Sent          bool
	Acked         bool
	CancelReq     bool
	BrokerOrgNo   string
	BrokerOrderID string
	SentAtMicros  timeline.UtcMicros
}

func StepOrder(e *OrderEntry, ev LifecycleEvent, fillTargetQty fixed.Qty, notFoundAuthoritative bool, maxAttempts int) (OrderState, error) {
	if e == nil {
		return 0, ErrInvalidTransition
	}
	allowed := AllowedTransitions(e.State, ev)
	if len(allowed) == 0 {
		return e.State, ErrInvalidTransition
	}
	switch ev {
	case EvAck:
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

	case EvReject:
		if e.FilledQty.Ticks() > 0 {
			return e.State, ErrInvalidTransition
		}
		next := StateRejected
		if !containsOrderState(allowed, next) {
			return e.State, ErrInvalidTransition
		}
		e.State = next
		e.Sent = false
		return next, nil

	case EvFill:
		if e.OrderQty.Ticks() <= 0 || fillTargetQty.Ticks() <= e.FilledQty.Ticks() || fillTargetQty.Ticks() > e.OrderQty.Ticks() {
			return e.State, ErrPayloadInvalid
		}
		var next OrderState
		if fillTargetQty.Ticks() == e.OrderQty.Ticks() {
			next = StateFilled
		} else if e.State == StatePendingCancel {
			next = StatePendingCancel
		} else {
			next = StatePartiallyFilled
		}
		if !containsOrderState(allowed, next) {
			return e.State, ErrInvalidTransition
		}
		e.FilledQty = fillTargetQty
		e.State = next
		return next, nil

	case EvRaceFill:
		if e.OrderQty.Ticks() <= 0 || fillTargetQty.Ticks() <= e.FilledQty.Ticks() || fillTargetQty.Ticks() > e.OrderQty.Ticks() {
			return e.State, ErrPayloadInvalid
		}
		next := StateCanceled
		if !containsOrderState(allowed, next) {
			return e.State, ErrInvalidTransition
		}
		e.FilledQty = fillTargetQty
		e.State = next
		return next, nil

	case EvCancelRequested:
		var next OrderState
		markCancelReq := false
		if e.State == StatePendingNew && !e.Sent {
			next = StateCanceled
		} else if e.State == StateUnknown {
			next = StateUnknown
			markCancelReq = true
		} else {
			next = StatePendingCancel
			markCancelReq = true
		}
		if !containsOrderState(allowed, next) {
			return e.State, ErrInvalidTransition
		}
		e.State = next
		if markCancelReq {
			e.CancelReq = true
		}
		return next, nil

	case EvCancelDenied:
		var next OrderState
		if e.FilledQty.Ticks() > 0 {
			next = StatePartiallyFilled
		} else if e.Acked {
			next = StateAcked
		} else {
			next = StateUnknown
		}
		if !containsOrderState(allowed, next) {
			return e.State, ErrInvalidTransition
		}
		e.State = next
		return next, nil

	case EvCancelConfirmed:
		next := StateCanceled
		if !containsOrderState(allowed, next) {
			return e.State, ErrInvalidTransition
		}
		e.State = next
		return next, nil

	case EvExpire:
		next := StateExpired
		if !containsOrderState(allowed, next) {
			return e.State, ErrInvalidTransition
		}
		e.State = next
		return next, nil

	case EvTimeout:
		next := StateUnknown
		if !containsOrderState(allowed, next) {
			return e.State, ErrInvalidTransition
		}
		e.State = next
		return next, nil

	case EvQueryFilled:
		if e.OrderQty.Ticks() <= 0 || fillTargetQty.Ticks() != e.OrderQty.Ticks() || fillTargetQty.Ticks() < e.FilledQty.Ticks() {
			return e.State, ErrPayloadInvalid
		}
		next := StateFilled
		if !containsOrderState(allowed, next) {
			return e.State, ErrInvalidTransition
		}
		e.FilledQty = fillTargetQty
		e.State = next
		return next, nil

	case EvQueryCanceled:
		if fillTargetQty.Ticks() < e.FilledQty.Ticks() || fillTargetQty.Ticks() > e.OrderQty.Ticks() {
			return e.State, ErrPayloadInvalid
		}
		next := StateCanceled
		if !containsOrderState(allowed, next) {
			return e.State, ErrInvalidTransition
		}
		e.FilledQty = fillTargetQty
		e.State = next
		return next, nil

	case EvQueryExpired:
		if fillTargetQty.Ticks() < e.FilledQty.Ticks() || fillTargetQty.Ticks() > e.OrderQty.Ticks() {
			return e.State, ErrPayloadInvalid
		}
		next := StateExpired
		if !containsOrderState(allowed, next) {
			return e.State, ErrInvalidTransition
		}
		e.FilledQty = fillTargetQty
		e.State = next
		return next, nil

	case EvQueryNotFound:
		if fillTargetQty.Ticks() > 0 {
			return e.State, ErrPayloadInvalid
		}
		if !notFoundAuthoritative {
			next := StateUnknown
			if !containsOrderState(allowed, next) {
				return e.State, ErrInvalidTransition
			}
			return next, nil
		}
		if e.FilledQty.Ticks() > 0 {
			return e.State, ErrPayloadInvalid
		}
		if e.Attempt+1 < maxAttempts {
			next := StatePendingNew
			if !containsOrderState(allowed, next) {
				return e.State, ErrInvalidTransition
			}
			e.State = next
			e.Attempt++
			e.Sent = false
			e.Acked = false
			e.CancelReq = false
			e.BrokerOrgNo = ""
			e.BrokerOrderID = ""
			e.SentAtMicros = 0
			return next, nil
		}
		next := StateRejected
		if !containsOrderState(allowed, next) {
			return e.State, ErrInvalidTransition
		}
		e.State = next
		e.Sent = false
		e.CancelReq = false
		return next, nil
	}
	return e.State, ErrInvalidTransition
}

type ReceiptProposition struct {
	Index  int  `json:"index"`
	Passed bool `json:"passed"`
}

type VerifiedReceipt struct {
	SHA256            string               `json:"-"`
	Status            string               `json:"status"`
	StrategyName      string               `json:"strategy_name"`
	HypothesisID      string               `json:"hypothesis_id"`
	PreregSHA256      string               `json:"prereg_sha256"`
	CumulativeTrialsM int                  `json:"cumulative_trials_m"`
	Propositions      []ReceiptProposition `json:"propositions"`
	NetExcessTicks    int64                `json:"net_excess_ticks"`
	verified          bool
}

func (r VerifiedReceipt) IsVerified() bool {
	return r.verified
}

func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func checkVerifiedReceiptFields(rec VerifiedReceipt, expectedStrategyName string) error {
	expected := strings.TrimSpace(expectedStrategyName)
	if expected == "" {
		return fmt.Errorf("%w: expected strategy name required", ErrInvalidReceipt)
	}
	if rec.Status != "PROVEN_VALID" {
		return fmt.Errorf("%w: status=%q", ErrInvalidReceipt, rec.Status)
	}
	if rec.StrategyName != expected {
		return fmt.Errorf("%w: strategy_name=%q want %q", ErrInvalidReceipt, rec.StrategyName, expected)
	}
	if strings.TrimSpace(rec.HypothesisID) == "" {
		return fmt.Errorf("%w: hypothesis_id required", ErrInvalidReceipt)
	}
	if !isLowerHex64(rec.PreregSHA256) {
		return fmt.Errorf("%w: prereg_sha256 must be 64-char lowercase hex", ErrInvalidReceipt)
	}
	if rec.CumulativeTrialsM < 1 {
		return fmt.Errorf("%w: cumulative_trials_m=%d < 1", ErrInvalidReceipt, rec.CumulativeTrialsM)
	}
	if len(rec.Propositions) != 4 {
		return fmt.Errorf("%w: propositions count=%d want 4", ErrInvalidReceipt, len(rec.Propositions))
	}
	for i := 0; i < 4; i++ {
		if rec.Propositions[i].Index != i+1 || !rec.Propositions[i].Passed {
			return fmt.Errorf("%w: proposition %d failed or out of sequence", ErrInvalidReceipt, i+1)
		}
	}
	if rec.NetExcessTicks <= 0 {
		return fmt.Errorf("%w: net_excess_ticks=%d <= 0", ErrInvalidReceipt, rec.NetExcessTicks)
	}
	return nil
}

func VerifyProvenReceiptBytes(raw []byte, expectedStrategyName string) (VerifiedReceipt, error) {
	if len(raw) == 0 || len(raw) > MaxReceiptBytes {
		return VerifiedReceipt{}, fmt.Errorf("%w: invalid receipt size %d", ErrInvalidReceipt, len(raw))
	}
	var rec VerifiedReceipt
	if err := json.Unmarshal(raw, &rec); err != nil {
		return VerifiedReceipt{}, fmt.Errorf("%w: %v", ErrInvalidReceipt, err)
	}
	if err := checkVerifiedReceiptFields(rec, expectedStrategyName); err != nil {
		return VerifiedReceipt{}, err
	}
	sum := sha256.Sum256(raw)
	rec.SHA256 = hex.EncodeToString(sum[:])
	rec.verified = true
	return rec, nil
}

func VerifyProvenReceiptFile(path string, expectedStrategyName string) (VerifiedReceipt, error) {
	if strings.TrimSpace(path) == "" {
		return VerifiedReceipt{}, fmt.Errorf("%w: empty receipt path", ErrInvalidReceipt)
	}
	f, err := os.Open(path)
	if err != nil {
		return VerifiedReceipt{}, fmt.Errorf("%w: %v", ErrInvalidReceipt, err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, MaxReceiptBytes+1))
	if err != nil {
		return VerifiedReceipt{}, fmt.Errorf("%w: %v", ErrInvalidReceipt, err)
	}
	return VerifyProvenReceiptBytes(raw, expectedStrategyName)
}

type LiveSafetyFlags struct {
	Mode            Mode
	ConfirmLive     bool
	MaxOrderKRW     fixed.Notional
	MaxDailyLossKRW fixed.Notional
	StrategyName    string
	Receipt         *VerifiedReceipt
	AllowUnverified bool
}

func (f LiveSafetyFlags) Validate() error {
	switch f.Mode {
	case ModeBacktest, ModePaper:
		return nil
	case ModeLive:
		if !f.ConfirmLive {
			return fmt.Errorf("%w: --confirm-live required", ErrUnsafeLiveFlags)
		}
		if f.MaxOrderKRW.Ticks() <= 0 {
			return fmt.Errorf("%w: positive --max-order-krw required", ErrUnsafeLiveFlags)
		}
		if f.MaxDailyLossKRW.Ticks() <= 0 {
			return fmt.Errorf("%w: positive --max-daily-loss-krw required", ErrUnsafeLiveFlags)
		}
		strat := strings.TrimSpace(f.StrategyName)
		if strat == "" || f.StrategyName != strat {
			return fmt.Errorf("%w: non-empty trimmed StrategyName required", ErrUnsafeLiveFlags)
		}
		if !f.AllowUnverified {
			if f.Receipt == nil || !f.Receipt.IsVerified() || !isLowerHex64(f.Receipt.SHA256) {
				return fmt.Errorf("%w: %w", ErrUnsafeLiveFlags, ErrInvalidReceipt)
			}
			if err := checkVerifiedReceiptFields(*f.Receipt, strat); err != nil {
				return fmt.Errorf("%w: %w", ErrUnsafeLiveFlags, err)
			}
		}
		return nil
	default:
		return fmt.Errorf("%w: mode unset", ErrUnsafeLiveFlags)
	}
}

type OrderRequest struct {
	ClientOrderID string
	IntentID      string
	ApprovalEpoch uint64
	Symbol        string
	Market        instrument.Market
	Side          ledger.Side
	Type          OrderType
	TIF           TimeInForce
	Qty           fixed.Qty
	LimitPrice    fixed.Price
	ExpectedPrice fixed.Price
	ExpectedCost  fixed.Notional
	DecisionTime  timeline.DecisionTime
	Date          timeline.Date
	ReduceOnly    bool
}

type OrderReport struct {
	ClientOrderID string
	BrokerOrgNo   string
	BrokerOrderID string
	State         OrderState
	FilledQty     fixed.Qty
	AvgFillPrice  fixed.Price
	Fee           fixed.Notional
	Tax           fixed.Notional
	RejectReason  string
	Timestamp     timeline.UtcMicros
}

type OpenBrokerOrder struct {
	BrokerOrgNo   string
	BrokerOrderID string
	Symbol        string
	Side          ledger.Side
	OrderQty      fixed.Qty
	FilledQty     fixed.Qty
	RemainingQty  fixed.Qty
}

type AccountState struct {
	Cash          fixed.Cash
	SettledT2Cash fixed.Cash
	Positions     map[string]fixed.Qty
	OpenOrders    []OpenBrokerOrder
}

type CancelRequest struct {
	ClientOrderID string
	BrokerOrgNo   string
	BrokerOrderID string
	Symbol        string
}

type ResidualRecord struct {
	ClientOrderID  string `json:"client_order_id"`
	Symbol         string `json:"symbol"`
	Side           uint8  `json:"side"`
	ExpectedTicks  int64  `json:"expected_ticks"`
	ActualTicks    int64  `json:"actual_ticks"`
	PriceDiffTicks int64  `json:"price_diff_ticks"`
	ExpectedCost   int64  `json:"expected_cost_ticks"`
	ActualCost     int64  `json:"actual_cost_ticks"`
	CostDiffTicks  int64  `json:"cost_diff_ticks"`
}

type ExecutionPort interface {
	Mode() Mode
	SubmitOrder(ctx context.Context, req OrderRequest) (OrderReport, error)
	CancelOrder(ctx context.Context, req CancelRequest) (OrderReport, error)
	QueryOrder(ctx context.Context, clientOrderID, brokerOrgNo, brokerOrderID string, date timeline.Date) (OrderReport, error)
	FetchAccountState(ctx context.Context) (AccountState, error)
}

type WALRecord struct {
	Kind               string             `json:"kind"`
	TimestampUs        timeline.UtcMicros `json:"ts_us,omitempty"`
	Date               string             `json:"date,omitempty"`
	ClientOrderID      string             `json:"client_order_id,omitempty"`
	IntentID           string             `json:"intent_id,omitempty"`
	Attempt            int                `json:"attempt,omitempty"`
	Symbol             string             `json:"symbol,omitempty"`
	Market             instrument.Market  `json:"market,omitempty"`
	Side               ledger.Side        `json:"side,omitempty"`
	OrderType          OrderType          `json:"order_type,omitempty"`
	TIF                TimeInForce        `json:"tif,omitempty"`
	ReduceOnly         bool               `json:"reduce_only,omitempty"`
	ApprovalEpoch      uint64             `json:"approval_epoch,omitempty"`
	State              OrderState         `json:"state,omitempty"`
	Sent               bool               `json:"sent,omitempty"`
	Acked              bool               `json:"acked,omitempty"`
	OrderQtyTicks      int64              `json:"order_qty_ticks,omitempty"`
	FillQtyTicks       int64              `json:"fill_qty_ticks,omitempty"`
	LimitPriceTicks    int64              `json:"limit_price_ticks,omitempty"`
	PriceTicks         int64              `json:"price_ticks,omitempty"`
	ExpectedPriceTicks int64              `json:"expected_price_ticks,omitempty"`
	ExpectedCostTicks  int64              `json:"expected_cost_ticks,omitempty"`
	BrokerOrgNo        string             `json:"broker_org_no,omitempty"`
	BrokerOrderID      string             `json:"broker_order_id,omitempty"`
	LossTicks          int64              `json:"loss_ticks,omitempty"`
	HaltEpoch          uint64             `json:"halt_epoch,omitempty"`
	Reason             string             `json:"reason,omitempty"`
}

func isOrderWALKind(kind string) bool {
	switch kind {
	case "PRE_SUBMIT", "REPORT", "TIMEOUT", "CANCEL_REQ", "CANCEL_CONFIRMED", "CANCEL_DENIED", "QUERY":
		return true
	default:
		return false
	}
}

func isControlWALKind(kind string) bool {
	switch kind {
	case "HALT", "OPERATOR_RESET", "DAILY_LOSS":
		return true
	default:
		return false
	}
}

func validateWALRecord(rec WALRecord) error {
	if isOrderWALKind(rec.Kind) {
		if strings.TrimSpace(rec.ClientOrderID) == "" {
			return ErrEmptyClientOrderID
		}
		if !rec.State.IsValid() {
			return fmt.Errorf("%w: invalid order state in %s record", ErrCorruptWAL, rec.Kind)
		}
		if rec.OrderQtyTicks < 0 || rec.FillQtyTicks < 0 || rec.LimitPriceTicks < 0 || rec.PriceTicks < 0 {
			return fmt.Errorf("%w: negative quantity or price ticks", ErrCorruptWAL)
		}
		return nil
	}
	if isControlWALKind(rec.Kind) {
		if rec.Kind == "DAILY_LOSS" && (strings.TrimSpace(rec.Date) == "" || rec.LossTicks < 0) {
			return fmt.Errorf("%w: invalid DAILY_LOSS record", ErrCorruptWAL)
		}
		return nil
	}
	return fmt.Errorf("%w: unknown wal record kind %q", ErrCorruptWAL, rec.Kind)
}

func flockFile(f *os.File, how int) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var flockErr error
	if err := rc.Control(func(fd uintptr) {
		for {
			flockErr = syscall.Flock(int(fd), how)
			if !errors.Is(flockErr, syscall.EINTR) {
				return
			}
		}
	}); err != nil {
		return err
	}
	if errors.Is(flockErr, syscall.EWOULDBLOCK) || errors.Is(flockErr, syscall.EAGAIN) {
		return fmt.Errorf("%w: %v", ErrWALLocked, flockErr)
	}
	return flockErr
}

func syncDir(dir string) error {
	df, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := df.Sync()
	closeErr := df.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func readWALLine(r *bufio.Reader, maxBytes int) ([]byte, bool, bool, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if err == nil {
			if len(buf) == 0 {
				if len(frag) > maxBytes {
					return nil, false, false, fmt.Errorf("%w: line exceeds %d bytes", ErrCorruptWAL, maxBytes)
				}
				out := make([]byte, len(frag))
				copy(out, frag)
				return out, true, false, nil
			}
			if len(buf)+len(frag) > maxBytes {
				return nil, false, false, fmt.Errorf("%w: line exceeds %d bytes", ErrCorruptWAL, maxBytes)
			}
			buf = append(buf, frag...)
			return buf, true, false, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			if len(buf)+len(frag) > maxBytes {
				return nil, false, false, fmt.Errorf("%w: line exceeds %d bytes", ErrCorruptWAL, maxBytes)
			}
			buf = append(buf, frag...)
			continue
		}
		if errors.Is(err, io.EOF) {
			if len(buf)+len(frag) > maxBytes {
				return nil, false, false, fmt.Errorf("%w: line exceeds %d bytes", ErrCorruptWAL, maxBytes)
			}
			buf = append(buf, frag...)
			if len(buf) == 0 {
				return nil, false, true, nil
			}
			return buf, false, true, nil
		}
		return nil, false, false, err
	}
}

type WAL struct {
	mu          sync.Mutex
	path        string
	file        *os.File
	hadTornTail bool
	closed      bool
	seen        map[string]OrderState
	records     []WALRecord
}

func OpenWAL(path string) (*WAL, error) {
	w := &WAL{
		path: path,
		seen: make(map[string]OrderState),
	}
	if strings.TrimSpace(path) == "" {
		return w, nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("wal mkdir: %w", err)
	}
	created := false
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("wal open: %w", err)
		}
		f, err = os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, fmt.Errorf("wal open: %w", err)
		}
	} else {
		created = true
	}

	cleanupOnErr := func() {
		_ = flockFile(f, syscall.LOCK_UN)
		_ = f.Close()
	}

	if err := flockFile(f, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, err
	}
	if created {
		if err := f.Sync(); err != nil {
			cleanupOnErr()
			return nil, fmt.Errorf("wal sync new file: %w", err)
		}
		if err := syncDir(dir); err != nil {
			cleanupOnErr()
			return nil, fmt.Errorf("wal sync dir: %w", err)
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		cleanupOnErr()
		return nil, err
	}

	br := bufio.NewReaderSize(f, 64*1024)
	var validOffset int64
	for {
		rawLine, hasNL, atEOF, err := readWALLine(br, maxWALLineBytes)
		if err != nil {
			cleanupOnErr()
			return nil, err
		}
		if atEOF && len(rawLine) == 0 {
			break
		}
		if !hasNL {
			if err := f.Truncate(validOffset); err != nil {
				cleanupOnErr()
				return nil, fmt.Errorf("wal truncate torn tail: %w", err)
			}
			if err := f.Sync(); err != nil {
				cleanupOnErr()
				return nil, fmt.Errorf("wal sync torn tail: %w", err)
			}
			w.hadTornTail = true
			break
		}

		_, peekErr := br.Peek(1)
		isFinalLine := errors.Is(peekErr, io.EOF)
		if peekErr != nil && !isFinalLine {
			cleanupOnErr()
			return nil, fmt.Errorf("wal read: %w", peekErr)
		}

		trimmed := bytes.TrimSpace(rawLine)
		if len(trimmed) == 0 {
			validOffset += int64(len(rawLine))
			continue
		}

		var rec WALRecord
		if err := json.Unmarshal(trimmed, &rec); err != nil {
			if isFinalLine {
				if tErr := f.Truncate(validOffset); tErr != nil {
					cleanupOnErr()
					return nil, fmt.Errorf("wal truncate corrupt tail: %w", tErr)
				}
				if sErr := f.Sync(); sErr != nil {
					cleanupOnErr()
					return nil, fmt.Errorf("wal sync corrupt tail: %w", sErr)
				}
				w.hadTornTail = true
				break
			}
			cleanupOnErr()
			return nil, fmt.Errorf("%w: %v", ErrCorruptWAL, err)
		}
		if err := validateWALRecord(rec); err != nil {
			cleanupOnErr()
			return nil, err
		}
		validOffset += int64(len(rawLine))
		w.records = append(w.records, rec)
		if rec.ClientOrderID != "" {
			w.seen[rec.ClientOrderID] = rec.State
		}
	}

	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		cleanupOnErr()
		return nil, err
	}
	w.file = f
	return w, nil
}

func (w *WAL) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if w.file == nil {
		return nil
	}
	uErr := flockFile(w.file, syscall.LOCK_UN)
	cErr := w.file.Close()
	w.file = nil
	if uErr != nil {
		return uErr
	}
	return cErr
}

func (w *WAL) HadTornTail() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.hadTornTail
}

func (w *WAL) Has(clientOrderID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.seen[clientOrderID]
	return ok
}

func (w *WAL) Records() []WALRecord {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]WALRecord, len(w.records))
	copy(out, w.records)
	return out
}

func (w *WAL) Append(rec WALRecord) error {
	if err := validateWALRecord(rec); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return ErrWALClosed
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if len(b) > maxWALLineBytes {
		return fmt.Errorf("%w: encoded record exceeds %d bytes", ErrCorruptWAL, maxWALLineBytes)
	}
	if w.file != nil {
		prevOffset, err := w.file.Seek(0, io.SeekEnd)
		if err != nil {
			return err
		}
		if n, err := w.file.Write(b); err != nil {
			if n > 0 {
				_ = w.file.Truncate(prevOffset)
			}
			return err
		}
		if err := w.file.Sync(); err != nil {
			return err
		}
	}
	w.records = append(w.records, rec)
	if rec.ClientOrderID != "" {
		w.seen[rec.ClientOrderID] = rec.State
	}
	return nil
}

func nowUtcMicros() timeline.UtcMicros {
	return timeline.UtcMicros(time.Now().UTC().UnixMicro())
}

type GuardedExecutor struct {
	opMu            sync.Mutex
	stateMu         sync.Mutex
	port            ExecutionPort
	flags           LiveSafetyFlags
	wal             *WAL
	maxAttempts     int
	reconciled      bool
	halted          bool
	alert           bool
	foreignOpen     bool
	haltEpoch       uint64
	dailyLossByDate map[string]int64
	orders          map[string]*OrderEntry
	intentApproved  map[string]int64
	residuals       []ResidualRecord
}

func NewGuardedExecutor(port ExecutionPort, flags LiveSafetyFlags, wal *WAL) (*GuardedExecutor, error) {
	if port == nil {
		return nil, fmt.Errorf("%w: nil execution port", ErrUnsafeLiveFlags)
	}
	if err := flags.Validate(); err != nil {
		return nil, err
	}
	if port.Mode() != flags.Mode {
		return nil, fmt.Errorf("%w: port mode %s != flags mode %s", ErrUnsafeLiveFlags, port.Mode(), flags.Mode)
	}
	g := &GuardedExecutor{
		port:            port,
		flags:           flags,
		wal:             wal,
		maxAttempts:     DefaultMaxAttempts,
		reconciled:      flags.Mode != ModeLive,
		dailyLossByDate: make(map[string]int64),
		orders:          make(map[string]*OrderEntry),
		intentApproved:  make(map[string]int64),
	}
	if wal != nil {
		if err := g.replayWALStartup(wal); err != nil {
			return nil, err
		}
	}
	return g, nil
}

func (g *GuardedExecutor) replayWALStartup(wal *WAL) error {
	records := wal.Records()
	capTicks := g.flags.MaxDailyLossKRW.Ticks()
	for _, rec := range records {
		if rec.HaltEpoch > g.haltEpoch {
			g.haltEpoch = rec.HaltEpoch
		}
		switch {
		case isOrderWALKind(rec.Kind):
			e := g.orders[rec.ClientOrderID]
			if e == nil {
				e = &OrderEntry{ClientOrderID: rec.ClientOrderID}
				g.orders[rec.ClientOrderID] = e
			}
			if rec.IntentID != "" {
				e.IntentID = rec.IntentID
			}
			if rec.Attempt > e.Attempt {
				e.Attempt = rec.Attempt
			}
			if rec.Symbol != "" {
				e.Symbol = rec.Symbol
			}
			if rec.Market != 0 {
				e.Market = rec.Market
			}
			if rec.Side != 0 {
				e.Side = rec.Side
			}
			if rec.OrderType != 0 {
				e.Type = rec.OrderType
			}
			if rec.TIF != 0 {
				e.TIF = rec.TIF
			}
			if rec.ReduceOnly {
				e.ReduceOnly = true
			}
			if rec.ApprovalEpoch != 0 {
				e.ApprovalEpoch = rec.ApprovalEpoch
			}
			if rec.OrderQtyTicks > 0 {
				q, err := fixed.NewQty(rec.OrderQtyTicks)
				if err != nil {
					return err
				}
				e.OrderQty = q
				if e.IntentID != "" && g.intentApproved[e.IntentID] == 0 {
					g.intentApproved[e.IntentID] = rec.OrderQtyTicks
				}
			}
			if rec.FillQtyTicks > e.FilledQty.Ticks() {
				fq, err := fixed.NewQty(rec.FillQtyTicks)
				if err != nil {
					return err
				}
				e.FilledQty = fq
			}
			if rec.LimitPriceTicks > 0 {
				lp, err := fixed.NewPrice(rec.LimitPriceTicks)
				if err != nil {
					return err
				}
				e.LimitPrice = lp
			}
			if rec.ExpectedPriceTicks > 0 {
				ep, err := fixed.NewPrice(rec.ExpectedPriceTicks)
				if err != nil {
					return err
				}
				e.ExpectedPrice = ep
			}
			if rec.ExpectedCostTicks > 0 {
				ec, err := fixed.NewNotional(rec.ExpectedCostTicks)
				if err != nil {
					return err
				}
				e.ExpectedCost = ec
			}
			if rec.Kind == "PRE_SUBMIT" {
				if rec.PriceTicks > 0 {
					rp, err := fixed.NewPrice(rec.PriceTicks)
					if err != nil {
						return err
					}
					e.RefPrice = rp
				}
				if rec.TimestampUs > 0 {
					e.SentAtMicros = rec.TimestampUs
				}
				e.Sent = true
			} else if rec.Sent {
				e.Sent = true
			}
			if rec.Acked || rec.State == StateAcked {
				e.Acked = true
			}
			if rec.Kind == "CANCEL_REQ" {
				e.CancelReq = true
			}
			if rec.BrokerOrgNo != "" {
				e.BrokerOrgNo = rec.BrokerOrgNo
			}
			if rec.BrokerOrderID != "" {
				e.BrokerOrderID = rec.BrokerOrderID
			}
			e.State = rec.State
			if e.State == StateRejected || (e.State == StatePendingNew && rec.Kind == "QUERY" && !rec.Sent) {
				e.Sent = false
			}

		case rec.Kind == "DAILY_LOSS":
			sum, err := fixed.CheckedAdd(g.dailyLossByDate[rec.Date], rec.LossTicks)
			if err != nil {
				return err
			}
			g.dailyLossByDate[rec.Date] = sum
			if capTicks > 0 && sum >= capTicks {
				g.halted = true
				if g.haltEpoch == 0 {
					g.haltEpoch = 1
				}
			}

		case rec.Kind == "HALT":
			g.halted = true
			g.alert = true
			if g.haltEpoch == 0 {
				g.haltEpoch = 1
			}

		case rec.Kind == "OPERATOR_RESET":
			if capTicks <= 0 || g.dailyLossByDate[rec.Date] < capTicks {
				g.halted = false
				g.alert = false
			}
		}
	}

	cids := make([]string, 0, len(g.orders))
	for cid := range g.orders {
		cids = append(cids, cid)
	}
	sort.Strings(cids)

	needStartupHalt := false
	needStartupAlert := false
	for _, cid := range cids {
		e := g.orders[cid]
		if (e.State == StatePendingNew && e.Sent) || e.State == StateUnknown {
			e.State = StateUnknown
			needStartupHalt = true
			needStartupAlert = true
		}
	}
	if wal.HadTornTail() {
		needStartupHalt = true
		needStartupAlert = true
	}
	if needStartupHalt {
		g.halted = true
		if needStartupAlert {
			g.alert = true
		}
		g.haltEpoch++
	} else if g.halted && g.haltEpoch == 0 {
		g.haltEpoch = 1
	}
	return nil
}

func (g *GuardedExecutor) latchHaltLocked(reason string, raiseAlert bool) error {
	g.halted = true
	if raiseAlert {
		g.alert = true
	}
	g.haltEpoch++
	if g.wal != nil {
		return g.wal.Append(WALRecord{
			Kind:        "HALT",
			TimestampUs: nowUtcMicros(),
			HaltEpoch:   g.haltEpoch,
			Reason:      reason,
		})
	}
	return nil
}

func (g *GuardedExecutor) hasUnknownOrderLocked() bool {
	for _, e := range g.orders {
		if e.State == StateUnknown {
			return true
		}
	}
	return false
}

func (g *GuardedExecutor) IsHalted() bool {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	return g.halted
}

func (g *GuardedExecutor) IsAlerted() bool {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	return g.alert
}

func (g *GuardedExecutor) IsReconciled() bool {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	return g.reconciled
}

func (g *GuardedExecutor) CurrentHaltEpoch() uint64 {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	return g.haltEpoch
}

func (g *GuardedExecutor) DailyLoss(date timeline.Date) fixed.Cash {
	if date.IsZero() {
		return fixed.Cash{}
	}
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	return fixed.NewCash(g.dailyLossByDate[date.ISO()])
}

func (g *GuardedExecutor) Order(clientOrderID string) (OrderEntry, bool) {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	e, ok := g.orders[clientOrderID]
	if !ok || e == nil {
		return OrderEntry{}, false
	}
	return *e, true
}

func (g *GuardedExecutor) Residuals() []ResidualRecord {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	out := make([]ResidualRecord, len(g.residuals))
	copy(out, g.residuals)
	return out
}

func isOpenAtVenueLocal(e *OrderEntry) bool {
	if e == nil {
		return false
	}
	return e.State == StateAcked ||
		e.State == StatePartiallyFilled ||
		e.State == StatePendingCancel ||
		(e.State == StatePendingNew && e.Sent)
}

func (g *GuardedExecutor) Reconcile(ctx context.Context, local *ledger.Ledger, cashToleranceTicks int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	g.opMu.Lock()
	defer g.opMu.Unlock()

	if local == nil {
		return fmt.Errorf("%w: nil local ledger", ErrReconcileMismatch)
	}
	if cashToleranceTicks < 0 {
		return fmt.Errorf("%w: negative cash tolerance %d", ErrReconcileMismatch, cashToleranceTicks)
	}

	remote, err := g.port.FetchAccountState(ctx)
	if err != nil {
		return err
	}

	g.stateMu.Lock()
	defer g.stateMu.Unlock()

	failMismatch := func(hasForeign bool, reason string) error {
		g.foreignOpen = hasForeign
		g.reconciled = false
		_ = g.latchHaltLocked("reconcile_mismatch:"+reason, true)
		return fmt.Errorf("%w: %s", ErrReconcileMismatch, reason)
	}

	localOpenByBrokerID := make(map[string]*OrderEntry)
	cids := make([]string, 0, len(g.orders))
	for cid := range g.orders {
		cids = append(cids, cid)
	}
	sort.Strings(cids)

	var firstUnknownCID string
	var missingBrokerIDCID string
	for _, cid := range cids {
		e := g.orders[cid]
		if e.State == StateUnknown && firstUnknownCID == "" {
			firstUnknownCID = cid
		}
		if isOpenAtVenueLocal(e) {
			if e.BrokerOrderID == "" {
				if missingBrokerIDCID == "" {
					missingBrokerIDCID = cid
				}
			} else {
				localOpenByBrokerID[e.BrokerOrderID] = e
			}
		}
	}

	hasForeign := false
	matchedLocal := make(map[string]bool, len(localOpenByBrokerID))
	var openOrderErrReason string
	for _, ro := range remote.OpenOrders {
		if ro.BrokerOrderID == "" {
			hasForeign = true
			if openOrderErrReason == "" {
				openOrderErrReason = "foreign broker open order with empty id"
			}
			continue
		}
		le, ok := localOpenByBrokerID[ro.BrokerOrderID]
		if !ok || matchedLocal[ro.BrokerOrderID] {
			hasForeign = true
			if openOrderErrReason == "" {
				openOrderErrReason = fmt.Sprintf("foreign broker open order %s", ro.BrokerOrderID)
			}
			continue
		}
		if ro.BrokerOrgNo != "" && le.BrokerOrgNo != "" && ro.BrokerOrgNo != le.BrokerOrgNo {
			hasForeign = true
			if openOrderErrReason == "" {
				openOrderErrReason = fmt.Sprintf("broker org mismatch on %s", ro.BrokerOrderID)
			}
			continue
		}
		matchedLocal[ro.BrokerOrderID] = true
		if ro.Symbol != "" && le.Symbol != "" && ro.Symbol != le.Symbol {
			if openOrderErrReason == "" {
				openOrderErrReason = fmt.Sprintf("open order %s symbol local=%s remote=%s", ro.BrokerOrderID, le.Symbol, ro.Symbol)
			}
		}
		if ro.Side != 0 && le.Side != 0 && ro.Side != le.Side {
			if openOrderErrReason == "" {
				openOrderErrReason = fmt.Sprintf("open order %s side mismatch", ro.BrokerOrderID)
			}
		}
		if ro.OrderQty.Ticks() > 0 && ro.OrderQty.Ticks() != le.OrderQty.Ticks() {
			if openOrderErrReason == "" {
				openOrderErrReason = fmt.Sprintf("open order %s qty local=%d remote=%d", ro.BrokerOrderID, le.OrderQty.Ticks(), ro.OrderQty.Ticks())
			}
		}
		if ro.FilledQty.Ticks() != le.FilledQty.Ticks() {
			if openOrderErrReason == "" {
				openOrderErrReason = fmt.Sprintf("open order %s filled qty local=%d remote=%d", ro.BrokerOrderID, le.FilledQty.Ticks(), ro.FilledQty.Ticks())
			}
		}
	}

	if firstUnknownCID != "" {
		return failMismatch(hasForeign, fmt.Sprintf("unresolved Unknown order %s", firstUnknownCID))
	}
	if hasForeign || openOrderErrReason != "" {
		return failMismatch(hasForeign, openOrderErrReason)
	}
	if missingBrokerIDCID != "" {
		return failMismatch(false, fmt.Sprintf("working local order %s missing broker id", missingBrokerIDCID))
	}
	for _, cid := range cids {
		e := g.orders[cid]
		if isOpenAtVenueLocal(e) && !matchedLocal[e.BrokerOrderID] {
			return failMismatch(false, fmt.Sprintf("missing working order %s (broker=%s) at venue", cid, e.BrokerOrderID))
		}
	}

	pendingCash, err := local.PendingCash()
	if err != nil {
		return err
	}
	localTotalCash, err := fixed.CheckedAdd(local.Cash.Ticks(), pendingCash.Ticks())
	if err != nil {
		return err
	}
	remoteCashTicks := remote.SettledT2Cash.Ticks()
	if remoteCashTicks == 0 && remote.Cash.Ticks() > 0 {
		remoteCashTicks = remote.Cash.Ticks()
	}
	cashDiff, err := fixed.CheckedSub(localTotalCash, remoteCashTicks)
	if err != nil {
		return err
	}
	if cashDiff < 0 {
		cashDiff = -cashDiff
	}
	if cashDiff > cashToleranceTicks {
		return failMismatch(false, fmt.Sprintf("cash local=%d remote=%d", localTotalCash, remoteCashTicks))
	}

	symSet := make(map[string]bool, len(local.Positions)+len(remote.Positions))
	for sym := range local.Positions {
		symSet[sym] = true
	}
	for sym := range remote.Positions {
		symSet[sym] = true
	}
	syms := make([]string, 0, len(symSet))
	for sym := range symSet {
		syms = append(syms, sym)
	}
	sort.Strings(syms)
	for _, sym := range syms {
		var localQty int64
		if pos := local.Positions[sym]; pos != nil {
			localQty = pos.Qty.Ticks()
		}
		remoteQty := remote.Positions[sym].Ticks()
		if localQty != remoteQty {
			return failMismatch(false, fmt.Sprintf("%s qty local=%d remote=%d", sym, localQty, remoteQty))
		}
	}

	g.foreignOpen = false
	g.reconciled = true
	return nil
}

func (g *GuardedExecutor) OperatorReset(date timeline.Date) error {
	g.opMu.Lock()
	defer g.opMu.Unlock()
	g.stateMu.Lock()
	defer g.stateMu.Unlock()

	if date.IsZero() {
		return fmt.Errorf("%w: valid trading date required", ErrOperatorResetBlocked)
	}
	if !g.reconciled {
		return fmt.Errorf("%w: %w", ErrOperatorResetBlocked, ErrNotReconciled)
	}
	if g.hasUnknownOrderLocked() {
		return fmt.Errorf("%w: unresolved Unknown order present", ErrOperatorResetBlocked)
	}
	if g.foreignOpen {
		return fmt.Errorf("%w: foreign open order present", ErrOperatorResetBlocked)
	}
	capTicks := g.flags.MaxDailyLossKRW.Ticks()
	if (g.flags.Mode == ModeLive || capTicks > 0) && capTicks > 0 && g.dailyLossByDate[date.ISO()] >= capTicks {
		return fmt.Errorf("%w: %w", ErrOperatorResetBlocked, ErrDailyLossKillSwitch)
	}
	if g.wal != nil {
		if err := g.wal.Append(WALRecord{
			Kind:        "OPERATOR_RESET",
			TimestampUs: nowUtcMicros(),
			Date:        date.ISO(),
			HaltEpoch:   g.haltEpoch,
		}); err != nil {
			return err
		}
	}
	g.halted = false
	g.alert = false
	return nil
}

func (g *GuardedExecutor) AddDailyLoss(date timeline.Date, lossDelta fixed.Cash) error {
	if date.IsZero() {
		return fmt.Errorf("%w: zero date", ErrInvalidOrder)
	}
	if lossDelta.Ticks() < 0 {
		return fixed.ErrNegative
	}
	g.opMu.Lock()
	defer g.opMu.Unlock()
	g.stateMu.Lock()
	defer g.stateMu.Unlock()

	dateKey := date.ISO()
	nextLoss, err := fixed.CheckedAdd(g.dailyLossByDate[dateKey], lossDelta.Ticks())
	if err != nil {
		return err
	}
	if g.wal != nil {
		if err := g.wal.Append(WALRecord{
			Kind:        "DAILY_LOSS",
			TimestampUs: nowUtcMicros(),
			Date:        dateKey,
			LossTicks:   lossDelta.Ticks(),
			HaltEpoch:   g.haltEpoch,
		}); err != nil {
			return err
		}
	}
	g.dailyLossByDate[dateKey] = nextLoss
	capTicks := g.flags.MaxDailyLossKRW.Ticks()
	if capTicks > 0 && nextLoss >= capTicks {
		if err := g.latchHaltLocked("daily_loss_cap:"+dateKey, true); err != nil {
			return err
		}
	}
	return nil
}

func (g *GuardedExecutor) recordResidualLocked(clientOrderID, symbol string, side ledger.Side, expectedPrice, actualPrice fixed.Price, expectedCost, fee, tax fixed.Notional) {
	actualCost, err := fixed.CheckedAdd(fee.Ticks(), tax.Ticks())
	if err != nil {
		return
	}
	priceDiff, err := fixed.CheckedSub(actualPrice.Ticks(), expectedPrice.Ticks())
	if err != nil {
		return
	}
	costDiff, err := fixed.CheckedSub(actualCost, expectedCost.Ticks())
	if err != nil {
		return
	}
	g.residuals = append(g.residuals, ResidualRecord{
		ClientOrderID:  clientOrderID,
		Symbol:         symbol,
		Side:           uint8(side),
		ExpectedTicks:  expectedPrice.Ticks(),
		ActualTicks:    actualPrice.Ticks(),
		PriceDiffTicks: priceDiff,
		ExpectedCost:   expectedCost.Ticks(),
		ActualCost:     actualCost,
		CostDiffTicks:  costDiff,
	})
}

func (g *GuardedExecutor) Dispatch(ctx context.Context, local *ledger.Ledger, req OrderRequest) (OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	g.opMu.Lock()
	defer g.opMu.Unlock()

	g.stateMu.Lock()

	if g.flags.Mode == ModeLive && !g.reconciled {
		g.stateMu.Unlock()
		return OrderReport{}, ErrNotReconciled
	}
	if strings.TrimSpace(req.ClientOrderID) == "" {
		g.stateMu.Unlock()
		return OrderReport{}, ErrEmptyClientOrderID
	}
	if _, exists := g.orders[req.ClientOrderID]; exists || (g.wal != nil && g.wal.Has(req.ClientOrderID)) {
		g.stateMu.Unlock()
		return OrderReport{}, fmt.Errorf("%w: %s", ErrDuplicateOrder, req.ClientOrderID)
	}
	if strings.TrimSpace(req.Symbol) == "" {
		g.stateMu.Unlock()
		return OrderReport{}, fmt.Errorf("%w: empty symbol", ErrInvalidOrder)
	}
	if req.Side != ledger.SideBuy && req.Side != ledger.SideSell {
		g.stateMu.Unlock()
		return OrderReport{}, fmt.Errorf("%w: invalid side %d", ErrInvalidOrder, req.Side)
	}
	if req.Qty.Ticks() <= 0 {
		g.stateMu.Unlock()
		return OrderReport{}, fmt.Errorf("%w: non-positive qty", ErrInvalidOrder)
	}
	isKRX := req.Market != instrument.MarketUS
	if isKRX && req.Qty.Ticks()%fixed.Scale != 0 {
		g.stateMu.Unlock()
		return OrderReport{}, fmt.Errorf("%w: fractional KRX qty %d", ErrInvalidOrder, req.Qty.Ticks())
	}
	if (g.flags.Mode == ModeLive || req.ApprovalEpoch != 0) && req.ApprovalEpoch != g.haltEpoch {
		curEp := g.haltEpoch
		g.stateMu.Unlock()
		return OrderReport{}, fmt.Errorf("%w: approval=%d current=%d", ErrStaleApprovalEpoch, req.ApprovalEpoch, curEp)
	}
	if g.halted && !req.ReduceOnly {
		g.stateMu.Unlock()
		return OrderReport{}, ErrHalted
	}
	if req.ReduceOnly {
		if local == nil {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: nil local ledger", ErrReduceOnlyViolation)
		}
		if g.hasUnknownOrderLocked() {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: unresolved Unknown order exposure", ErrReduceOnlyViolation)
		}
		if g.foreignOpen {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: foreign open order exposure", ErrReduceOnlyViolation)
		}
		if req.Side != ledger.SideSell {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: reduce-only order must be sell", ErrReduceOnlyViolation)
		}
		var workingSellRem int64
		for _, e := range g.orders {
			if e.Symbol != req.Symbol || !e.State.IsWorking() {
				continue
			}
			if e.Side == ledger.SideBuy {
				g.stateMu.Unlock()
				return OrderReport{}, fmt.Errorf("%w: working buy order exists on %s", ErrReduceOnlyViolation, req.Symbol)
			}
			rem := e.OrderQty.Ticks() - e.FilledQty.Ticks()
			if rem > 0 {
				var addErr error
				workingSellRem, addErr = fixed.CheckedAdd(workingSellRem, rem)
				if addErr != nil {
					g.stateMu.Unlock()
					return OrderReport{}, addErr
				}
			}
		}
		var localPosTicks int64
		if pos := local.Positions[req.Symbol]; pos != nil {
			localPosTicks = pos.Qty.Ticks()
		}
		availTicks := localPosTicks - workingSellRem
		if availTicks <= 0 || req.Qty.Ticks() > availTicks {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: qty=%d exceeds reducible=%d", ErrReduceOnlyViolation, req.Qty.Ticks(), availTicks)
		}
	}

	var refPrice fixed.Price
	switch req.Type {
	case OrderLimit:
		if req.LimitPrice.Ticks() <= 0 {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: limit order requires positive limit price", ErrInvalidOrder)
		}
		if isKRX {
			effMarket := req.Market
			if effMarket == 0 {
				effMarket = instrument.MarketKRXKOSPI
			}
			effDate := req.Date
			if effDate.IsZero() {
				effDate = timeline.DateFromKSTMicros(nowUtcMicros())
			}
			if !instrument.IsOnKRXTickGrid(req.LimitPrice, effMarket, effDate) {
				g.stateMu.Unlock()
				return OrderReport{}, fmt.Errorf("%w: limit price %d off KRX tick grid", ErrInvalidOrder, req.LimitPrice.Ticks())
			}
		}
		refPrice = req.LimitPrice
		if req.ExpectedPrice.Ticks() > refPrice.Ticks() {
			refPrice = req.ExpectedPrice
		}
	case OrderMarket:
		if !req.LimitPrice.IsZero() {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: market order must not set limit price", ErrInvalidOrder)
		}
		if req.ExpectedPrice.Ticks() <= 0 {
			g.stateMu.Unlock()
			return OrderReport{}, ErrMissingReferencePrice
		}
		refPrice = req.ExpectedPrice
	default:
		g.stateMu.Unlock()
		return OrderReport{}, fmt.Errorf("%w: unknown order type %d", ErrInvalidOrder, req.Type)
	}

	notional, err := fixed.CalcNotional(refPrice, req.Qty)
	if err != nil {
		g.stateMu.Unlock()
		return OrderReport{}, err
	}
	if (g.flags.Mode == ModeLive || g.flags.MaxOrderKRW.Ticks() > 0) && notional.Ticks() > g.flags.MaxOrderKRW.Ticks() {
		capTicks := g.flags.MaxOrderKRW.Ticks()
		g.stateMu.Unlock()
		return OrderReport{}, fmt.Errorf("%w: notional=%d cap=%d", ErrOrderNotionalCap, notional.Ticks(), capTicks)
	}

	attempt := 0
	var unsentRetryPrev *OrderEntry
	if strings.TrimSpace(req.IntentID) != "" {
		var intentFilledSum int64
		maxAttempt := -1
		for _, e := range g.orders {
			if e.IntentID != req.IntentID {
				continue
			}
			if e.State == StateUnknown || isOpenAtVenueLocal(e) {
				activeCID := e.ClientOrderID
				activeState := e.State
				g.stateMu.Unlock()
				return OrderReport{}, fmt.Errorf("%w: intent %s active order %s (%s)", ErrIntentConflict, req.IntentID, activeCID, activeState)
			}
			if e.State == StatePendingNew && !e.Sent {
				unsentRetryPrev = e
			}
			if e.Attempt > maxAttempt {
				maxAttempt = e.Attempt
			}
			var sumErr error
			intentFilledSum, sumErr = fixed.CheckedAdd(intentFilledSum, e.FilledQty.Ticks())
			if sumErr != nil {
				g.stateMu.Unlock()
				return OrderReport{}, sumErr
			}
		}
		approvedTicks := g.intentApproved[req.IntentID]
		if approvedTicks == 0 {
			approvedTicks = req.Qty.Ticks()
		}
		totalWithNew, sumErr := fixed.CheckedAdd(intentFilledSum, req.Qty.Ticks())
		if sumErr != nil {
			g.stateMu.Unlock()
			return OrderReport{}, sumErr
		}
		if totalWithNew > approvedTicks {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: intent %s fills+qty=%d exceeds approved=%d", ErrIntentConflict, req.IntentID, totalWithNew, approvedTicks)
		}
		if unsentRetryPrev != nil {
			attempt = unsentRetryPrev.Attempt
		} else if maxAttempt >= 0 {
			attempt = maxAttempt + 1
		}
		if attempt >= g.maxAttempts {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: intent %s attempt %d exhausted max=%d", ErrIntentConflict, req.IntentID, attempt, g.maxAttempts)
		}
	}

	if unsentRetryPrev != nil {
		if _, cErr := StepOrder(unsentRetryPrev, EvCancelRequested, fixed.Qty{}, false, g.maxAttempts); cErr != nil {
			g.stateMu.Unlock()
			return OrderReport{}, cErr
		}
		if g.wal != nil {
			if wErr := g.wal.Append(WALRecord{
				Kind:          "CANCEL_CONFIRMED",
				TimestampUs:   nowUtcMicros(),
				ClientOrderID: unsentRetryPrev.ClientOrderID,
				IntentID:      unsentRetryPrev.IntentID,
				Attempt:       unsentRetryPrev.Attempt,
				Symbol:        unsentRetryPrev.Symbol,
				State:         unsentRetryPrev.State,
				Sent:          false,
				OrderQtyTicks: unsentRetryPrev.OrderQty.Ticks(),
				FillQtyTicks:  unsentRetryPrev.FilledQty.Ticks(),
				HaltEpoch:     g.haltEpoch,
			}); wErr != nil {
				g.stateMu.Unlock()
				return OrderReport{}, wErr
			}
		}
	}

	sentUs := nowUtcMicros()
	entry := &OrderEntry{
		ClientOrderID: req.ClientOrderID,
		IntentID:      req.IntentID,
		Attempt:       attempt,
		Symbol:        req.Symbol,
		Market:        req.Market,
		Side:          req.Side,
		Type:          req.Type,
		TIF:           req.TIF,
		OrderQty:      req.Qty,
		LimitPrice:    req.LimitPrice,
		RefPrice:      refPrice,
		ExpectedPrice: req.ExpectedPrice,
		ExpectedCost:  req.ExpectedCost,
		ReduceOnly:    req.ReduceOnly,
		ApprovalEpoch: req.ApprovalEpoch,
		State:         StatePendingNew,
		Sent:          true,
		SentAtMicros:  sentUs,
	}
	if g.wal != nil {
		if err := g.wal.Append(WALRecord{
			Kind:               "PRE_SUBMIT",
			TimestampUs:        sentUs,
			ClientOrderID:      req.ClientOrderID,
			IntentID:           req.IntentID,
			Attempt:            attempt,
			Symbol:             req.Symbol,
			Market:             req.Market,
			Side:               req.Side,
			OrderType:          req.Type,
			TIF:                req.TIF,
			ReduceOnly:         req.ReduceOnly,
			ApprovalEpoch:      req.ApprovalEpoch,
			State:              StatePendingNew,
			Sent:               true,
			OrderQtyTicks:      req.Qty.Ticks(),
			LimitPriceTicks:    req.LimitPrice.Ticks(),
			PriceTicks:         refPrice.Ticks(),
			ExpectedPriceTicks: req.ExpectedPrice.Ticks(),
			ExpectedCostTicks:  req.ExpectedCost.Ticks(),
			HaltEpoch:          g.haltEpoch,
		}); err != nil {
			g.stateMu.Unlock()
			return OrderReport{}, err
		}
	}
	if req.IntentID != "" && g.intentApproved[req.IntentID] == 0 {
		g.intentApproved[req.IntentID] = req.Qty.Ticks()
	}
	g.orders[req.ClientOrderID] = entry
	g.stateMu.Unlock()

	rep, submitErr := g.port.SubmitOrder(ctx, req)

	g.stateMu.Lock()
	defer g.stateMu.Unlock()

	if submitErr != nil {
		if errors.Is(submitErr, ErrOrderRejected) {
			if _, stepErr := StepOrder(entry, EvReject, fixed.Qty{}, false, g.maxAttempts); stepErr != nil {
				_ = g.latchHaltLocked("submit_reject_illegal:"+req.ClientOrderID, true)
				return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, stepErr
			}
			if g.wal != nil {
				_ = g.wal.Append(WALRecord{
					Kind:          "REPORT",
					TimestampUs:   nowUtcMicros(),
					ClientOrderID: req.ClientOrderID,
					IntentID:      req.IntentID,
					Attempt:       entry.Attempt,
					Symbol:        req.Symbol,
					State:         entry.State,
					Sent:          entry.Sent,
					OrderQtyTicks: entry.OrderQty.Ticks(),
					Reason:        rep.RejectReason,
					HaltEpoch:     g.haltEpoch,
				})
			}
			rep.ClientOrderID = req.ClientOrderID
			rep.State = StateRejected
			return rep, submitErr
		}

		_, _ = StepOrder(entry, EvTimeout, fixed.Qty{}, false, g.maxAttempts)
		if g.wal != nil {
			_ = g.wal.Append(WALRecord{
				Kind:          "TIMEOUT",
				TimestampUs:   nowUtcMicros(),
				ClientOrderID: req.ClientOrderID,
				IntentID:      req.IntentID,
				Attempt:       entry.Attempt,
				Symbol:        req.Symbol,
				State:         entry.State,
				Sent:          true,
				OrderQtyTicks: entry.OrderQty.Ticks(),
				Reason:        submitErr.Error(),
				HaltEpoch:     g.haltEpoch,
			})
		}
		_ = g.latchHaltLocked("submit_timeout:"+req.ClientOrderID, true)
		return OrderReport{
			ClientOrderID: req.ClientOrderID,
			State:         StateUnknown,
		}, submitErr
	}

	entry.BrokerOrgNo = rep.BrokerOrgNo
	entry.BrokerOrderID = rep.BrokerOrderID

	switch rep.State {
	case StateAcked:
		if rep.FilledQty.Ticks() != 0 {
			_ = g.latchHaltLocked("acked_nonzero_fill:"+req.ClientOrderID, true)
			return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, ErrPayloadInvalid
		}
		if _, stepErr := StepOrder(entry, EvAck, fixed.Qty{}, false, g.maxAttempts); stepErr != nil {
			_ = g.latchHaltLocked("submit_ack_step:"+req.ClientOrderID, true)
			return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, stepErr
		}
	case StatePartiallyFilled, StateFilled:
		if rep.State == StateFilled && rep.FilledQty.Ticks() != entry.OrderQty.Ticks() {
			_ = g.latchHaltLocked("filled_qty_mismatch:"+req.ClientOrderID, true)
			return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, ErrPayloadInvalid
		}
		if rep.State == StatePartiallyFilled && rep.FilledQty.Ticks() == entry.OrderQty.Ticks() {
			_ = g.latchHaltLocked("partial_fill_full_qty:"+req.ClientOrderID, true)
			return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, ErrPayloadInvalid
		}
		if _, stepErr := StepOrder(entry, EvFill, rep.FilledQty, false, g.maxAttempts); stepErr != nil {
			_ = g.latchHaltLocked("submit_fill_step:"+req.ClientOrderID, true)
			return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, stepErr
		}
	case StateRejected:
		if rep.FilledQty.Ticks() != 0 {
			_ = g.latchHaltLocked("rejected_nonzero_fill:"+req.ClientOrderID, true)
			return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, ErrPayloadInvalid
		}
		if _, stepErr := StepOrder(entry, EvReject, fixed.Qty{}, false, g.maxAttempts); stepErr != nil {
			_ = g.latchHaltLocked("submit_reject_step:"+req.ClientOrderID, true)
			return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, stepErr
		}
	case StateExpired:
		if rep.FilledQty.Ticks() > 0 {
			if rep.FilledQty.Ticks() >= entry.OrderQty.Ticks() {
				_ = g.latchHaltLocked("expired_overfill:"+req.ClientOrderID, true)
				return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, ErrPayloadInvalid
			}
			if _, stepErr := StepOrder(entry, EvFill, rep.FilledQty, false, g.maxAttempts); stepErr != nil {
				_ = g.latchHaltLocked("submit_expire_fill:"+req.ClientOrderID, true)
				return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, stepErr
			}
		}
		if _, stepErr := StepOrder(entry, EvExpire, fixed.Qty{}, false, g.maxAttempts); stepErr != nil {
			_ = g.latchHaltLocked("submit_expire_step:"+req.ClientOrderID, true)
			return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, stepErr
		}
	default:
		_ = g.latchHaltLocked("submit_invalid_report_state:"+req.ClientOrderID, true)
		return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, ErrPayloadInvalid
	}

	if g.wal != nil {
		if err := g.wal.Append(WALRecord{
			Kind:          "REPORT",
			TimestampUs:   nowUtcMicros(),
			ClientOrderID: req.ClientOrderID,
			IntentID:      req.IntentID,
			Attempt:       entry.Attempt,
			Symbol:        req.Symbol,
			State:         entry.State,
			Sent:          entry.Sent,
			Acked:         entry.Acked,
			OrderQtyTicks: entry.OrderQty.Ticks(),
			FillQtyTicks:  entry.FilledQty.Ticks(),
			PriceTicks:    rep.AvgFillPrice.Ticks(),
			BrokerOrgNo:   entry.BrokerOrgNo,
			BrokerOrderID: entry.BrokerOrderID,
			Reason:        rep.RejectReason,
			HaltEpoch:     g.haltEpoch,
		}); err != nil {
			return OrderReport{}, err
		}
	}

	if entry.FilledQty.Ticks() > 0 {
		g.recordResidualLocked(req.ClientOrderID, req.Symbol, req.Side, req.ExpectedPrice, rep.AvgFillPrice, req.ExpectedCost, rep.Fee, rep.Tax)
	}
	rep.ClientOrderID = req.ClientOrderID
	rep.State = entry.State
	rep.FilledQty = entry.FilledQty
	return rep, nil
}

func (g *GuardedExecutor) CancelOrder(ctx context.Context, clientOrderID string) (OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(clientOrderID) == "" {
		return OrderReport{}, ErrEmptyClientOrderID
	}
	g.opMu.Lock()
	defer g.opMu.Unlock()

	g.stateMu.Lock()
	entry, ok := g.orders[clientOrderID]
	if !ok || entry == nil {
		g.stateMu.Unlock()
		return OrderReport{}, fmt.Errorf("%w: unknown order %s", ErrInvalidOrder, clientOrderID)
	}
	wasUnsent := entry.State == StatePendingNew && !entry.Sent
	next, stepErr := StepOrder(entry, EvCancelRequested, fixed.Qty{}, false, g.maxAttempts)
	if stepErr != nil {
		curState := entry.State
		g.stateMu.Unlock()
		return OrderReport{ClientOrderID: clientOrderID, State: curState}, stepErr
	}
	if wasUnsent && next == StateCanceled {
		if g.wal != nil {
			if err := g.wal.Append(WALRecord{
				Kind:          "CANCEL_CONFIRMED",
				TimestampUs:   nowUtcMicros(),
				ClientOrderID: clientOrderID,
				IntentID:      entry.IntentID,
				Attempt:       entry.Attempt,
				Symbol:        entry.Symbol,
				State:         entry.State,
				Sent:          false,
				OrderQtyTicks: entry.OrderQty.Ticks(),
				FillQtyTicks:  entry.FilledQty.Ticks(),
				HaltEpoch:     g.haltEpoch,
			}); err != nil {
				g.stateMu.Unlock()
				return OrderReport{}, err
			}
		}
		filled := entry.FilledQty
		g.stateMu.Unlock()
		return OrderReport{
			ClientOrderID: clientOrderID,
			State:         StateCanceled,
			FilledQty:     filled,
		}, nil
	}

	if g.wal != nil {
		if err := g.wal.Append(WALRecord{
			Kind:          "CANCEL_REQ",
			TimestampUs:   nowUtcMicros(),
			ClientOrderID: clientOrderID,
			IntentID:      entry.IntentID,
			Attempt:       entry.Attempt,
			Symbol:        entry.Symbol,
			State:         entry.State,
			Sent:          entry.Sent,
			Acked:         entry.Acked,
			OrderQtyTicks: entry.OrderQty.Ticks(),
			FillQtyTicks:  entry.FilledQty.Ticks(),
			BrokerOrgNo:   entry.BrokerOrgNo,
			BrokerOrderID: entry.BrokerOrderID,
			HaltEpoch:     g.haltEpoch,
		}); err != nil {
			g.stateMu.Unlock()
			return OrderReport{}, err
		}
	}
	creq := CancelRequest{
		ClientOrderID: entry.ClientOrderID,
		BrokerOrgNo:   entry.BrokerOrgNo,
		BrokerOrderID: entry.BrokerOrderID,
		Symbol:        entry.Symbol,
	}
	g.stateMu.Unlock()

	rep, cancelErr := g.port.CancelOrder(ctx, creq)

	g.stateMu.Lock()
	defer g.stateMu.Unlock()

	if entry.State == StateUnknown {
		return OrderReport{
			ClientOrderID: clientOrderID,
			BrokerOrgNo:   entry.BrokerOrgNo,
			BrokerOrderID: entry.BrokerOrderID,
			State:         StateUnknown,
			FilledQty:     entry.FilledQty,
		}, cancelErr
	}

	if cancelErr != nil {
		if errors.Is(cancelErr, ErrCancelDenied) {
			deniedNext, dErr := StepOrder(entry, EvCancelDenied, fixed.Qty{}, false, g.maxAttempts)
			if g.wal != nil {
				_ = g.wal.Append(WALRecord{
					Kind:          "CANCEL_DENIED",
					TimestampUs:   nowUtcMicros(),
					ClientOrderID: clientOrderID,
					IntentID:      entry.IntentID,
					Attempt:       entry.Attempt,
					Symbol:        entry.Symbol,
					State:         entry.State,
					Sent:          entry.Sent,
					Acked:         entry.Acked,
					OrderQtyTicks: entry.OrderQty.Ticks(),
					FillQtyTicks:  entry.FilledQty.Ticks(),
					BrokerOrgNo:   entry.BrokerOrgNo,
					BrokerOrderID: entry.BrokerOrderID,
					Reason:        cancelErr.Error(),
					HaltEpoch:     g.haltEpoch,
				})
			}
			if dErr != nil || deniedNext == StateUnknown {
				_ = g.latchHaltLocked("cancel_denied_unknown:"+clientOrderID, true)
			}
			return OrderReport{
				ClientOrderID: clientOrderID,
				BrokerOrgNo:   entry.BrokerOrgNo,
				BrokerOrderID: entry.BrokerOrderID,
				State:         entry.State,
				FilledQty:     entry.FilledQty,
			}, cancelErr
		}

		_, _ = StepOrder(entry, EvTimeout, fixed.Qty{}, false, g.maxAttempts)
		if g.wal != nil {
			_ = g.wal.Append(WALRecord{
				Kind:          "TIMEOUT",
				TimestampUs:   nowUtcMicros(),
				ClientOrderID: clientOrderID,
				IntentID:      entry.IntentID,
				Attempt:       entry.Attempt,
				Symbol:        entry.Symbol,
				State:         entry.State,
				Sent:          entry.Sent,
				Acked:         entry.Acked,
				OrderQtyTicks: entry.OrderQty.Ticks(),
				FillQtyTicks:  entry.FilledQty.Ticks(),
				BrokerOrgNo:   entry.BrokerOrgNo,
				BrokerOrderID: entry.BrokerOrderID,
				Reason:        cancelErr.Error(),
				HaltEpoch:     g.haltEpoch,
			})
		}
		_ = g.latchHaltLocked("cancel_timeout:"+clientOrderID, true)
		return OrderReport{
			ClientOrderID: clientOrderID,
			BrokerOrgNo:   entry.BrokerOrgNo,
			BrokerOrderID: entry.BrokerOrderID,
			State:         StateUnknown,
			FilledQty:     entry.FilledQty,
		}, cancelErr
	}

	if rep.FilledQty.Ticks() > entry.OrderQty.Ticks() {
		_ = g.latchHaltLocked("cancel_overfill:"+clientOrderID, true)
		return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, ErrPayloadInvalid
	}
	if rep.FilledQty.Ticks() > entry.FilledQty.Ticks() {
		if _, fErr := StepOrder(entry, EvFill, rep.FilledQty, false, g.maxAttempts); fErr != nil {
			_ = g.latchHaltLocked("cancel_fill_step:"+clientOrderID, true)
			return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, fErr
		}
	}
	if entry.State == StatePendingCancel {
		if _, cErr := StepOrder(entry, EvCancelConfirmed, fixed.Qty{}, false, g.maxAttempts); cErr != nil {
			_ = g.latchHaltLocked("cancel_confirm_step:"+clientOrderID, true)
			return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, cErr
		}
	}

	walKind := "CANCEL_CONFIRMED"
	if entry.State == StateFilled {
		walKind = "REPORT"
	}
	if g.wal != nil {
		if err := g.wal.Append(WALRecord{
			Kind:          walKind,
			TimestampUs:   nowUtcMicros(),
			ClientOrderID: clientOrderID,
			IntentID:      entry.IntentID,
			Attempt:       entry.Attempt,
			Symbol:        entry.Symbol,
			State:         entry.State,
			Sent:          entry.Sent,
			Acked:         entry.Acked,
			OrderQtyTicks: entry.OrderQty.Ticks(),
			FillQtyTicks:  entry.FilledQty.Ticks(),
			PriceTicks:    rep.AvgFillPrice.Ticks(),
			BrokerOrgNo:   entry.BrokerOrgNo,
			BrokerOrderID: entry.BrokerOrderID,
			HaltEpoch:     g.haltEpoch,
		}); err != nil {
			return OrderReport{}, err
		}
	}
	return OrderReport{
		ClientOrderID: clientOrderID,
		BrokerOrgNo:   entry.BrokerOrgNo,
		BrokerOrderID: entry.BrokerOrderID,
		State:         entry.State,
		FilledQty:     entry.FilledQty,
		AvgFillPrice:  rep.AvgFillPrice,
		Fee:           rep.Fee,
		Tax:           rep.Tax,
	}, nil
}

func (g *GuardedExecutor) ResolveUnknown(ctx context.Context, clientOrderID string, date timeline.Date, notFoundAuthoritative bool) (OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(clientOrderID) == "" {
		return OrderReport{}, ErrEmptyClientOrderID
	}
	g.opMu.Lock()
	defer g.opMu.Unlock()

	g.stateMu.Lock()
	entry, ok := g.orders[clientOrderID]
	if !ok || entry == nil {
		g.stateMu.Unlock()
		return OrderReport{}, fmt.Errorf("%w: unknown order %s", ErrInvalidOrder, clientOrderID)
	}
	if entry.State != StateUnknown {
		curState := entry.State
		g.stateMu.Unlock()
		return OrderReport{ClientOrderID: clientOrderID, State: curState}, ErrInvalidTransition
	}
	orgNo := entry.BrokerOrgNo
	ordID := entry.BrokerOrderID
	g.stateMu.Unlock()

	rep, queryErr := g.port.QueryOrder(ctx, clientOrderID, orgNo, ordID, date)

	g.stateMu.Lock()
	defer g.stateMu.Unlock()

	if queryErr != nil {
		if errors.Is(queryErr, ErrOrderNotFound) {
			next, stepErr := StepOrder(entry, EvQueryNotFound, fixed.Qty{}, notFoundAuthoritative, g.maxAttempts)
			if stepErr != nil {
				_ = g.latchHaltLocked("query_not_found_invalid:"+clientOrderID, true)
				return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, stepErr
			}
			if g.wal != nil {
				if err := g.wal.Append(WALRecord{
					Kind:          "QUERY",
					TimestampUs:   nowUtcMicros(),
					ClientOrderID: clientOrderID,
					IntentID:      entry.IntentID,
					Attempt:       entry.Attempt,
					Symbol:        entry.Symbol,
					State:         next,
					Sent:          entry.Sent,
					Acked:         entry.Acked,
					OrderQtyTicks: entry.OrderQty.Ticks(),
					FillQtyTicks:  entry.FilledQty.Ticks(),
					HaltEpoch:     g.haltEpoch,
				}); err != nil {
					return OrderReport{}, err
				}
			}
			return OrderReport{
				ClientOrderID: clientOrderID,
				State:         next,
				FilledQty:     entry.FilledQty,
			}, nil
		}

		_, _ = StepOrder(entry, EvTimeout, fixed.Qty{}, false, g.maxAttempts)
		_ = g.latchHaltLocked("query_timeout:"+clientOrderID, true)
		return OrderReport{
			ClientOrderID: clientOrderID,
			BrokerOrgNo:   entry.BrokerOrgNo,
			BrokerOrderID: entry.BrokerOrderID,
			State:         StateUnknown,
			FilledQty:     entry.FilledQty,
		}, queryErr
	}

	if rep.BrokerOrgNo != "" {
		entry.BrokerOrgNo = rep.BrokerOrgNo
	}
	if rep.BrokerOrderID != "" {
		entry.BrokerOrderID = rep.BrokerOrderID
	}
	prevFilledTicks := entry.FilledQty.Ticks()

	switch rep.State {
	case StateFilled:
		if _, stepErr := StepOrder(entry, EvQueryFilled, rep.FilledQty, false, g.maxAttempts); stepErr != nil {
			_ = g.latchHaltLocked("query_filled_invalid:"+clientOrderID, true)
			return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, stepErr
		}
	case StateCanceled:
		if _, stepErr := StepOrder(entry, EvQueryCanceled, rep.FilledQty, false, g.maxAttempts); stepErr != nil {
			_ = g.latchHaltLocked("query_canceled_invalid:"+clientOrderID, true)
			return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, stepErr
		}
	case StateExpired:
		if _, stepErr := StepOrder(entry, EvQueryExpired, rep.FilledQty, false, g.maxAttempts); stepErr != nil {
			_ = g.latchHaltLocked("query_expired_invalid:"+clientOrderID, true)
			return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, stepErr
		}
	case StatePendingNew, StateAcked, StatePartiallyFilled, StatePendingCancel:
	default:
		_ = g.latchHaltLocked("query_invalid_state:"+clientOrderID, true)
		return OrderReport{ClientOrderID: clientOrderID, State: StateUnknown}, ErrPayloadInvalid
	}

	if g.wal != nil {
		if err := g.wal.Append(WALRecord{
			Kind:          "QUERY",
			TimestampUs:   nowUtcMicros(),
			ClientOrderID: clientOrderID,
			IntentID:      entry.IntentID,
			Attempt:       entry.Attempt,
			Symbol:        entry.Symbol,
			State:         entry.State,
			Sent:          entry.Sent,
			Acked:         entry.Acked,
			OrderQtyTicks: entry.OrderQty.Ticks(),
			FillQtyTicks:  entry.FilledQty.Ticks(),
			PriceTicks:    rep.AvgFillPrice.Ticks(),
			BrokerOrgNo:   entry.BrokerOrgNo,
			BrokerOrderID: entry.BrokerOrderID,
			HaltEpoch:     g.haltEpoch,
		}); err != nil {
			return OrderReport{}, err
		}
	}

	if prevFilledTicks == 0 && entry.FilledQty.Ticks() > 0 && rep.AvgFillPrice.Ticks() > 0 && entry.ExpectedPrice.Ticks() > 0 {
		g.recordResidualLocked(clientOrderID, entry.Symbol, entry.Side, entry.ExpectedPrice, rep.AvgFillPrice, entry.ExpectedCost, rep.Fee, rep.Tax)
	}
	outFilled := entry.FilledQty
	if entry.State == StateUnknown && rep.FilledQty.Ticks() > outFilled.Ticks() {
		outFilled = rep.FilledQty
	}
	return OrderReport{
		ClientOrderID: clientOrderID,
		BrokerOrgNo:   entry.BrokerOrgNo,
		BrokerOrderID: entry.BrokerOrderID,
		State:         entry.State,
		FilledQty:     outFilled,
		AvgFillPrice:  rep.AvgFillPrice,
		Fee:           rep.Fee,
		Tax:           rep.Tax,
	}, nil
}
