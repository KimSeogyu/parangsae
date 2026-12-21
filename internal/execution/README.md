# execution

## Overview

Package `execution` (`parangsae/internal/execution`) implements the deterministic order lifecycle state machine, flag-gated live dispatch controls, JSONL write-ahead log (`WAL`) idempotency, broker account reconciliation, daily-loss kill-switch gating, and expected-vs-actual fill residual tracking using integer fixed-point types (`parangsae/internal/fixed`).

## Interface

- `type Mode uint8` and constants `ModeBacktest`, `ModePaper`, `ModeLive`, plus `(m Mode) String() string` `[execution.go:Mode]` `[execution.go:ModeBacktest]` `[execution.go:ModePaper]` `[execution.go:ModeLive]` `[execution.go:Mode.String]`
- `type OrderType uint8` and constants `OrderMarket`, `OrderLimit` `[execution.go:OrderType]` `[execution.go:OrderMarket]` `[execution.go:OrderLimit]`
- `type TimeInForce uint8` and constants `TIFDay`, `TIFGTC` `[execution.go:TimeInForce]` `[execution.go:TIFDay]` `[execution.go:TIFGTC]`
- `type OrderState uint8`, constants `StatePending`, `StateSubmitted`, `StateAcked`, `StatePartiallyFilled`, `StateFilled`, `StateCancelRequested`, `StateCanceled`, `StateRejected`, `StateExpired`, and `(s OrderState) IsTerminal() bool` `[execution.go:OrderState]` `[execution.go:OrderState.IsTerminal]`
- `type LifecycleEvent uint8` and constants `EvSubmit`, `EvAck`, `EvPartialFill`, `EvFill`, `EvCancelReq`, `EvCancelAck`, `EvReject`, `EvExpire` `[execution.go:LifecycleEvent]`
- Sentinel errors: `ErrInvalidTransition`, `ErrLiveDisabled`, `ErrUnsafeLiveFlags`, `ErrNotReconciled`, `ErrReconcileMismatch`, `ErrDuplicateOrder`, `ErrOrderNotionalCap`, `ErrDailyLossKillSwitch` `[execution.go:ErrInvalidTransition]` `[execution.go:ErrLiveDisabled]` `[execution.go:ErrUnsafeLiveFlags]` `[execution.go:ErrNotReconciled]` `[execution.go:ErrReconcileMismatch]` `[execution.go:ErrDuplicateOrder]` `[execution.go:ErrOrderNotionalCap]` `[execution.go:ErrDailyLossKillSwitch]`
- `func Transition(cur OrderState, ev LifecycleEvent) (OrderState, error)` `[execution.go:Transition]`
- `type LiveSafetyFlags struct { Mode Mode; ConfirmLive bool; MaxOrderKRW fixed.Notional; MaxDailyLossKRW fixed.Notional; ProvenReceiptSHA256 string; AllowUnverified bool }` and `(f LiveSafetyFlags) Validate() error` `[execution.go:LiveSafetyFlags]` `[execution.go:LiveSafetyFlags.Validate]`
- `type OrderRequest struct { ClientOrderID string; Symbol string; Market instrument.Market; Side ledger.Side; Type OrderType; TIF TimeInForce; Qty fixed.Qty; LimitPrice fixed.Price; ExpectedPrice fixed.Price; ExpectedCost fixed.Notional; DecisionTime timeline.DecisionTime; Date timeline.Date; ReduceOnly bool }` `[execution.go:OrderRequest]`
- `type OrderReport struct { ClientOrderID string; BrokerOrderID string; State OrderState; FilledQty fixed.Qty; AvgPrice fixed.Price; Fee fixed.Notional; Tax fixed.Notional; RejectReason string; Timestamp timeline.UtcMicros }` `[execution.go:OrderReport]`
- `type AccountState struct { Cash fixed.Cash; Positions map[string]fixed.Qty; OpenOrderIDs []string }` `[execution.go:AccountState]`
- `type ResidualRecord struct { ClientOrderID string; Symbol string; Side uint8; ExpectedTicks int64; ActualTicks int64; PriceDiffTicks int64; ExpectedCost int64; ActualCost int64; CostDiffTicks int64 }` `[execution.go:ResidualRecord]`
- `type ExecutionPort interface { Mode() Mode; SubmitOrder(req OrderRequest) (OrderReport, error); CancelOrder(clientOrderID string) error; FetchAccountState() (AccountState, error) }` `[execution.go:ExecutionPort]`
- `type WALRecord struct { Kind string; ClientOrderID string; Symbol string; State OrderState; QtyTicks int64; PriceTicks int64; BrokerOrderID string }` `[execution.go:WALRecord]`
- `type WAL struct`, `func OpenWAL(path string) (*WAL, error)`, `func (w *WAL) Has(clientOrderID string) bool`, and `func (w *WAL) Append(rec WALRecord) error` `[execution.go:WAL]` `[execution.go:OpenWAL]` `[execution.go:WAL.Has]` `[execution.go:WAL.Append]`
- `type GuardedExecutor struct`, `func NewGuardedExecutor(port ExecutionPort, flags LiveSafetyFlags, wal *WAL) (*GuardedExecutor, error)`, `func (g *GuardedExecutor) Reconcile(local *ledger.Ledger, cashToleranceTicks int64) error`, `func (g *GuardedExecutor) RecordDailyLoss(loss fixed.Cash)`, `func (g *GuardedExecutor) Dispatch(req OrderRequest) (OrderReport, error)`, and `func (g *GuardedExecutor) Residuals() []ResidualRecord` `[execution.go:GuardedExecutor]` `[execution.go:NewGuardedExecutor]` `[execution.go:GuardedExecutor.Reconcile]` `[execution.go:GuardedExecutor.RecordDailyLoss]` `[execution.go:GuardedExecutor.Dispatch]` `[execution.go:GuardedExecutor.Residuals]`

## Invariants

- All enum domains (`Mode`, `OrderType`, `TimeInForce`, `OrderState`, `LifecycleEvent`) reserve `0` as unset/invalid (`iota + 1`); `Mode.String()` returns `"unknown"` for unenumerated values `[execution.go:Mode]` `[execution.go:Mode.String]` `[execution.go:OrderType]` `[execution.go:TimeInForce]` `[execution.go:OrderState]` `[execution.go:LifecycleEvent]`.
- Terminal order states are strictly `StateFilled`, `StateCanceled`, `StateRejected`, and `StateExpired`; `Transition` rejects all transitions out of terminal states and any unlisted `(OrderState, LifecycleEvent)` pair with `(cur, ErrInvalidTransition)` `[execution.go:OrderState.IsTerminal]` `[execution.go:Transition]`.
- `LiveSafetyFlags.Validate` hard-locks `ModeLive` fail-closed by returning `ErrLiveDisabled` (pending `OrderLifecycle` and KIS execution parity), rejects unset/unknown modes outside `ModeBacktest` and `ModePaper` with wrapped `ErrUnsafeLiveFlags`, and accepts `ModeBacktest` and `ModePaper` `[execution.go:LiveSafetyFlags.Validate]`.
- `OpenWAL` treats `path == ""` as an in-memory-only WAL and `os.ErrNotExist` as an empty WAL, skips empty lines, fails fast on malformed JSONL records or scanner errors, and updates `w.seen[ClientOrderID]` in `WAL.Append` only after `f.Write`, `f.Sync`, and `f.Close` all succeed `[execution.go:OpenWAL]` `[execution.go:WAL.Append]`.
- `NewGuardedExecutor` requires `flags.Validate() == nil` and `port.Mode() == flags.Mode`, initializing `reconciled = (flags.Mode != ModeLive)` so `ModeLive` starts unreconciled while `ModeBacktest` and `ModePaper` start pre-reconciled `[execution.go:NewGuardedExecutor]`.
- `GuardedExecutor.Reconcile` requires `|local.Cash.Ticks() - remote.Cash.Ticks()| <= cashToleranceTicks`, exact tick equality for every symbol in `local.Positions`, and zero unexpected non-zero positions in `remote.Positions`; any divergence latches `g.halted = true` and returns wrapped `ErrReconcileMismatch`, while full agreement sets `g.reconciled = true` and `g.halted = false` `[execution.go:GuardedExecutor.Reconcile]`.
- `GuardedExecutor.RecordDailyLoss` latches `g.halted = true` in `ModeLive` whenever `loss.Ticks() >= flags.MaxDailyLossKRW.Ticks()` (subsequent lower loss updates do not clear `g.halted`) `[execution.go:GuardedExecutor.RecordDailyLoss]`.
- `GuardedExecutor.Dispatch` enforces pre-submit gates in order: live reconciliation (`ErrNotReconciled`), kill-switch halt unless `req.ReduceOnly` (`ErrDailyLossKillSwitch`), client order ID uniqueness across `g.states` and `g.wal` (`ErrDuplicateOrder`), checked notional calculation via `fixed.CalcNotional` using `ExpectedPrice` (or `LimitPrice` when `ExpectedPrice.IsZero()`), and per-order cap `MaxOrderKRW` (`ErrOrderNotionalCap`) `[execution.go:GuardedExecutor.Dispatch]`.
- `GuardedExecutor.Dispatch` persists a `"PRE_SUBMIT"` `WALRecord` and sets `g.states[req.ClientOrderID] = StateSubmitted` strictly before calling `g.port.SubmitOrder(req)`, then records `rep.State`, appends a `"REPORT"` `WALRecord`, and appends a `ResidualRecord` when `rep.State` is `StateFilled` or `StatePartiallyFilled` `[execution.go:GuardedExecutor.Dispatch]`.
- `GuardedExecutor.Residuals` returns a defensive slice copy under mutex protection `[execution.go:GuardedExecutor.Residuals]`.

## Side Effects

- Creates parent directories (`0o755`) via `os.MkdirAll` and reads existing JSONL WAL records via `os.Open` when `path != ""` `[execution.go:OpenWAL]`.
- Acquires `sync.Mutex` (`w.mu`) and, when `w.path != ""`, opens/creates the WAL file (`os.O_CREATE|os.O_APPEND|os.O_WRONLY`, mode `0o600`), appends a newline-terminated JSON record, flushes with `f.Sync()`, closes the file, and mutates `w.seen` `[execution.go:WAL.Has]` `[execution.go:WAL.Append]`.
- Serializes `Reconcile`, `RecordDailyLoss`, `Dispatch`, and `Residuals` with `sync.Mutex` (`g.mu`), mutates internal executor state (`reconciled`, `halted`, `dailyLoss`, `states`, `residuals`), and invokes external `ExecutionPort` operations (`port.Mode()`, `port.FetchAccountState()`, `port.SubmitOrder(req)`) `[execution.go:NewGuardedExecutor]` `[execution.go:GuardedExecutor.Reconcile]` `[execution.go:GuardedExecutor.RecordDailyLoss]` `[execution.go:GuardedExecutor.Dispatch]` `[execution.go:GuardedExecutor.Residuals]`.

## Verification

- Run: `go test -race ./internal/execution/...`
