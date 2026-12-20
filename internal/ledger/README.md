# `internal/ledger`

## Overview
`internal/ledger` implements `parangsae`'s float-free, `10^8` fixed-point portfolio accounting engine ([internal/fixed](../fixed/README.md), [internal/timeline](../timeline/README.md)). It tracks settled cash, deferred sell-settlement receivables (`T+N`), FIFO or average-cost tax lots, idle-cash interest, corporate actions (cash dividends, splits/reverse splits with cash-in-lieu, rights entitlements, and delistings), and enforces exact 0-tick double-entry conservation via `math/big.Int` on every state transition.

## Interface
- Enums & Constants:
  - `[ledger.go:Side]` — `uint8` trade direction with `[ledger.go:SideBuy]` (`1`) and `[ledger.go:SideSell]` (`2`).
  - `[ledger.go:LotAccounting]` — `uint8` cost-basis mode with `[ledger.go:AccountingFIFO]` (`1`) and `[ledger.go:AccountingAvgCost]` (`2`).
  - `[ledger.go:CorpActionKind]` — `uint8` corporate action type with `[ledger.go:CorpSplit]` (`1`), `[ledger.go:CorpCashDividend]` (`2`), `[ledger.go:CorpRightsEntitlement]` (`3`), and `[ledger.go:CorpDelist]` (`4`).
- Sentinel Errors:
  - `[ledger.go:ErrZeroPrice]`, `[ledger.go:ErrZeroQty]` — fill validation errors for zero price or zero quantity.
  - `[ledger.go:ErrInsufficientCash]`, `[ledger.go:ErrInsufficientShares]` — cash-account buying power and spot-position selling guards.
  - `[ledger.go:ErrConservationDrift]` — returned by `VerifyConservation` on missing mark prices or any non-zero tick imbalance.
  - `[ledger.go:ErrInvalidAction]` — returned on malformed or unknown `CorpAction` parameters.
- Accounting Records & Ledger State:
  - `[ledger.go:TaxLot]` — `struct { Qty fixed.Qty; CostPrice fixed.Price; AcquiredDate timeline.Date }`.
  - `[ledger.go:Position]` — `struct { Symbol string; Qty fixed.Qty; Lots []TaxLot; CostBasisTicks int64 }`.
  - `[ledger.go:PendingSettlement]` — `struct { SettleDate timeline.Date; Amount fixed.Cash; Tag string }`.
  - `[ledger.go:FillEvent]` — `struct { Date, SettleDate timeline.Date; Symbol string; Side Side; Qty fixed.Qty; Price fixed.Price; Fee, Tax fixed.Notional }`.
  - `[ledger.go:CorpAction]` — `struct { Date timeline.Date; Symbol string; Kind CorpActionKind; Num, Den int64; CashPerShare fixed.Price; EntitlementSymbol string; EntitlementPrice fixed.Price }`.
  - `[ledger.go:Ledger]` — `struct { InitialCash, Cash fixed.Cash; Pending []PendingSettlement; Positions map[string]*Position; RealizedPnL, FeesPaid, TaxesPaid, InterestEarned, DividendsEarned, FinancingPaid fixed.Cash; Accounting LotAccounting }`.
- Constructors & Operations:
  - `[ledger.go:New]` — initializes a `*Ledger` with `InitialCash = Cash = initialCash`, empty `Positions`, and `Accounting` (defaulting `0` to `AccountingFIFO`).
  - `[ledger.go:Ledger.Clone]` — deep-copies `Ledger`, `Pending`, `Positions`, and per-position `Lots`.
  - `[ledger.go:Ledger.PendingCash]` — returns checked sum of all unsettled `Pending` amounts.
  - `[ledger.go:Ledger.SettlePending]` — moves all `PendingSettlement` entries with `!SettleDate.After(date)` into settled `Cash`.
  - `[ledger.go:Ledger.AccrueIdleCashInterest]` — accrues floored `ACT/365` simple interest on positive settled `Cash` into `Cash` and `InterestEarned`.
  - `[ledger.go:Ledger.ApplyFill]` — executes a spot buy or sell `FillEvent`, updating `Cash`/`Pending`, `Positions`/`Lots`, `RealizedPnL`, `FeesPaid`, and `TaxesPaid`.
  - `[ledger.go:Ledger.ApplyCorpAction]` — applies a `CorpAction` (`CorpCashDividend`, `CorpSplit`, `CorpRightsEntitlement`, `CorpDelist`) to held positions.
  - `[ledger.go:Ledger.Equity]` — computes `Cash + PendingCash + sum(mark * Qty)` in deterministic sorted symbol order.
  - `[ledger.go:Ledger.VerifyConservation]` — verifies exact 0-tick `math/big.Int` balance-sheet conservation against income/expense accumulators.

## Invariants
- Exact 0-tick `math/big.Int` conservation: `[ledger.go:Ledger.VerifyConservation]` asserts `Cash + sum(Pending.Amount) + sum(CalcNotional(mark, pos.Qty)) == InitialCash + RealizedPnL + sum(CalcNotional(mark, pos.Qty) - pos.CostBasisTicks) + InterestEarned + DividendsEarned - FeesPaid - TaxesPaid - FinancingPaid` with arbitrary-precision `math/big.Int` sums, returning wrapped `[ledger.go:ErrConservationDrift]` on any missing mark or `>= 1`-tick discrepancy.
- Atomic snapshot-and-rollback transitions: `[ledger.go:Ledger.SettlePending]`, `[ledger.go:Ledger.ApplyFill]`, and `[ledger.go:Ledger.ApplyCorpAction]` snapshot state via `[ledger.go:Ledger.Clone]` prior to mutation and restore all fields on any arithmetic or validation error; `[ledger.go:Ledger.AccrueIdleCashInterest]` validates all checked additions before mutating `Cash` and `InterestEarned`.
- Spot cash-account & no-shorting constraints: `[ledger.go:Ledger.ApplyFill]` rejects `Price.IsZero()` (`[ledger.go:ErrZeroPrice]`) and `Qty.IsZero()` (`[ledger.go:ErrZeroQty]`), requires settled `Cash >= notional + Fee + Tax` on `SideBuy` (`[ledger.go:ErrInsufficientCash]`, unsettled `Pending` cannot fund buys), and requires `pos.Qty >= ev.Qty` on `SideSell` (`[ledger.go:ErrInsufficientShares]`).
- Deferred sell settlement & zero-dust full close: when `SettleDate.After(Date)`, sell net proceeds (`notional - Fee - Tax`) enter `Pending` until `[ledger.go:Ledger.SettlePending]` reaches `date >= SettleDate`. Closing a position (`remQtyTicks == 0`) removes 100% of remaining `CostBasisTicks` into `RealizedPnL` calculation (eliminating truncation dust) and deletes the symbol from `Positions`.
- Whole-share corporate action semantics: `[ledger.go:Ledger.ApplyCorpAction]` is a no-op if the target symbol has no positive position; `CorpSplit` (`Num > 0, Den > 0`) truncates post-split holdings to whole shares (`fixed.Scale` multiples), settles fractional ticks via floored cash-in-lieu (`CashPerShare * fracQty`) and proportional cost-basis `RealizedPnL`, and collapses remaining lots into a single truncated-average-cost `TaxLot` (or deletes the position if whole shares drop to `0`); `CorpRightsEntitlement` grants whole shares of `EntitlementSymbol` at zero cost basis; `CorpCashDividend` requires `CashPerShare > 0` and floors payout into `Cash` and `DividendsEarned`; `CorpDelist` liquidates the position at floored `CashPerShare * Qty` into `Cash` and `RealizedPnL`.

## Side Effects
- Mutates in-memory `*Ledger` state (`Cash`, `Pending`, `Positions`, `RealizedPnL`, `FeesPaid`, `TaxesPaid`, `InterestEarned`, `DividendsEarned`) inside `[ledger.go:Ledger.SettlePending]`, `[ledger.go:Ledger.AccrueIdleCashInterest]`, `[ledger.go:Ledger.ApplyFill]`, and `[ledger.go:Ledger.ApplyCorpAction]`. Performs zero filesystem, network, environment, lock, or global state operations.

## Verification
- Run: `go test -race ./internal/ledger/...`
