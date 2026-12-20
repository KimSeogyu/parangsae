package execution

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/timeline"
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
	StatePending OrderState = iota + 1
	StateSubmitted
	StateAcked
	StatePartiallyFilled
	StateFilled
	StateCancelRequested
	StateCanceled
	StateRejected
	StateExpired
)

func (s OrderState) IsTerminal() bool {
	return s == StateFilled || s == StateCanceled || s == StateRejected || s == StateExpired
}

type LifecycleEvent uint8

const (
	EvSubmit LifecycleEvent = iota + 1
	EvAck
	EvPartialFill
	EvFill
	EvCancelReq
	EvCancelAck
	EvReject
	EvExpire
)

var (
	ErrInvalidTransition   = errors.New("execution: invalid order lifecycle transition")
	ErrUnsafeLiveFlags     = errors.New("execution: live safety flags incomplete")
	ErrNotReconciled       = errors.New("execution: broker reconciliation required before live dispatch")
	ErrReconcileMismatch   = errors.New("execution: local ledger diverges from broker account")
	ErrDuplicateOrder      = errors.New("execution: duplicate client order id")
	ErrOrderNotionalCap    = errors.New("execution: order exceeds max-order-krw cap")
	ErrDailyLossKillSwitch = errors.New("execution: daily loss kill-switch active")
)

func Transition(cur OrderState, ev LifecycleEvent) (OrderState, error) {
	if cur.IsTerminal() {
		return cur, ErrInvalidTransition
	}
	switch cur {
	case StatePending:
		if ev == EvSubmit {
			return StateSubmitted, nil
		}
		if ev == EvReject {
			return StateRejected, nil
		}
	case StateSubmitted:
		switch ev {
		case EvAck:
			return StateAcked, nil
		case EvPartialFill:
			return StatePartiallyFilled, nil
		case EvFill:
			return StateFilled, nil
		case EvReject:
			return StateRejected, nil
		case EvCancelReq:
			return StateCancelRequested, nil
		}
	case StateAcked:
		switch ev {
		case EvPartialFill:
			return StatePartiallyFilled, nil
		case EvFill:
			return StateFilled, nil
		case EvCancelReq:
			return StateCancelRequested, nil
		case EvCancelAck:
			return StateCanceled, nil
		case EvExpire:
			return StateExpired, nil
		}
	case StatePartiallyFilled:
		switch ev {
		case EvPartialFill:
			return StatePartiallyFilled, nil
		case EvFill:
			return StateFilled, nil
		case EvCancelReq:
			return StateCancelRequested, nil
		case EvCancelAck:
			return StateCanceled, nil
		case EvExpire:
			return StateExpired, nil
		}
	case StateCancelRequested:
		switch ev {
		case EvCancelAck:
			return StateCanceled, nil
		case EvFill:
			return StateFilled, nil
		case EvPartialFill:
			return StatePartiallyFilled, nil
		}
	}
	return cur, ErrInvalidTransition
}

type LiveSafetyFlags struct {
	Mode                Mode
	ConfirmLive         bool
	MaxOrderKRW         fixed.Notional
	MaxDailyLossKRW     fixed.Notional
	ProvenReceiptSHA256 string
	AllowUnverified     bool
}

func (f LiveSafetyFlags) Validate() error {
	if f.Mode == 0 {
		return fmt.Errorf("%w: mode unset", ErrUnsafeLiveFlags)
	}
	if f.Mode != ModeLive {
		return nil
	}
	if !f.ConfirmLive {
		return fmt.Errorf("%w: --confirm-live required", ErrUnsafeLiveFlags)
	}
	if f.MaxOrderKRW.Ticks() <= 0 {
		return fmt.Errorf("%w: --max-order-krw must be positive", ErrUnsafeLiveFlags)
	}
	if f.MaxDailyLossKRW.Ticks() <= 0 {
		return fmt.Errorf("%w: --max-daily-loss-krw must be positive", ErrUnsafeLiveFlags)
	}
	if f.ProvenReceiptSHA256 == "" && !f.AllowUnverified {
		return fmt.Errorf("%w: verified PROVEN_VALID receipt or --allow-unverified required", ErrUnsafeLiveFlags)
	}
	return nil
}

type OrderRequest struct {
	ClientOrderID string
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
	BrokerOrderID string
	State         OrderState
	FilledQty     fixed.Qty
	AvgPrice      fixed.Price
	Fee           fixed.Notional
	Tax           fixed.Notional
	RejectReason  string
	Timestamp     timeline.UtcMicros
}

type AccountState struct {
	Cash         fixed.Cash
	Positions    map[string]fixed.Qty
	OpenOrderIDs []string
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
	SubmitOrder(req OrderRequest) (OrderReport, error)
	CancelOrder(clientOrderID string) error
	FetchAccountState() (AccountState, error)
}

type WALRecord struct {
	Kind          string     `json:"kind"`
	ClientOrderID string     `json:"client_order_id"`
	Symbol        string     `json:"symbol"`
	State         OrderState `json:"state"`
	QtyTicks      int64      `json:"qty_ticks"`
	PriceTicks    int64      `json:"price_ticks"`
	BrokerOrderID string     `json:"broker_order_id,omitempty"`
}

type WAL struct {
	mu   sync.Mutex
	path string
	seen map[string]OrderState
}

func OpenWAL(path string) (*WAL, error) {
	w := &WAL{
		path: path,
		seen: make(map[string]OrderState),
	}
	if path == "" {
		return w, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("wal mkdir: %w", err)
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return w, nil
		}
		return nil, fmt.Errorf("wal open: %w", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var rec WALRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return nil, fmt.Errorf("wal decode: %w", err)
		}
		if rec.ClientOrderID != "" {
			w.seen[rec.ClientOrderID] = rec.State
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("wal scan: %w", err)
	}
	return w, nil
}

func (w *WAL) Has(clientOrderID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.seen[clientOrderID]
	return ok
}

func (w *WAL) Append(rec WALRecord) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.path != "" {
		b, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		b = append(b, '\n')
		f, err := os.OpenFile(w.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if _, err := f.Write(b); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	if rec.ClientOrderID != "" {
		w.seen[rec.ClientOrderID] = rec.State
	}
	return nil
}

type GuardedExecutor struct {
	mu            sync.Mutex
	port          ExecutionPort
	flags         LiveSafetyFlags
	wal           *WAL
	reconciled    bool
	halted        bool
	dailyLoss     fixed.Cash
	states        map[string]OrderState
	residuals     []ResidualRecord
}

func NewGuardedExecutor(port ExecutionPort, flags LiveSafetyFlags, wal *WAL) (*GuardedExecutor, error) {
	if err := flags.Validate(); err != nil {
		return nil, err
	}
	if port.Mode() != flags.Mode {
		return nil, fmt.Errorf("%w: port mode %s != flags mode %s", ErrUnsafeLiveFlags, port.Mode(), flags.Mode)
	}
	return &GuardedExecutor{
		port:       port,
		flags:      flags,
		wal:        wal,
		reconciled: flags.Mode != ModeLive,
		states:     make(map[string]OrderState),
	}, nil
}

func (g *GuardedExecutor) Reconcile(local *ledger.Ledger, cashToleranceTicks int64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	remote, err := g.port.FetchAccountState()
	if err != nil {
		return err
	}
	cashDiff := local.Cash.Ticks() - remote.Cash.Ticks()
	if cashDiff < 0 {
		cashDiff = -cashDiff
	}
	if cashDiff > cashToleranceTicks {
		g.halted = true
		return fmt.Errorf("%w: cash local=%d remote=%d", ErrReconcileMismatch, local.Cash.Ticks(), remote.Cash.Ticks())
	}
	for sym, pos := range local.Positions {
		rq := remote.Positions[sym]
		if rq.Ticks() != pos.Qty.Ticks() {
			g.halted = true
			return fmt.Errorf("%w: %s qty local=%d remote=%d", ErrReconcileMismatch, sym, pos.Qty.Ticks(), rq.Ticks())
		}
	}
	for sym, rq := range remote.Positions {
		if rq.IsZero() {
			continue
		}
		pos := local.Positions[sym]
		if pos == nil || pos.Qty.Ticks() != rq.Ticks() {
			g.halted = true
			return fmt.Errorf("%w: unexpected remote position %s qty=%d", ErrReconcileMismatch, sym, rq.Ticks())
		}
	}
	g.reconciled = true
	g.halted = false
	return nil
}

func (g *GuardedExecutor) RecordDailyLoss(loss fixed.Cash) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.dailyLoss = loss
	if g.flags.Mode == ModeLive && loss.Ticks() >= g.flags.MaxDailyLossKRW.Ticks() {
		g.halted = true
	}
}

func (g *GuardedExecutor) Dispatch(req OrderRequest) (OrderReport, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.flags.Mode == ModeLive && !g.reconciled {
		return OrderReport{}, ErrNotReconciled
	}
	if g.halted && !req.ReduceOnly {
		return OrderReport{}, ErrDailyLossKillSwitch
	}
	if _, exists := g.states[req.ClientOrderID]; exists || (g.wal != nil && g.wal.Has(req.ClientOrderID)) {
		return OrderReport{}, fmt.Errorf("%w: %s", ErrDuplicateOrder, req.ClientOrderID)
	}
	refPrice := req.ExpectedPrice
	if refPrice.IsZero() {
		refPrice = req.LimitPrice
	}
	notional, err := fixed.CalcNotional(refPrice, req.Qty)
	if err != nil {
		return OrderReport{}, err
	}
	if g.flags.MaxOrderKRW.Ticks() > 0 && notional.Ticks() > g.flags.MaxOrderKRW.Ticks() {
		return OrderReport{}, fmt.Errorf("%w: notional=%d cap=%d", ErrOrderNotionalCap, notional.Ticks(), g.flags.MaxOrderKRW.Ticks())
	}
	next, err := Transition(StatePending, EvSubmit)
	if err != nil {
		return OrderReport{}, err
	}
	if g.wal != nil {
		if err := g.wal.Append(WALRecord{
			Kind:          "PRE_SUBMIT",
			ClientOrderID: req.ClientOrderID,
			Symbol:        req.Symbol,
			State:         next,
			QtyTicks:      req.Qty.Ticks(),
			PriceTicks:    refPrice.Ticks(),
		}); err != nil {
			return OrderReport{}, err
		}
	}
	g.states[req.ClientOrderID] = next
	rep, err := g.port.SubmitOrder(req)
	if err != nil {
		return OrderReport{}, err
	}
	g.states[req.ClientOrderID] = rep.State
	if g.wal != nil {
		if err := g.wal.Append(WALRecord{
			Kind:          "REPORT",
			ClientOrderID: req.ClientOrderID,
			Symbol:        req.Symbol,
			State:         rep.State,
			QtyTicks:      rep.FilledQty.Ticks(),
			PriceTicks:    rep.AvgPrice.Ticks(),
			BrokerOrderID: rep.BrokerOrderID,
		}); err != nil {
			return OrderReport{}, err
		}
	}
	if rep.State == StateFilled || rep.State == StatePartiallyFilled {
		actualCost, _ := fixed.CheckedAdd(rep.Fee.Ticks(), rep.Tax.Ticks())
		g.residuals = append(g.residuals, ResidualRecord{
			ClientOrderID:  req.ClientOrderID,
			Symbol:         req.Symbol,
			Side:           uint8(req.Side),
			ExpectedTicks:  req.ExpectedPrice.Ticks(),
			ActualTicks:    rep.AvgPrice.Ticks(),
			PriceDiffTicks: rep.AvgPrice.Ticks() - req.ExpectedPrice.Ticks(),
			ExpectedCost:   req.ExpectedCost.Ticks(),
			ActualCost:     actualCost,
			CostDiffTicks:  actualCost - req.ExpectedCost.Ticks(),
		})
	}
	return rep, nil
}

func (g *GuardedExecutor) Residuals() []ResidualRecord {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]ResidualRecord, len(g.residuals))
	copy(out, g.residuals)
	return out
}
