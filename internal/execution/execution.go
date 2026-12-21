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
	MaxReceiptBytes               = 1 << 20
	maxWALLineBytes               = 4 * 1024 * 1024
	DefaultMaxAttempts            = 2
	DefaultNotFoundAuthorityBound = 30 * time.Second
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
	ErrAmbiguousOrder        = errors.New("execution: ambiguous unattributed broker order")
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
	ClientOrderID  string
	IntentID       string
	Attempt        int
	Symbol         string
	Market         instrument.Market
	Side           ledger.Side
	Type           OrderType
	TIF            TimeInForce
	OrderQty       fixed.Qty
	FilledQty      fixed.Qty
	FilledNotional fixed.Notional
	AvgFillPrice   fixed.Price
	LimitPrice     fixed.Price
	StopPrice      fixed.Price
	RefPrice       fixed.Price
	ExpectedPrice  fixed.Price
	ExpectedCost   fixed.Notional
	ReduceOnly     bool
	LocateID       string
	ApprovalEpoch  uint64
	State          OrderState
	Sent           bool
	Acked          bool
	CancelReq      bool
	BrokerOrgNo    string
	BrokerOrderID  string
	SentAtMicros   timeline.UtcMicros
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
		if e.FilledQty.Ticks() > 0 || e.Acked || strings.TrimSpace(e.BrokerOrderID) != "" {
			return e.State, ErrPayloadInvalid
		}
		if e.Attempt+1 < maxAttempts {
			next := StatePendingNew
			if !containsOrderState(allowed, next) {
				return e.State, ErrInvalidTransition
			}
			e.State = next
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

type ReceiptHoldout struct {
	Evaluated      bool  `json:"evaluated"`
	NetExcessTicks int64 `json:"net_excess_ticks"`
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
	Holdout           *ReceiptHoldout      `json:"holdout"`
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

func isNonZeroLowerHex64(s string) bool {
	if !isLowerHex64(s) {
		return false
	}
	for i := 0; i < 64; i++ {
		if s[i] != '0' {
			return true
		}
	}
	return false
}

type strictReceiptAppendix struct {
	TotalTrades   int             `json:"total_trades"`
	WinningTrades int             `json:"winning_trades"`
	WinRate       json.RawMessage `json:"win_rate"`
	AnnualSharpe  json.RawMessage `json:"annual_sharpe"`
	MaxDrawdown   json.RawMessage `json:"max_drawdown"`
	DSR           json.RawMessage `json:"dsr"`
	PnLHHI        json.RawMessage `json:"pnl_hhi"`
	RejectedCount int             `json:"rejected_count"`
}

type strictReceiptProposition struct {
	Index          int    `json:"index"`
	Name           string `json:"name"`
	Passed         bool   `json:"passed"`
	Summary        string `json:"summary"`
	Counterexample string `json:"counterexample"`
}

type strictReceiptHoldout struct {
	Evaluated        bool                   `json:"evaluated"`
	NetExcessTicks   int64                  `json:"net_excess_ticks"`
	RiskFreeEndTicks int64                  `json:"risk_free_end_ticks"`
	FinalEquityTicks int64                  `json:"final_equity_ticks"`
	Appendix         *strictReceiptAppendix `json:"appendix"`
}

type strictReceiptPayload struct {
	Status            string                     `json:"status"`
	StrategyName      string                     `json:"strategy_name"`
	HypothesisID      string                     `json:"hypothesis_id"`
	PreregSHA256      string                     `json:"prereg_sha256"`
	CumulativeTrialsM int                        `json:"cumulative_trials_m"`
	Propositions      []strictReceiptProposition `json:"propositions"`
	NetExcessTicks    int64                      `json:"net_excess_ticks"`
	RiskFreeEndTicks  int64                      `json:"risk_free_end_ticks"`
	FinalEquityTicks  int64                      `json:"final_equity_ticks"`
	Appendix          *strictReceiptAppendix     `json:"appendix"`
	Holdout           *strictReceiptHoldout      `json:"holdout"`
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
	hyp := strings.TrimSpace(rec.HypothesisID)
	if hyp == "" || rec.HypothesisID != hyp {
		return fmt.Errorf("%w: hypothesis_id required", ErrInvalidReceipt)
	}
	if !isNonZeroLowerHex64(rec.PreregSHA256) {
		return fmt.Errorf("%w: prereg_sha256 must be non-zero 64-char lowercase hex", ErrInvalidReceipt)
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
	if rec.Holdout == nil || !rec.Holdout.Evaluated || rec.Holdout.NetExcessTicks <= 0 {
		return fmt.Errorf("%w: positive evaluated holdout required", ErrInvalidReceipt)
	}
	return nil
}

func walkStrictJSONObject(dec *json.Decoder, depth int) error {
	const maxJSONDepth = 64
	if depth > maxJSONDepth {
		return errors.New("json nesting depth exceeded")
	}
	seenLower := make(map[string]bool)
	var seenKeys []string
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := kt.(string)
		if !ok {
			return fmt.Errorf("expected object key string, got %T", kt)
		}
		lower := strings.ToLower(key)
		if seenLower[lower] {
			return fmt.Errorf("duplicate json object key %q", key)
		}
		for _, prev := range seenKeys {
			if strings.EqualFold(prev, key) {
				return fmt.Errorf("duplicate folded json object key %q", key)
			}
		}
		seenLower[lower] = true
		seenKeys = append(seenKeys, key)
		if err := walkStrictJSONValue(dec, depth); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := endTok.(json.Delim); !ok || d != '}' {
		return fmt.Errorf("expected closing object brace, got %v", endTok)
	}
	return nil
}

func walkStrictJSONValue(dec *json.Decoder, depth int) error {
	const maxJSONDepth = 64
	vt, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := vt.(json.Delim); ok {
		switch d {
		case '{':
			return walkStrictJSONObject(dec, depth+1)
		case '[':
			if depth+1 > maxJSONDepth {
				return errors.New("json nesting depth exceeded")
			}
			for dec.More() {
				if err := walkStrictJSONValue(dec, depth+1); err != nil {
					return err
				}
			}
			endTok, err := dec.Token()
			if err != nil {
				return err
			}
			if endD, ok := endTok.(json.Delim); !ok || endD != ']' {
				return fmt.Errorf("expected closing array bracket, got %v", endTok)
			}
			return nil
		default:
			return fmt.Errorf("unexpected json delimiter %q", d)
		}
	}
	return nil
}

func validateStrictReceiptJSON(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := tok.(json.Delim)
	if !ok || d != '{' {
		return errors.New("receipt root must be a JSON object")
	}
	if err := walkStrictJSONObject(dec, 1); err != nil {
		return err
	}
	if extra, err := dec.Token(); err != io.EOF {
		if err != nil {
			return err
		}
		return fmt.Errorf("unexpected trailing token %v", extra)
	}
	return nil
}

func VerifyProvenReceiptBytes(raw []byte, expectedStrategyName string) (VerifiedReceipt, error) {
	if len(raw) == 0 || len(raw) > MaxReceiptBytes {
		return VerifiedReceipt{}, fmt.Errorf("%w: invalid receipt size %d", ErrInvalidReceipt, len(raw))
	}
	if err := validateStrictReceiptJSON(raw); err != nil {
		return VerifiedReceipt{}, fmt.Errorf("%w: %v", ErrInvalidReceipt, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var strict strictReceiptPayload
	if err := dec.Decode(&strict); err != nil {
		return VerifiedReceipt{}, fmt.Errorf("%w: %v", ErrInvalidReceipt, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return VerifiedReceipt{}, fmt.Errorf("%w: unexpected trailing data", ErrInvalidReceipt)
	}
	props := make([]ReceiptProposition, len(strict.Propositions))
	for i, p := range strict.Propositions {
		if strings.TrimSpace(p.Counterexample) != "" {
			return VerifiedReceipt{}, fmt.Errorf("%w: proposition %d has non-empty counterexample", ErrInvalidReceipt, i+1)
		}
		props[i] = ReceiptProposition{
			Index:  p.Index,
			Passed: p.Passed,
		}
	}
	var holdout *ReceiptHoldout
	if strict.Holdout != nil {
		holdout = &ReceiptHoldout{
			Evaluated:      strict.Holdout.Evaluated,
			NetExcessTicks: strict.Holdout.NetExcessTicks,
		}
	}
	rec := VerifiedReceipt{
		Status:            strict.Status,
		StrategyName:      strict.StrategyName,
		HypothesisID:      strict.HypothesisID,
		PreregSHA256:      strict.PreregSHA256,
		CumulativeTrialsM: strict.CumulativeTrialsM,
		Propositions:      props,
		NetExcessTicks:    strict.NetExcessTicks,
		Holdout:           holdout,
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
	StopPrice     fixed.Price
	ExpectedPrice fixed.Price
	ExpectedCost  fixed.Notional
	DecisionTime  timeline.DecisionTime
	Date          timeline.Date
	ReduceOnly    bool
	LocateID      string
}

type OrderReport struct {
	ClientOrderID   string
	BrokerOrgNo     string
	BrokerOrderID   string
	State           OrderState
	FilledQty       fixed.Qty
	AvgFillPrice    fixed.Price
	CumFillNotional fixed.Notional
	Fee             fixed.Notional
	Tax             fixed.Notional
	RejectReason    string
	Timestamp       timeline.UtcMicros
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
	Cash             fixed.Cash
	SettledT2Cash    fixed.Cash
	HasSettledT2Cash bool
	Positions        map[string]fixed.Qty
	OpenOrders       []OpenBrokerOrder
}

type CancelRequest struct {
	ClientOrderID string
	BrokerOrgNo   string
	BrokerOrderID string
	Symbol        string
	Date          timeline.Date
}

type FillDelta struct {
	ClientOrderID string
	IntentID      string
	Symbol        string
	Market        instrument.Market
	Side          ledger.Side
	DeltaQty      fixed.Qty
	DeltaNotional fixed.Notional
	CumFilledQty  fixed.Qty
	FillPrice     fixed.Price
	State         OrderState
}

type UnattributedOrderQuery struct {
	ClientOrderID         string
	Symbol                string
	Side                  ledger.Side
	OrderQty              fixed.Qty
	SentAtMicros          timeline.UtcMicros
	Date                  timeline.Date
	ExcludeBrokerOrderIDs map[string]bool
}

type UnattributedOrderPort interface {
	QueryUnattributedOrder(ctx context.Context, q UnattributedOrderQuery) (OrderReport, error)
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
	LocateID           string             `json:"locate_id,omitempty"`
	ApprovalEpoch      uint64             `json:"approval_epoch,omitempty"`
	State              OrderState         `json:"state,omitempty"`
	Sent               bool               `json:"sent,omitempty"`
	Acked              bool               `json:"acked,omitempty"`
	OrderQtyTicks      int64              `json:"order_qty_ticks,omitempty"`
	FillQtyTicks       int64              `json:"fill_qty_ticks,omitempty"`
	FillNotionalTicks  int64              `json:"fill_notional_ticks,omitempty"`
	AvgFillPriceTicks  int64              `json:"avg_fill_price_ticks,omitempty"`
	LimitPriceTicks    int64              `json:"limit_price_ticks,omitempty"`
	StopPriceTicks     int64              `json:"stop_price_ticks,omitempty"`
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
	case "PRE_SUBMIT", "REPORT", "POST_FILL", "FILL", "RACE_FILL", "EXPIRE", "BIND", "TIMEOUT", "CANCEL_REQ", "CANCEL_CONFIRMED", "CANCEL_DENIED", "QUERY":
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
		cidTrim := strings.TrimSpace(rec.ClientOrderID)
		if cidTrim == "" {
			return ErrEmptyClientOrderID
		}
		if rec.ClientOrderID != cidTrim {
			return fmt.Errorf("%w: untrimmed client_order_id %q", ErrCorruptWAL, rec.ClientOrderID)
		}
		if rec.IntentID != strings.TrimSpace(rec.IntentID) {
			return fmt.Errorf("%w: untrimmed intent_id %q", ErrCorruptWAL, rec.IntentID)
		}
		if !rec.State.IsValid() {
			return fmt.Errorf("%w: invalid order state in %s record", ErrCorruptWAL, rec.Kind)
		}
		if rec.Attempt < 0 {
			return fmt.Errorf("%w: negative attempt %d", ErrCorruptWAL, rec.Attempt)
		}
		if rec.OrderQtyTicks < 0 || rec.FillQtyTicks < 0 || rec.FillNotionalTicks < 0 || rec.AvgFillPriceTicks < 0 || rec.LimitPriceTicks < 0 || rec.StopPriceTicks < 0 || rec.PriceTicks < 0 || rec.ExpectedPriceTicks < 0 || rec.ExpectedCostTicks < 0 {
			return fmt.Errorf("%w: negative quantity or price ticks", ErrCorruptWAL)
		}
		if rec.OrderQtyTicks > 0 && rec.FillQtyTicks > rec.OrderQtyTicks {
			return fmt.Errorf("%w: fill_qty_ticks %d exceeds order_qty_ticks %d", ErrCorruptWAL, rec.FillQtyTicks, rec.OrderQtyTicks)
		}
		return nil
	}
	if isControlWALKind(rec.Kind) {
		switch rec.Kind {
		case "DAILY_LOSS":
			if rec.LossTicks < 0 {
				return fmt.Errorf("%w: invalid DAILY_LOSS record", ErrCorruptWAL)
			}
			if dt, err := timeline.ParseDate(rec.Date); err != nil || dt.ISO() != rec.Date {
				return fmt.Errorf("%w: invalid DAILY_LOSS date %q", ErrCorruptWAL, rec.Date)
			}
		case "OPERATOR_RESET":
			if dt, err := timeline.ParseDate(rec.Date); err != nil || dt.ISO() != rec.Date {
				return fmt.Errorf("%w: invalid OPERATOR_RESET date %q", ErrCorruptWAL, rec.Date)
			}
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
	opMu                sync.Mutex
	stateMu             sync.Mutex
	port                ExecutionPort
	flags               LiveSafetyFlags
	wal                 *WAL
	maxAttempts         int
	notFoundBoundMicros int64
	clockFn             func() timeline.UtcMicros
	liveBootReconciled  bool
	reconciled          bool
	halted              bool
	alert               bool
	foreignOpen         bool
	haltEpoch           uint64
	dailyLossByDate     map[string]int64
	orders              map[string]*OrderEntry
	intentApproved      map[string]int64
	residuals           []ResidualRecord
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
		port:                port,
		flags:               flags,
		wal:                 wal,
		maxAttempts:         DefaultMaxAttempts,
		notFoundBoundMicros: DefaultNotFoundAuthorityBound.Microseconds(),
		liveBootReconciled:  flags.Mode != ModeLive,
		reconciled:          flags.Mode != ModeLive,
		dailyLossByDate:     make(map[string]int64),
		orders:              make(map[string]*OrderEntry),
		intentApproved:      make(map[string]int64),
	}
	if wal != nil {
		if err := g.replayWALStartup(wal); err != nil {
			return nil, err
		}
	}
	if g.halted {
		g.reconciled = false
	}
	return g, nil
}

func (g *GuardedExecutor) nowMicrosLocked() timeline.UtcMicros {
	if g.clockFn != nil {
		return g.clockFn()
	}
	return nowUtcMicros()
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
			isNew := e == nil
			if isNew {
				e = &OrderEntry{ClientOrderID: rec.ClientOrderID}
				g.orders[rec.ClientOrderID] = e
			}
			prevState := e.State
			prevSent := e.Sent
			prevAcked := e.Acked
			prevBrokerID := strings.TrimSpace(e.BrokerOrderID)
			prevFilled := e.FilledQty.Ticks()

			if !isNew && prevState.IsTerminal() {
				if !(prevState == StateCanceled && rec.Kind == "RACE_FILL" && rec.State == StateCanceled) {
					return fmt.Errorf("%w: record %s after terminal state %s on %s", ErrCorruptWAL, rec.Kind, prevState, rec.ClientOrderID)
				}
			}
			if rec.State == StatePendingNew {
				if !rec.Sent {
					if prevFilled > 0 || prevAcked || prevBrokerID != "" || (prevSent && (rec.Kind != "QUERY" || prevState != StateUnknown)) {
						return fmt.Errorf("%w: illegal reset to unsent PendingNew on %s", ErrCorruptWAL, rec.ClientOrderID)
					}
				} else if prevFilled > 0 || rec.FillQtyTicks > 0 || prevAcked || prevBrokerID != "" {
					return fmt.Errorf("%w: illegal regression to PendingNew on %s", ErrCorruptWAL, rec.ClientOrderID)
				}
			}
			if rec.State == StateRejected {
				if prevFilled > 0 || rec.FillQtyTicks > 0 || prevAcked || prevBrokerID != "" || rec.Acked || strings.TrimSpace(rec.BrokerOrderID) != "" {
					return fmt.Errorf("%w: illegal transition to Rejected on %s", ErrCorruptWAL, rec.ClientOrderID)
				}
			}
			if rec.State == StateAcked {
				if prevFilled > 0 || rec.FillQtyTicks > 0 {
					return fmt.Errorf("%w: illegal regression to Acked with fills on %s", ErrCorruptWAL, rec.ClientOrderID)
				}
			}
			if rec.OrderQtyTicks > 0 && e.OrderQty.Ticks() > 0 && rec.OrderQtyTicks != e.OrderQty.Ticks() {
				return fmt.Errorf("%w: conflicting order_qty_ticks on %s", ErrCorruptWAL, rec.ClientOrderID)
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
			if rec.LocateID != "" {
				e.LocateID = rec.LocateID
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
			if e.OrderQty.Ticks() > 0 && rec.FillQtyTicks > e.OrderQty.Ticks() {
				return fmt.Errorf("%w: fill_qty_ticks %d exceeds order_qty_ticks %d on %s", ErrCorruptWAL, rec.FillQtyTicks, e.OrderQty.Ticks(), rec.ClientOrderID)
			}
			if rec.FillQtyTicks > e.FilledQty.Ticks() {
				fq, err := fixed.NewQty(rec.FillQtyTicks)
				if err != nil {
					return err
				}
				e.FilledQty = fq
			}
			if e.OrderQty.Ticks() > 0 && e.FilledQty.Ticks() > e.OrderQty.Ticks() {
				return fmt.Errorf("%w: filled_qty %d exceeds order_qty %d on %s", ErrCorruptWAL, e.FilledQty.Ticks(), e.OrderQty.Ticks(), rec.ClientOrderID)
			}
			if rec.State == StatePartiallyFilled {
				if e.FilledQty.Ticks() <= 0 || (e.OrderQty.Ticks() > 0 && e.FilledQty.Ticks() >= e.OrderQty.Ticks()) {
					return fmt.Errorf("%w: invalid PartiallyFilled qty %d/%d on %s", ErrCorruptWAL, e.FilledQty.Ticks(), e.OrderQty.Ticks(), rec.ClientOrderID)
				}
			}
			if rec.State == StateFilled {
				if e.OrderQty.Ticks() <= 0 || e.FilledQty.Ticks() != e.OrderQty.Ticks() {
					return fmt.Errorf("%w: invalid Filled qty %d/%d on %s", ErrCorruptWAL, e.FilledQty.Ticks(), e.OrderQty.Ticks(), rec.ClientOrderID)
				}
			}
			if rec.AvgFillPriceTicks > 0 {
				ap, err := fixed.NewPrice(rec.AvgFillPriceTicks)
				if err != nil {
					return err
				}
				e.AvgFillPrice = ap
			} else if rec.Kind != "PRE_SUBMIT" && rec.PriceTicks > 0 && rec.FillQtyTicks > 0 {
				ap, err := fixed.NewPrice(rec.PriceTicks)
				if err != nil {
					return err
				}
				e.AvgFillPrice = ap
			}
			if rec.FillNotionalTicks > 0 {
				fn, err := fixed.NewNotional(rec.FillNotionalTicks)
				if err != nil {
					return err
				}
				if fn.Ticks() >= e.FilledNotional.Ticks() {
					e.FilledNotional = fn
				}
			} else if e.FilledNotional.Ticks() == 0 && e.FilledQty.Ticks() > 0 && e.AvgFillPrice.Ticks() > 0 {
				if fn, err := fixed.CalcNotional(e.AvgFillPrice, e.FilledQty); err == nil {
					e.FilledNotional = fn
				}
			}
			if rec.LimitPriceTicks > 0 {
				lp, err := fixed.NewPrice(rec.LimitPriceTicks)
				if err != nil {
					return err
				}
				e.LimitPrice = lp
			}
			if rec.StopPriceTicks > 0 {
				sp, err := fixed.NewPrice(rec.StopPriceTicks)
				if err != nil {
					return err
				}
				e.StopPrice = sp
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
			if rec.State == StatePendingNew && !rec.Sent {
				e.FilledQty = fixed.Qty{}
				e.FilledNotional = fixed.Notional{}
				e.AvgFillPrice = fixed.Price{}
				e.Sent = false
				e.Acked = false
				e.CancelReq = false
				e.BrokerOrgNo = ""
				e.BrokerOrderID = ""
				e.SentAtMicros = 0
			} else if e.State == StateRejected {
				e.Sent = false
				e.CancelReq = false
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
			resetDate, pErr := timeline.ParseDate(rec.Date)
			if pErr != nil {
				return fmt.Errorf("%w: invalid OPERATOR_RESET date %q", ErrCorruptWAL, rec.Date)
			}
			clockOK := true
			if rec.TimestampUs > 0 {
				recClockDate := timeline.DateFromKSTMicros(rec.TimestampUs)
				if resetDate.After(recClockDate) {
					clockOK = false
				}
			}
			lossBlocked := false
			if capTicks > 0 {
				for dStr, lossTicks := range g.dailyLossByDate {
					if lossTicks < capTicks {
						continue
					}
					breachedDate, dErr := timeline.ParseDate(dStr)
					if dErr != nil || !resetDate.After(breachedDate) {
						lossBlocked = true
						break
					}
				}
			}
			if clockOK && !lossBlocked {
				g.halted = false
				g.alert = false
			}
		}
	}

	if capTicks > 0 {
		todayKST := timeline.DateFromKSTMicros(g.nowMicrosLocked())
		if g.dailyLossByDate[todayKST.ISO()] >= capTicks {
			g.halted = true
			g.alert = true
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
	if g.halted {
		g.reconciled = false
	}
	return nil
}

func (g *GuardedExecutor) latchHaltLocked(reason string, raiseAlert bool) error {
	g.halted = true
	g.reconciled = false
	if raiseAlert {
		g.alert = true
	}
	g.haltEpoch++
	if g.wal != nil {
		return g.wal.Append(WALRecord{
			Kind:        "HALT",
			TimestampUs: g.nowMicrosLocked(),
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
	remoteCashTicks := remote.Cash.Ticks()
	if remote.HasSettledT2Cash {
		remoteCashTicks = remote.SettledT2Cash.Ticks()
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
	g.liveBootReconciled = true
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
	nowDate := timeline.DateFromKSTMicros(g.nowMicrosLocked())
	if date.After(nowDate) {
		return fmt.Errorf("%w: reset date %s exceeds current date %s", ErrOperatorResetBlocked, date.ISO(), nowDate.ISO())
	}
	capTicks := g.flags.MaxDailyLossKRW.Ticks()
	if capTicks > 0 {
		if g.dailyLossByDate[date.ISO()] >= capTicks || g.dailyLossByDate[nowDate.ISO()] >= capTicks {
			return fmt.Errorf("%w: %w", ErrOperatorResetBlocked, ErrDailyLossKillSwitch)
		}
		for dStr, lossTicks := range g.dailyLossByDate {
			if lossTicks < capTicks {
				continue
			}
			breachedDate, pErr := timeline.ParseDate(dStr)
			if pErr != nil || !date.After(breachedDate) {
				return fmt.Errorf("%w: %w", ErrOperatorResetBlocked, ErrDailyLossKillSwitch)
			}
		}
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
	if g.wal != nil {
		if err := g.wal.Append(WALRecord{
			Kind:        "OPERATOR_RESET",
			TimestampUs: g.nowMicrosLocked(),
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
			TimestampUs: g.nowMicrosLocked(),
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

func computeFillDelta(entry *OrderEntry, newCumQty fixed.Qty, repAvgPx fixed.Price, repCumNotional fixed.Notional) (fixed.Qty, fixed.Notional, fixed.Price, fixed.Notional, fixed.Price, error) {
	if entry == nil || newCumQty.Ticks() <= entry.FilledQty.Ticks() {
		return fixed.Qty{}, fixed.Notional{}, fixed.Price{}, fixed.Notional{}, fixed.Price{}, ErrPayloadInvalid
	}
	deltaQtyTicks, err := fixed.CheckedSub(newCumQty.Ticks(), entry.FilledQty.Ticks())
	if err != nil || deltaQtyTicks <= 0 {
		return fixed.Qty{}, fixed.Notional{}, fixed.Price{}, fixed.Notional{}, fixed.Price{}, ErrPayloadInvalid
	}
	deltaQty, err := fixed.NewQty(deltaQtyTicks)
	if err != nil {
		return fixed.Qty{}, fixed.Notional{}, fixed.Price{}, fixed.Notional{}, fixed.Price{}, err
	}
	prevNotional := entry.FilledNotional
	if prevNotional.Ticks() == 0 && entry.FilledQty.Ticks() > 0 && entry.AvgFillPrice.Ticks() > 0 {
		prevNotional, err = fixed.CalcNotional(entry.AvgFillPrice, entry.FilledQty)
		if err != nil {
			return fixed.Qty{}, fixed.Notional{}, fixed.Price{}, fixed.Notional{}, fixed.Price{}, err
		}
	}
	effAvgPx := repAvgPx
	if effAvgPx.IsZero() && repCumNotional.Ticks() > 0 {
		avgTicks, aErr := fixed.MulDivTrunc(repCumNotional.Ticks(), fixed.Scale, newCumQty.Ticks())
		if aErr != nil {
			return fixed.Qty{}, fixed.Notional{}, fixed.Price{}, fixed.Notional{}, fixed.Price{}, aErr
		}
		effAvgPx, err = fixed.NewPrice(avgTicks)
		if err != nil {
			return fixed.Qty{}, fixed.Notional{}, fixed.Price{}, fixed.Notional{}, fixed.Price{}, err
		}
	}
	newCumNotional := repCumNotional
	if newCumNotional.Ticks() == 0 && effAvgPx.Ticks() > 0 {
		newCumNotional, err = fixed.CalcNotional(effAvgPx, newCumQty)
		if err != nil {
			return fixed.Qty{}, fixed.Notional{}, fixed.Price{}, fixed.Notional{}, fixed.Price{}, err
		}
	}
	if newCumNotional.Ticks() <= prevNotional.Ticks() {
		return fixed.Qty{}, fixed.Notional{}, fixed.Price{}, fixed.Notional{}, fixed.Price{}, ErrPayloadInvalid
	}
	deltaNotionalTicks, err := fixed.CheckedSub(newCumNotional.Ticks(), prevNotional.Ticks())
	if err != nil || deltaNotionalTicks <= 0 {
		return fixed.Qty{}, fixed.Notional{}, fixed.Price{}, fixed.Notional{}, fixed.Price{}, ErrPayloadInvalid
	}
	deltaNotional, err := fixed.NewNotional(deltaNotionalTicks)
	if err != nil {
		return fixed.Qty{}, fixed.Notional{}, fixed.Price{}, fixed.Notional{}, fixed.Price{}, err
	}
	var slicePx fixed.Price
	if deltaNotional.Ticks() > 0 {
		slicePxTicks, pErr := fixed.MulDivTrunc(deltaNotional.Ticks(), fixed.Scale, deltaQty.Ticks())
		if pErr != nil {
			return fixed.Qty{}, fixed.Notional{}, fixed.Price{}, fixed.Notional{}, fixed.Price{}, pErr
		}
		slicePx, err = fixed.NewPrice(slicePxTicks)
		if err != nil {
			return fixed.Qty{}, fixed.Notional{}, fixed.Price{}, fixed.Notional{}, fixed.Price{}, err
		}
	}
	return deltaQty, deltaNotional, slicePx, newCumNotional, effAvgPx, nil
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

	if g.flags.Mode == ModeLive && !g.liveBootReconciled {
		g.stateMu.Unlock()
		return OrderReport{}, ErrNotReconciled
	}
	cidTrim := strings.TrimSpace(req.ClientOrderID)
	if cidTrim == "" {
		g.stateMu.Unlock()
		return OrderReport{}, ErrEmptyClientOrderID
	}
	if req.ClientOrderID != cidTrim {
		g.stateMu.Unlock()
		return OrderReport{}, fmt.Errorf("%w: untrimmed client order id %q", ErrInvalidOrder, req.ClientOrderID)
	}
	if req.IntentID != strings.TrimSpace(req.IntentID) {
		g.stateMu.Unlock()
		return OrderReport{}, fmt.Errorf("%w: untrimmed intent id %q", ErrInvalidOrder, req.IntentID)
	}
	if _, exists := g.orders[req.ClientOrderID]; exists || (g.wal != nil && g.wal.Has(req.ClientOrderID)) {
		g.stateMu.Unlock()
		return OrderReport{}, fmt.Errorf("%w: %s", ErrDuplicateOrder, req.ClientOrderID)
	}
	if strings.TrimSpace(req.Symbol) == "" || req.Symbol != strings.TrimSpace(req.Symbol) {
		g.stateMu.Unlock()
		return OrderReport{}, fmt.Errorf("%w: invalid symbol %q", ErrInvalidOrder, req.Symbol)
	}
	if req.TIF != 0 && req.TIF != TIFDay && req.TIF != TIFGTC && req.TIF != TIFMOO && req.TIF != TIFMOC {
		g.stateMu.Unlock()
		return OrderReport{}, fmt.Errorf("%w: invalid time-in-force %d", ErrInvalidOrder, req.TIF)
	}
	if req.ExpectedPrice.Ticks() < 0 || req.LimitPrice.Ticks() < 0 || req.StopPrice.Ticks() < 0 || req.ExpectedCost.Ticks() < 0 {
		g.stateMu.Unlock()
		return OrderReport{}, fmt.Errorf("%w: negative order price or cost", ErrInvalidOrder)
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
	if req.ApprovalEpoch != g.haltEpoch {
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
			if e.Symbol != req.Symbol || !isOpenAtVenueLocal(e) {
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

	effMarket := req.Market
	if effMarket == 0 {
		effMarket = instrument.MarketKRXKOSPI
	}
	effDate := req.Date
	if effDate.IsZero() {
		effDate = timeline.DateFromKSTMicros(g.nowMicrosLocked())
	}
	isKRXExch := instrument.IsKRXExchangeMarket(effMarket)
	var refPrice fixed.Price
	switch req.Type {
	case OrderLimit:
		if req.TIF == TIFMOO || req.TIF == TIFMOC {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: auction tif requires market order", ErrInvalidOrder)
		}
		if !req.StopPrice.IsZero() {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: limit order must not set stop price", ErrInvalidOrder)
		}
		if req.LimitPrice.Ticks() <= 0 {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: limit order requires positive limit price", ErrInvalidOrder)
		}
		if isKRXExch && !instrument.IsOnKRXTickGrid(req.LimitPrice, effMarket, effDate) {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: limit price %d off KRX tick grid", ErrInvalidOrder, req.LimitPrice.Ticks())
		}
		refPrice = req.LimitPrice
		if req.ExpectedPrice.Ticks() > refPrice.Ticks() {
			refPrice = req.ExpectedPrice
		}
	case OrderStop:
		if req.TIF == TIFMOO || req.TIF == TIFMOC {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: auction tif requires market order", ErrInvalidOrder)
		}
		if !req.LimitPrice.IsZero() {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: stop order must not set limit price", ErrInvalidOrder)
		}
		if req.StopPrice.Ticks() <= 0 {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: stop order requires positive stop price", ErrInvalidOrder)
		}
		if isKRXExch && !instrument.IsOnKRXTickGrid(req.StopPrice, effMarket, effDate) {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: stop price %d off KRX tick grid", ErrInvalidOrder, req.StopPrice.Ticks())
		}
		refPrice = req.StopPrice
		if req.ExpectedPrice.Ticks() > refPrice.Ticks() {
			refPrice = req.ExpectedPrice
		}
	case OrderStopLimit:
		if req.TIF == TIFMOO || req.TIF == TIFMOC {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: auction tif requires market order", ErrInvalidOrder)
		}
		if req.StopPrice.Ticks() <= 0 || req.LimitPrice.Ticks() <= 0 {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: stop-limit order requires positive stop and limit prices", ErrInvalidOrder)
		}
		if isKRXExch {
			if !instrument.IsOnKRXTickGrid(req.StopPrice, effMarket, effDate) {
				g.stateMu.Unlock()
				return OrderReport{}, fmt.Errorf("%w: stop price %d off KRX tick grid", ErrInvalidOrder, req.StopPrice.Ticks())
			}
			if !instrument.IsOnKRXTickGrid(req.LimitPrice, effMarket, effDate) {
				g.stateMu.Unlock()
				return OrderReport{}, fmt.Errorf("%w: limit price %d off KRX tick grid", ErrInvalidOrder, req.LimitPrice.Ticks())
			}
		}
		refPrice = req.LimitPrice
		if req.StopPrice.Ticks() > refPrice.Ticks() {
			refPrice = req.StopPrice
		}
		if req.ExpectedPrice.Ticks() > refPrice.Ticks() {
			refPrice = req.ExpectedPrice
		}
	case OrderMarket:
		if !req.LimitPrice.IsZero() {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: market order must not set limit price", ErrInvalidOrder)
		}
		if !req.StopPrice.IsZero() {
			g.stateMu.Unlock()
			return OrderReport{}, fmt.Errorf("%w: market order must not set stop price", ErrInvalidOrder)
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
	if !req.ReduceOnly && g.flags.MaxOrderKRW.Ticks() > 0 && notional.Ticks() > g.flags.MaxOrderKRW.Ticks() {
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
		g.reconciled = false
		if g.wal != nil {
			if wErr := g.wal.Append(WALRecord{
				Kind:          "CANCEL_CONFIRMED",
				TimestampUs:   g.nowMicrosLocked(),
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

	sentUs := g.nowMicrosLocked()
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
		StopPrice:     req.StopPrice,
		RefPrice:      refPrice,
		ExpectedPrice: req.ExpectedPrice,
		ExpectedCost:  req.ExpectedCost,
		ReduceOnly:    req.ReduceOnly,
		LocateID:      req.LocateID,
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
			LocateID:           req.LocateID,
			ApprovalEpoch:      req.ApprovalEpoch,
			State:              StatePendingNew,
			Sent:               true,
			OrderQtyTicks:      req.Qty.Ticks(),
			LimitPriceTicks:    req.LimitPrice.Ticks(),
			StopPriceTicks:     req.StopPrice.Ticks(),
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
	g.reconciled = false
	g.stateMu.Unlock()

	rep, submitErr := g.port.SubmitOrder(ctx, req)

	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	g.reconciled = false

	if submitErr != nil {
		if errors.Is(submitErr, ErrOrderRejected) {
			if _, stepErr := StepOrder(entry, EvReject, fixed.Qty{}, false, g.maxAttempts); stepErr != nil {
				_ = g.latchHaltLocked("submit_reject_illegal:"+req.ClientOrderID, true)
				return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, stepErr
			}
			if g.wal != nil {
				if wErr := g.wal.Append(WALRecord{
					Kind:          "REPORT",
					TimestampUs:   g.nowMicrosLocked(),
					ClientOrderID: req.ClientOrderID,
					IntentID:      req.IntentID,
					Attempt:       entry.Attempt,
					Symbol:        req.Symbol,
					State:         entry.State,
					Sent:          entry.Sent,
					OrderQtyTicks: entry.OrderQty.Ticks(),
					Reason:        rep.RejectReason,
					HaltEpoch:     g.haltEpoch,
				}); wErr != nil {
					_ = g.latchHaltLocked("wal_append_reject:"+req.ClientOrderID, true)
				}
			}
			rep.ClientOrderID = req.ClientOrderID
			rep.State = StateRejected
			return rep, submitErr
		}

		_, _ = StepOrder(entry, EvTimeout, fixed.Qty{}, false, g.maxAttempts)
		if g.wal != nil {
			_ = g.wal.Append(WALRecord{
				Kind:          "TIMEOUT",
				TimestampUs:   g.nowMicrosLocked(),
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
		if strings.TrimSpace(rep.BrokerOrderID) == "" {
			_ = g.latchHaltLocked("acked_empty_broker_id:"+req.ClientOrderID, true)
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
		_, _, _, newCumNotional, effAvgPx, fDeltaErr := computeFillDelta(entry, rep.FilledQty, rep.AvgFillPrice, rep.CumFillNotional)
		if fDeltaErr != nil {
			_ = g.latchHaltLocked("submit_fill_payload:"+req.ClientOrderID, true)
			return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, fDeltaErr
		}
		if _, stepErr := StepOrder(entry, EvFill, rep.FilledQty, false, g.maxAttempts); stepErr != nil {
			_ = g.latchHaltLocked("submit_fill_step:"+req.ClientOrderID, true)
			return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, stepErr
		}
		entry.FilledNotional = newCumNotional
		entry.AvgFillPrice = effAvgPx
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
			_, _, _, newCumNotional, effAvgPx, fDeltaErr := computeFillDelta(entry, rep.FilledQty, rep.AvgFillPrice, rep.CumFillNotional)
			if fDeltaErr != nil {
				_ = g.latchHaltLocked("submit_expire_payload:"+req.ClientOrderID, true)
				return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, fDeltaErr
			}
			if _, stepErr := StepOrder(entry, EvFill, rep.FilledQty, false, g.maxAttempts); stepErr != nil {
				_ = g.latchHaltLocked("submit_expire_fill:"+req.ClientOrderID, true)
				return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, stepErr
			}
			entry.FilledNotional = newCumNotional
			entry.AvgFillPrice = effAvgPx
		}
		if _, stepErr := StepOrder(entry, EvExpire, fixed.Qty{}, false, g.maxAttempts); stepErr != nil {
			_ = g.latchHaltLocked("submit_expire_step:"+req.ClientOrderID, true)
			return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, stepErr
		}
	default:
		_ = g.latchHaltLocked("submit_invalid_report_state:"+req.ClientOrderID, true)
		return OrderReport{ClientOrderID: req.ClientOrderID, State: entry.State}, ErrPayloadInvalid
	}

	rep.ClientOrderID = req.ClientOrderID
	rep.BrokerOrgNo = entry.BrokerOrgNo
	rep.BrokerOrderID = entry.BrokerOrderID
	rep.State = entry.State
	rep.FilledQty = entry.FilledQty
	rep.AvgFillPrice = entry.AvgFillPrice
	rep.CumFillNotional = entry.FilledNotional

	if g.wal != nil {
		if err := g.wal.Append(WALRecord{
			Kind:              "REPORT",
			TimestampUs:       g.nowMicrosLocked(),
			ClientOrderID:     req.ClientOrderID,
			IntentID:          req.IntentID,
			Attempt:           entry.Attempt,
			Symbol:            req.Symbol,
			State:             entry.State,
			Sent:              entry.Sent,
			Acked:             entry.Acked,
			OrderQtyTicks:     entry.OrderQty.Ticks(),
			FillQtyTicks:      entry.FilledQty.Ticks(),
			FillNotionalTicks: entry.FilledNotional.Ticks(),
			AvgFillPriceTicks: entry.AvgFillPrice.Ticks(),
			PriceTicks:        entry.AvgFillPrice.Ticks(),
			BrokerOrgNo:       entry.BrokerOrgNo,
			BrokerOrderID:     entry.BrokerOrderID,
			Reason:            rep.RejectReason,
			HaltEpoch:         g.haltEpoch,
		}); err != nil {
			_ = g.latchHaltLocked("wal_append_report:"+req.ClientOrderID, true)
			return rep, err
		}
	}

	if entry.FilledQty.Ticks() > 0 {
		g.recordResidualLocked(req.ClientOrderID, req.Symbol, req.Side, req.ExpectedPrice, entry.AvgFillPrice, req.ExpectedCost, rep.Fee, rep.Tax)
	}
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
	g.reconciled = false
	if wasUnsent && next == StateCanceled {
		if g.wal != nil {
			if err := g.wal.Append(WALRecord{
				Kind:          "CANCEL_CONFIRMED",
				TimestampUs:   g.nowMicrosLocked(),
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
			Kind:              "CANCEL_REQ",
			TimestampUs:       g.nowMicrosLocked(),
			ClientOrderID:     clientOrderID,
			IntentID:          entry.IntentID,
			Attempt:           entry.Attempt,
			Symbol:            entry.Symbol,
			State:             entry.State,
			Sent:              entry.Sent,
			Acked:             entry.Acked,
			OrderQtyTicks:     entry.OrderQty.Ticks(),
			FillQtyTicks:      entry.FilledQty.Ticks(),
			FillNotionalTicks: entry.FilledNotional.Ticks(),
			AvgFillPriceTicks: entry.AvgFillPrice.Ticks(),
			BrokerOrgNo:       entry.BrokerOrgNo,
			BrokerOrderID:     entry.BrokerOrderID,
			HaltEpoch:         g.haltEpoch,
		}); err != nil {
			g.stateMu.Unlock()
			return OrderReport{}, err
		}
	}
	var cancelDate timeline.Date
	if entry.SentAtMicros > 0 {
		cancelDate = timeline.DateFromKSTMicros(entry.SentAtMicros)
	}
	if cancelDate.IsZero() {
		cancelDate = timeline.DateFromKSTMicros(g.nowMicrosLocked())
	}
	creq := CancelRequest{
		ClientOrderID: entry.ClientOrderID,
		BrokerOrgNo:   entry.BrokerOrgNo,
		BrokerOrderID: entry.BrokerOrderID,
		Symbol:        entry.Symbol,
		Date:          cancelDate,
	}
	g.stateMu.Unlock()

	rep, cancelErr := g.port.CancelOrder(ctx, creq)

	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	g.reconciled = false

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
					Kind:              "CANCEL_DENIED",
					TimestampUs:       g.nowMicrosLocked(),
					ClientOrderID:     clientOrderID,
					IntentID:          entry.IntentID,
					Attempt:           entry.Attempt,
					Symbol:            entry.Symbol,
					State:             entry.State,
					Sent:              entry.Sent,
					Acked:             entry.Acked,
					OrderQtyTicks:     entry.OrderQty.Ticks(),
					FillQtyTicks:      entry.FilledQty.Ticks(),
					FillNotionalTicks: entry.FilledNotional.Ticks(),
					AvgFillPriceTicks: entry.AvgFillPrice.Ticks(),
					BrokerOrgNo:       entry.BrokerOrgNo,
					BrokerOrderID:     entry.BrokerOrderID,
					Reason:            cancelErr.Error(),
					HaltEpoch:         g.haltEpoch,
				})
			}
			if dErr != nil || deniedNext == StateUnknown {
				_ = g.latchHaltLocked("cancel_denied_unknown:"+clientOrderID, true)
			}
			return OrderReport{
				ClientOrderID:   clientOrderID,
				BrokerOrgNo:     entry.BrokerOrgNo,
				BrokerOrderID:   entry.BrokerOrderID,
				State:           entry.State,
				FilledQty:       entry.FilledQty,
				AvgFillPrice:    entry.AvgFillPrice,
				CumFillNotional: entry.FilledNotional,
			}, cancelErr
		}

		_, _ = StepOrder(entry, EvTimeout, fixed.Qty{}, false, g.maxAttempts)
		if g.wal != nil {
			_ = g.wal.Append(WALRecord{
				Kind:              "TIMEOUT",
				TimestampUs:       g.nowMicrosLocked(),
				ClientOrderID:     clientOrderID,
				IntentID:          entry.IntentID,
				Attempt:           entry.Attempt,
				Symbol:            entry.Symbol,
				State:             entry.State,
				Sent:              entry.Sent,
				Acked:             entry.Acked,
				OrderQtyTicks:     entry.OrderQty.Ticks(),
				FillQtyTicks:      entry.FilledQty.Ticks(),
				FillNotionalTicks: entry.FilledNotional.Ticks(),
				AvgFillPriceTicks: entry.AvgFillPrice.Ticks(),
				BrokerOrgNo:       entry.BrokerOrgNo,
				BrokerOrderID:     entry.BrokerOrderID,
				Reason:            cancelErr.Error(),
				HaltEpoch:         g.haltEpoch,
			})
		}
		_ = g.latchHaltLocked("cancel_timeout:"+clientOrderID, true)
		return OrderReport{
			ClientOrderID:   clientOrderID,
			BrokerOrgNo:     entry.BrokerOrgNo,
			BrokerOrderID:   entry.BrokerOrderID,
			State:           StateUnknown,
			FilledQty:       entry.FilledQty,
			AvgFillPrice:    entry.AvgFillPrice,
			CumFillNotional: entry.FilledNotional,
		}, cancelErr
	}

	if rep.FilledQty.Ticks() > entry.OrderQty.Ticks() || (rep.State == StateFilled && rep.FilledQty.Ticks() != entry.OrderQty.Ticks()) {
		_ = g.latchHaltLocked("cancel_overfill:"+clientOrderID, true)
		return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, ErrPayloadInvalid
	}
	if rep.BrokerOrgNo != "" && entry.BrokerOrgNo == "" {
		entry.BrokerOrgNo = rep.BrokerOrgNo
	}
	if rep.BrokerOrderID != "" && entry.BrokerOrderID == "" {
		entry.BrokerOrderID = rep.BrokerOrderID
	}
	if rep.FilledQty.Ticks() > entry.FilledQty.Ticks() {
		prevFilledTicks := entry.FilledQty.Ticks()
		_, _, slicePx, newCumNotional, effAvgPx, fDeltaErr := computeFillDelta(entry, rep.FilledQty, rep.AvgFillPrice, rep.CumFillNotional)
		if fDeltaErr != nil {
			_ = g.latchHaltLocked("cancel_fill_payload:"+clientOrderID, true)
			return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, fDeltaErr
		}
		if _, fErr := StepOrder(entry, EvFill, rep.FilledQty, false, g.maxAttempts); fErr != nil {
			_ = g.latchHaltLocked("cancel_fill_step:"+clientOrderID, true)
			return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, fErr
		}
		entry.FilledNotional = newCumNotional
		entry.AvgFillPrice = effAvgPx
		if g.wal != nil {
			if err := g.wal.Append(WALRecord{
				Kind:              "POST_FILL",
				TimestampUs:       g.nowMicrosLocked(),
				ClientOrderID:     clientOrderID,
				IntentID:          entry.IntentID,
				Attempt:           entry.Attempt,
				Symbol:            entry.Symbol,
				State:             entry.State,
				Sent:              entry.Sent,
				Acked:             entry.Acked,
				OrderQtyTicks:     entry.OrderQty.Ticks(),
				FillQtyTicks:      entry.FilledQty.Ticks(),
				FillNotionalTicks: entry.FilledNotional.Ticks(),
				AvgFillPriceTicks: entry.AvgFillPrice.Ticks(),
				PriceTicks:        slicePx.Ticks(),
				BrokerOrgNo:       entry.BrokerOrgNo,
				BrokerOrderID:     entry.BrokerOrderID,
				HaltEpoch:         g.haltEpoch,
			}); err != nil {
				_ = g.latchHaltLocked("wal_append_post_fill:"+clientOrderID, true)
				return OrderReport{
					ClientOrderID:   clientOrderID,
					BrokerOrgNo:     entry.BrokerOrgNo,
					BrokerOrderID:   entry.BrokerOrderID,
					State:           entry.State,
					FilledQty:       entry.FilledQty,
					AvgFillPrice:    entry.AvgFillPrice,
					CumFillNotional: entry.FilledNotional,
				}, err
			}
		}
		if prevFilledTicks == 0 && entry.FilledQty.Ticks() > 0 && entry.AvgFillPrice.Ticks() > 0 && entry.ExpectedPrice.Ticks() > 0 {
			g.recordResidualLocked(clientOrderID, entry.Symbol, entry.Side, entry.ExpectedPrice, entry.AvgFillPrice, entry.ExpectedCost, rep.Fee, rep.Tax)
		}
	}
	if entry.State == StatePendingCancel {
		switch rep.State {
		case StateCanceled:
			if _, cErr := StepOrder(entry, EvCancelConfirmed, fixed.Qty{}, false, g.maxAttempts); cErr != nil {
				_ = g.latchHaltLocked("cancel_confirm_step:"+clientOrderID, true)
				return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, cErr
			}
			if g.wal != nil {
				if err := g.wal.Append(WALRecord{
					Kind:              "CANCEL_CONFIRMED",
					TimestampUs:       g.nowMicrosLocked(),
					ClientOrderID:     clientOrderID,
					IntentID:          entry.IntentID,
					Attempt:           entry.Attempt,
					Symbol:            entry.Symbol,
					State:             entry.State,
					Sent:              entry.Sent,
					Acked:             entry.Acked,
					OrderQtyTicks:     entry.OrderQty.Ticks(),
					FillQtyTicks:      entry.FilledQty.Ticks(),
					FillNotionalTicks: entry.FilledNotional.Ticks(),
					AvgFillPriceTicks: entry.AvgFillPrice.Ticks(),
					PriceTicks:        entry.AvgFillPrice.Ticks(),
					BrokerOrgNo:       entry.BrokerOrgNo,
					BrokerOrderID:     entry.BrokerOrderID,
					HaltEpoch:         g.haltEpoch,
				}); err != nil {
					return OrderReport{}, err
				}
			}
		case StateExpired:
			if _, eErr := StepOrder(entry, EvExpire, fixed.Qty{}, false, g.maxAttempts); eErr != nil {
				_ = g.latchHaltLocked("cancel_expire_step:"+clientOrderID, true)
				return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, eErr
			}
			if g.wal != nil {
				if err := g.wal.Append(WALRecord{
					Kind:              "EXPIRE",
					TimestampUs:       g.nowMicrosLocked(),
					ClientOrderID:     clientOrderID,
					IntentID:          entry.IntentID,
					Attempt:           entry.Attempt,
					Symbol:            entry.Symbol,
					State:             entry.State,
					Sent:              entry.Sent,
					Acked:             entry.Acked,
					OrderQtyTicks:     entry.OrderQty.Ticks(),
					FillQtyTicks:      entry.FilledQty.Ticks(),
					FillNotionalTicks: entry.FilledNotional.Ticks(),
					AvgFillPriceTicks: entry.AvgFillPrice.Ticks(),
					PriceTicks:        entry.AvgFillPrice.Ticks(),
					BrokerOrgNo:       entry.BrokerOrgNo,
					BrokerOrderID:     entry.BrokerOrderID,
					HaltEpoch:         g.haltEpoch,
				}); err != nil {
					return OrderReport{}, err
				}
			}
		case StatePendingNew, StateAcked, StatePartiallyFilled, StatePendingCancel:
		default:
			_, _ = StepOrder(entry, EvTimeout, fixed.Qty{}, false, g.maxAttempts)
			if g.wal != nil {
				_ = g.wal.Append(WALRecord{
					Kind:              "TIMEOUT",
					TimestampUs:       g.nowMicrosLocked(),
					ClientOrderID:     clientOrderID,
					IntentID:          entry.IntentID,
					Attempt:           entry.Attempt,
					Symbol:            entry.Symbol,
					State:             entry.State,
					Sent:              entry.Sent,
					Acked:             entry.Acked,
					OrderQtyTicks:     entry.OrderQty.Ticks(),
					FillQtyTicks:      entry.FilledQty.Ticks(),
					FillNotionalTicks: entry.FilledNotional.Ticks(),
					AvgFillPriceTicks: entry.AvgFillPrice.Ticks(),
					BrokerOrgNo:       entry.BrokerOrgNo,
					BrokerOrderID:     entry.BrokerOrderID,
					Reason:            "unexpected cancel response state:" + rep.State.String(),
					HaltEpoch:         g.haltEpoch,
				})
			}
			_ = g.latchHaltLocked("cancel_unexpected_state:"+clientOrderID, true)
			return OrderReport{
				ClientOrderID:   clientOrderID,
				BrokerOrgNo:     entry.BrokerOrgNo,
				BrokerOrderID:   entry.BrokerOrderID,
				State:           StateUnknown,
				FilledQty:       entry.FilledQty,
				AvgFillPrice:    entry.AvgFillPrice,
				CumFillNotional: entry.FilledNotional,
			}, ErrPayloadInvalid
		}
	}

	outAvgPx := entry.AvgFillPrice
	if outAvgPx.IsZero() {
		outAvgPx = rep.AvgFillPrice
	}
	return OrderReport{
		ClientOrderID:   clientOrderID,
		BrokerOrgNo:     entry.BrokerOrgNo,
		BrokerOrderID:   entry.BrokerOrderID,
		State:           entry.State,
		FilledQty:       entry.FilledQty,
		AvgFillPrice:    outAvgPx,
		CumFillNotional: entry.FilledNotional,
		Fee:             rep.Fee,
		Tax:             rep.Tax,
	}, nil
}

type preparedOrderQuery struct {
	clientOrderID string
	orgNo         string
	ordID         string
	date          timeline.Date
	useUnattr     bool
	unattr        UnattributedOrderQuery
}

func (g *GuardedExecutor) isBrokerOrderIDBoundToOtherLocked(selfCID, brokerOrderID string) bool {
	bid := strings.TrimSpace(brokerOrderID)
	if bid == "" {
		return false
	}
	for cid, oe := range g.orders {
		if cid != selfCID && oe != nil && strings.TrimSpace(oe.BrokerOrderID) == bid {
			return true
		}
	}
	return false
}

func (g *GuardedExecutor) prepareOrderQueryLocked(e *OrderEntry, date timeline.Date) preparedOrderQuery {
	qDate := date
	if qDate.IsZero() && e.SentAtMicros > 0 {
		qDate = timeline.DateFromKSTMicros(e.SentAtMicros)
	}
	orgNo := strings.TrimSpace(e.BrokerOrgNo)
	ordID := strings.TrimSpace(e.BrokerOrderID)
	pq := preparedOrderQuery{
		clientOrderID: e.ClientOrderID,
		orgNo:         orgNo,
		ordID:         ordID,
		date:          qDate,
	}
	if ordID == "" {
		if _, ok := g.port.(UnattributedOrderPort); ok {
			excl := make(map[string]bool)
			for _, oe := range g.orders {
				if oe != nil {
					if bid := strings.TrimSpace(oe.BrokerOrderID); bid != "" {
						excl[bid] = true
					}
				}
			}
			pq.useUnattr = true
			pq.unattr = UnattributedOrderQuery{
				ClientOrderID:         e.ClientOrderID,
				Symbol:                e.Symbol,
				Side:                  e.Side,
				OrderQty:              e.OrderQty,
				SentAtMicros:          e.SentAtMicros,
				Date:                  qDate,
				ExcludeBrokerOrderIDs: excl,
			}
		}
	}
	return pq
}

func (g *GuardedExecutor) executeOrderQuery(ctx context.Context, pq preparedOrderQuery) (OrderReport, error) {
	if pq.useUnattr {
		if uPort, ok := g.port.(UnattributedOrderPort); ok {
			return uPort.QueryUnattributedOrder(ctx, pq.unattr)
		}
	}
	return g.port.QueryOrder(ctx, pq.clientOrderID, pq.orgNo, pq.ordID, pq.date)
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
	pq := g.prepareOrderQueryLocked(entry, date)
	g.stateMu.Unlock()

	rep, queryErr := g.executeOrderQuery(ctx, pq)

	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	g.reconciled = false

	if queryErr != nil {
		if errors.Is(queryErr, ErrOrderNotFound) {
			nowUs := g.nowMicrosLocked()
			elapsedUs := int64(nowUs) - int64(entry.SentAtMicros)
			boundOK := elapsedUs > g.notFoundBoundMicros
			if g.notFoundBoundMicros <= 0 {
				boundOK = elapsedUs >= 0
			}
			effectiveAuth := notFoundAuthoritative && entry.SentAtMicros > 0 && boundOK
			next, stepErr := StepOrder(entry, EvQueryNotFound, fixed.Qty{}, effectiveAuth, g.maxAttempts)
			if stepErr != nil {
				_ = g.latchHaltLocked("query_not_found_invalid:"+clientOrderID, true)
				return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, stepErr
			}
			if g.wal != nil {
				if err := g.wal.Append(WALRecord{
					Kind:              "QUERY",
					TimestampUs:       nowUs,
					ClientOrderID:     clientOrderID,
					IntentID:          entry.IntentID,
					Attempt:           entry.Attempt,
					Symbol:            entry.Symbol,
					State:             next,
					Sent:              entry.Sent,
					Acked:             entry.Acked,
					OrderQtyTicks:     entry.OrderQty.Ticks(),
					FillQtyTicks:      entry.FilledQty.Ticks(),
					FillNotionalTicks: entry.FilledNotional.Ticks(),
					AvgFillPriceTicks: entry.AvgFillPrice.Ticks(),
					BrokerOrgNo:       entry.BrokerOrgNo,
					BrokerOrderID:     entry.BrokerOrderID,
					HaltEpoch:         g.haltEpoch,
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

	if rep.BrokerOrderID != "" && g.isBrokerOrderIDBoundToOtherLocked(clientOrderID, rep.BrokerOrderID) {
		_ = g.latchHaltLocked("query_duplicate_broker_id:"+clientOrderID, true)
		return OrderReport{ClientOrderID: clientOrderID, State: StateUnknown}, ErrIntentConflict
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
		var newCumNotional fixed.Notional
		var effAvgPx fixed.Price
		hasFillAdvance := rep.FilledQty.Ticks() > entry.FilledQty.Ticks()
		if hasFillAdvance {
			var fErr error
			_, _, _, newCumNotional, effAvgPx, fErr = computeFillDelta(entry, rep.FilledQty, rep.AvgFillPrice, rep.CumFillNotional)
			if fErr != nil {
				_ = g.latchHaltLocked("query_fill_payload:"+clientOrderID, true)
				return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, fErr
			}
		}
		if _, stepErr := StepOrder(entry, EvQueryFilled, rep.FilledQty, false, g.maxAttempts); stepErr != nil {
			_ = g.latchHaltLocked("query_filled_invalid:"+clientOrderID, true)
			return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, stepErr
		}
		if hasFillAdvance {
			entry.FilledNotional = newCumNotional
			entry.AvgFillPrice = effAvgPx
		}
	case StateCanceled:
		var newCumNotional fixed.Notional
		var effAvgPx fixed.Price
		hasFillAdvance := rep.FilledQty.Ticks() > entry.FilledQty.Ticks()
		if hasFillAdvance {
			var fErr error
			_, _, _, newCumNotional, effAvgPx, fErr = computeFillDelta(entry, rep.FilledQty, rep.AvgFillPrice, rep.CumFillNotional)
			if fErr != nil {
				_ = g.latchHaltLocked("query_cancel_payload:"+clientOrderID, true)
				return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, fErr
			}
		}
		if _, stepErr := StepOrder(entry, EvQueryCanceled, rep.FilledQty, false, g.maxAttempts); stepErr != nil {
			_ = g.latchHaltLocked("query_canceled_invalid:"+clientOrderID, true)
			return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, stepErr
		}
		if hasFillAdvance {
			entry.FilledNotional = newCumNotional
			entry.AvgFillPrice = effAvgPx
		}
	case StateExpired:
		var newCumNotional fixed.Notional
		var effAvgPx fixed.Price
		hasFillAdvance := rep.FilledQty.Ticks() > entry.FilledQty.Ticks()
		if hasFillAdvance {
			var fErr error
			_, _, _, newCumNotional, effAvgPx, fErr = computeFillDelta(entry, rep.FilledQty, rep.AvgFillPrice, rep.CumFillNotional)
			if fErr != nil {
				_ = g.latchHaltLocked("query_expire_payload:"+clientOrderID, true)
				return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, fErr
			}
		}
		if _, stepErr := StepOrder(entry, EvQueryExpired, rep.FilledQty, false, g.maxAttempts); stepErr != nil {
			_ = g.latchHaltLocked("query_expired_invalid:"+clientOrderID, true)
			return OrderReport{ClientOrderID: clientOrderID, State: entry.State}, stepErr
		}
		if hasFillAdvance {
			entry.FilledNotional = newCumNotional
			entry.AvgFillPrice = effAvgPx
		}
	case StatePendingNew, StateAcked, StatePartiallyFilled, StatePendingCancel:
	default:
		_ = g.latchHaltLocked("query_invalid_state:"+clientOrderID, true)
		return OrderReport{ClientOrderID: clientOrderID, State: StateUnknown}, ErrPayloadInvalid
	}

	if g.wal != nil {
		if err := g.wal.Append(WALRecord{
			Kind:              "QUERY",
			TimestampUs:       g.nowMicrosLocked(),
			ClientOrderID:     clientOrderID,
			IntentID:          entry.IntentID,
			Attempt:           entry.Attempt,
			Symbol:            entry.Symbol,
			State:             entry.State,
			Sent:              entry.Sent,
			Acked:             entry.Acked,
			OrderQtyTicks:     entry.OrderQty.Ticks(),
			FillQtyTicks:      entry.FilledQty.Ticks(),
			FillNotionalTicks: entry.FilledNotional.Ticks(),
			AvgFillPriceTicks: entry.AvgFillPrice.Ticks(),
			PriceTicks:        entry.AvgFillPrice.Ticks(),
			BrokerOrgNo:       entry.BrokerOrgNo,
			BrokerOrderID:     entry.BrokerOrderID,
			HaltEpoch:         g.haltEpoch,
		}); err != nil {
			return OrderReport{}, err
		}
	}

	if prevFilledTicks == 0 && entry.FilledQty.Ticks() > 0 && entry.AvgFillPrice.Ticks() > 0 && entry.ExpectedPrice.Ticks() > 0 {
		g.recordResidualLocked(clientOrderID, entry.Symbol, entry.Side, entry.ExpectedPrice, entry.AvgFillPrice, entry.ExpectedCost, rep.Fee, rep.Tax)
	}
	outFilled := entry.FilledQty
	outAvgPx := entry.AvgFillPrice
	outNotional := entry.FilledNotional
	if entry.State == StateUnknown && rep.FilledQty.Ticks() > outFilled.Ticks() {
		outFilled = rep.FilledQty
		outAvgPx = rep.AvgFillPrice
		outNotional = rep.CumFillNotional
	} else if outAvgPx.IsZero() {
		outAvgPx = rep.AvgFillPrice
	}
	return OrderReport{
		ClientOrderID:   clientOrderID,
		BrokerOrgNo:     entry.BrokerOrgNo,
		BrokerOrderID:   entry.BrokerOrderID,
		State:           entry.State,
		FilledQty:       outFilled,
		AvgFillPrice:    outAvgPx,
		CumFillNotional: outNotional,
		Fee:             rep.Fee,
		Tax:             rep.Tax,
	}, nil
}

func (g *GuardedExecutor) SetNotFoundAuthorityBound(d time.Duration) {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	if d < 0 {
		d = 0
	}
	g.notFoundBoundMicros = d.Microseconds()
}

func (g *GuardedExecutor) SetClock(fn func() timeline.UtcMicros) {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	g.clockFn = fn
}

func (g *GuardedExecutor) appendOrderWALLocked(kind string, e *OrderEntry, priceTicks int64, reason string) error {
	if g.wal == nil {
		return nil
	}
	return g.wal.Append(WALRecord{
		Kind:              kind,
		TimestampUs:       g.nowMicrosLocked(),
		ClientOrderID:     e.ClientOrderID,
		IntentID:          e.IntentID,
		Attempt:           e.Attempt,
		Symbol:            e.Symbol,
		Market:            e.Market,
		Side:              e.Side,
		OrderType:         e.Type,
		TIF:               e.TIF,
		ReduceOnly:        e.ReduceOnly,
		ApprovalEpoch:     e.ApprovalEpoch,
		State:             e.State,
		Sent:              e.Sent,
		Acked:             e.Acked,
		OrderQtyTicks:     e.OrderQty.Ticks(),
		FillQtyTicks:      e.FilledQty.Ticks(),
		FillNotionalTicks: e.FilledNotional.Ticks(),
		AvgFillPriceTicks: e.AvgFillPrice.Ticks(),
		PriceTicks:        priceTicks,
		BrokerOrgNo:       e.BrokerOrgNo,
		BrokerOrderID:     e.BrokerOrderID,
		Reason:            reason,
		HaltEpoch:         g.haltEpoch,
	})
}

func (g *GuardedExecutor) SyncWorkingOrders(ctx context.Context, date timeline.Date) ([]FillDelta, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	g.opMu.Lock()
	defer g.opMu.Unlock()

	g.stateMu.Lock()
	var cids []string
	for cid, e := range g.orders {
		if e != nil && e.State != StateUnknown && isOpenAtVenueLocal(e) {
			cids = append(cids, cid)
		}
	}
	sort.Strings(cids)
	g.stateMu.Unlock()

	var deltas []FillDelta
	for _, cid := range cids {
		g.stateMu.Lock()
		e := g.orders[cid]
		if e == nil || e.State == StateUnknown || !isOpenAtVenueLocal(e) {
			g.stateMu.Unlock()
			continue
		}
		qDate := date
		if e.SentAtMicros > 0 {
			if sd := timeline.DateFromKSTMicros(e.SentAtMicros); !sd.IsZero() {
				qDate = sd
			}
		}
		pq := g.prepareOrderQueryLocked(e, qDate)
		g.stateMu.Unlock()

		qRep, qErr := g.executeOrderQuery(ctx, pq)

		g.stateMu.Lock()
		if qErr != nil {
			if errors.Is(qErr, ErrOrderNotFound) && !date.IsZero() && !qDate.IsZero() && qDate.Before(date) && e.TIF == TIFDay && e.FilledQty.IsZero() {
				if _, stepErr := StepOrder(e, EvExpire, fixed.Qty{}, false, g.maxAttempts); stepErr != nil {
					_ = g.latchHaltLocked("sync_expire_invalid:"+cid, true)
					g.stateMu.Unlock()
					return deltas, stepErr
				}
				g.reconciled = false
				if wErr := g.appendOrderWALLocked("EXPIRE", e, 0, "prior_day_not_found"); wErr != nil {
					_ = g.latchHaltLocked("wal_append_sync_expire:"+cid, true)
					g.stateMu.Unlock()
					return deltas, wErr
				}
				g.stateMu.Unlock()
				continue
			}
			_, _ = StepOrder(e, EvTimeout, fixed.Qty{}, false, g.maxAttempts)
			g.reconciled = false
			_ = g.appendOrderWALLocked("TIMEOUT", e, 0, qErr.Error())
			_ = g.latchHaltLocked("sync_working_timeout:"+cid, true)
			g.stateMu.Unlock()
			return deltas, qErr
		}

		if qRep.FilledQty.Ticks() > e.OrderQty.Ticks() ||
			qRep.FilledQty.Ticks() < e.FilledQty.Ticks() ||
			(qRep.State == StateFilled && qRep.FilledQty.Ticks() != e.OrderQty.Ticks()) {
			_, _ = StepOrder(e, EvTimeout, fixed.Qty{}, false, g.maxAttempts)
			g.reconciled = false
			_ = g.appendOrderWALLocked("TIMEOUT", e, 0, "invalid_query_payload")
			_ = g.latchHaltLocked("sync_working_payload:"+cid, true)
			g.stateMu.Unlock()
			return deltas, ErrPayloadInvalid
		}
		if qRep.BrokerOrderID != "" && g.isBrokerOrderIDBoundToOtherLocked(cid, qRep.BrokerOrderID) {
			_, _ = StepOrder(e, EvTimeout, fixed.Qty{}, false, g.maxAttempts)
			g.reconciled = false
			_ = g.appendOrderWALLocked("TIMEOUT", e, 0, "duplicate_broker_order_id")
			_ = g.latchHaltLocked("sync_working_dup_broker_id:"+cid, true)
			g.stateMu.Unlock()
			return deltas, ErrIntentConflict
		}

		boundChanged := false
		if qRep.BrokerOrgNo != "" && e.BrokerOrgNo == "" {
			e.BrokerOrgNo = qRep.BrokerOrgNo
			boundChanged = true
		}
		if qRep.BrokerOrderID != "" && e.BrokerOrderID == "" {
			e.BrokerOrderID = qRep.BrokerOrderID
			boundChanged = true
		}

		if e.State == StatePendingNew && (qRep.State == StateAcked || qRep.State == StatePartiallyFilled) {
			if _, stepErr := StepOrder(e, EvAck, fixed.Qty{}, false, g.maxAttempts); stepErr != nil {
				_ = g.latchHaltLocked("sync_ack_invalid:"+cid, true)
				g.stateMu.Unlock()
				return deltas, stepErr
			}
			g.reconciled = false
			boundChanged = false
			if wErr := g.appendOrderWALLocked("REPORT", e, 0, ""); wErr != nil {
				g.stateMu.Unlock()
				return deltas, wErr
			}
		}

		emittedIdx := -1
		if qRep.FilledQty.Ticks() > e.FilledQty.Ticks() {
			deltaQty, deltaNotional, slicePx, newCumNotional, effAvgPx, fDeltaErr := computeFillDelta(e, qRep.FilledQty, qRep.AvgFillPrice, qRep.CumFillNotional)
			if fDeltaErr != nil {
				_, _ = StepOrder(e, EvTimeout, fixed.Qty{}, false, g.maxAttempts)
				g.reconciled = false
				_ = g.appendOrderWALLocked("TIMEOUT", e, 0, "invalid_query_fill_notional")
				_ = g.latchHaltLocked("sync_working_payload:"+cid, true)
				g.stateMu.Unlock()
				return deltas, ErrPayloadInvalid
			}
			if _, stepErr := StepOrder(e, EvFill, qRep.FilledQty, false, g.maxAttempts); stepErr != nil {
				_ = g.latchHaltLocked("sync_fill_invalid:"+cid, true)
				g.stateMu.Unlock()
				return deltas, stepErr
			}
			e.FilledNotional = newCumNotional
			e.AvgFillPrice = effAvgPx
			g.reconciled = false
			boundChanged = false
			if wErr := g.appendOrderWALLocked("POST_FILL", e, slicePx.Ticks(), ""); wErr != nil {
				_ = g.latchHaltLocked("wal_append_sync_fill:"+cid, true)
				g.stateMu.Unlock()
				return deltas, wErr
			}
			if e.State == StateFilled && e.AvgFillPrice.Ticks() > 0 && e.ExpectedPrice.Ticks() > 0 {
				g.recordResidualLocked(cid, e.Symbol, e.Side, e.ExpectedPrice, e.AvgFillPrice, e.ExpectedCost, qRep.Fee, qRep.Tax)
			}
			emittedIdx = len(deltas)
			deltas = append(deltas, FillDelta{
				ClientOrderID: cid,
				IntentID:      e.IntentID,
				Symbol:        e.Symbol,
				Market:        e.Market,
				Side:          e.Side,
				DeltaQty:      deltaQty,
				DeltaNotional: deltaNotional,
				CumFilledQty:  e.FilledQty,
				FillPrice:     slicePx,
				State:         e.State,
			})
		}

		if !e.State.IsTerminal() {
			if qRep.State == StateCanceled {
				if e.State != StatePendingCancel {
					if _, stepErr := StepOrder(e, EvCancelRequested, fixed.Qty{}, false, g.maxAttempts); stepErr != nil {
						_ = g.latchHaltLocked("sync_cancel_req_invalid:"+cid, true)
						g.stateMu.Unlock()
						return deltas, stepErr
					}
					g.reconciled = false
					boundChanged = false
					if wErr := g.appendOrderWALLocked("CANCEL_REQ", e, 0, ""); wErr != nil {
						g.stateMu.Unlock()
						return deltas, wErr
					}
				}
				if _, stepErr := StepOrder(e, EvCancelConfirmed, fixed.Qty{}, false, g.maxAttempts); stepErr != nil {
					_ = g.latchHaltLocked("sync_cancel_conf_invalid:"+cid, true)
					g.stateMu.Unlock()
					return deltas, stepErr
				}
				g.reconciled = false
				boundChanged = false
				if wErr := g.appendOrderWALLocked("CANCEL_CONFIRMED", e, qRep.AvgFillPrice.Ticks(), ""); wErr != nil {
					g.stateMu.Unlock()
					return deltas, wErr
				}
				if emittedIdx >= 0 {
					deltas[emittedIdx].State = StateCanceled
				}
			} else if qRep.State == StateExpired {
				if _, stepErr := StepOrder(e, EvExpire, fixed.Qty{}, false, g.maxAttempts); stepErr != nil {
					_ = g.latchHaltLocked("sync_expire_step_invalid:"+cid, true)
					g.stateMu.Unlock()
					return deltas, stepErr
				}
				g.reconciled = false
				boundChanged = false
				if wErr := g.appendOrderWALLocked("EXPIRE", e, qRep.AvgFillPrice.Ticks(), ""); wErr != nil {
					_ = g.latchHaltLocked("wal_append_sync_expire:"+cid, true)
					g.stateMu.Unlock()
					return deltas, wErr
				}
				if emittedIdx >= 0 {
					deltas[emittedIdx].State = StateExpired
				}
			}
		}

		if boundChanged {
			g.reconciled = false
			if wErr := g.appendOrderWALLocked("BIND", e, 0, ""); wErr != nil {
				g.stateMu.Unlock()
				return deltas, wErr
			}
		}
		g.stateMu.Unlock()
	}
	return deltas, nil
}

func (g *GuardedExecutor) RecordRaceFill(clientOrderID string, cumFilledQty fixed.Qty, avgFillPrice fixed.Price) (FillDelta, error) {
	return g.RecordRaceFillWithNotional(clientOrderID, cumFilledQty, avgFillPrice, fixed.Notional{})
}

func (g *GuardedExecutor) RecordRaceFillWithNotional(clientOrderID string, cumFilledQty fixed.Qty, avgFillPrice fixed.Price, cumFillNotional fixed.Notional) (FillDelta, error) {
	cid := strings.TrimSpace(clientOrderID)
	if cid == "" {
		return FillDelta{}, ErrEmptyClientOrderID
	}
	g.opMu.Lock()
	defer g.opMu.Unlock()
	g.stateMu.Lock()
	defer g.stateMu.Unlock()

	entry, ok := g.orders[cid]
	if !ok || entry == nil {
		return FillDelta{}, fmt.Errorf("%w: unknown order %s", ErrInvalidOrder, cid)
	}
	if len(AllowedTransitions(entry.State, EvRaceFill)) == 0 {
		return FillDelta{}, ErrInvalidTransition
	}
	deltaQty, deltaNotional, slicePx, newCumNotional, effAvgPx, err := computeFillDelta(entry, cumFilledQty, avgFillPrice, cumFillNotional)
	if err != nil {
		return FillDelta{}, err
	}
	if _, err := StepOrder(entry, EvRaceFill, cumFilledQty, false, g.maxAttempts); err != nil {
		return FillDelta{}, err
	}
	entry.FilledNotional = newCumNotional
	entry.AvgFillPrice = effAvgPx
	g.reconciled = false
	if err := g.appendOrderWALLocked("RACE_FILL", entry, slicePx.Ticks(), ""); err != nil {
		return FillDelta{}, err
	}
	return FillDelta{
		ClientOrderID: cid,
		IntentID:      entry.IntentID,
		Symbol:        entry.Symbol,
		Market:        entry.Market,
		Side:          entry.Side,
		DeltaQty:      deltaQty,
		DeltaNotional: deltaNotional,
		CumFilledQty:  entry.FilledQty,
		FillPrice:     slicePx,
		State:         entry.State,
	}, nil
}

func (g *GuardedExecutor) BindUnknownBrokerOrder(clientOrderID, brokerOrgNo, brokerOrderID string) error {
	cid := strings.TrimSpace(clientOrderID)
	if cid == "" {
		return ErrEmptyClientOrderID
	}
	ordID := strings.TrimSpace(brokerOrderID)
	if ordID == "" {
		return fmt.Errorf("%w: broker order id required", ErrInvalidOrder)
	}
	orgNo := strings.TrimSpace(brokerOrgNo)

	g.opMu.Lock()
	defer g.opMu.Unlock()
	g.stateMu.Lock()
	defer g.stateMu.Unlock()

	entry, ok := g.orders[cid]
	if !ok || entry == nil {
		return fmt.Errorf("%w: unknown order %s", ErrInvalidOrder, cid)
	}
	if entry.State != StateUnknown {
		return fmt.Errorf("%w: order %s state is %s, want Unknown", ErrInvalidTransition, cid, entry.State)
	}
	if strings.TrimSpace(entry.BrokerOrderID) != "" {
		return fmt.Errorf("%w: order %s already bound to broker order %s", ErrInvalidOrder, cid, entry.BrokerOrderID)
	}
	if g.isBrokerOrderIDBoundToOtherLocked(cid, ordID) {
		return fmt.Errorf("%w: broker order id %s already bound to another local order", ErrInvalidOrder, ordID)
	}
	prevOrg := entry.BrokerOrgNo
	entry.BrokerOrgNo = orgNo
	entry.BrokerOrderID = ordID
	if err := g.appendOrderWALLocked("BIND", entry, 0, "operator_bind"); err != nil {
		entry.BrokerOrgNo = prevOrg
		entry.BrokerOrderID = ""
		return err
	}
	g.reconciled = false
	return nil
}
