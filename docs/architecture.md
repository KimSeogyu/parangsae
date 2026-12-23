# Architecture

`parangsae` is structured as a modular monolith with machine-checked dependency DAGs, capability boundaries, sealed bitemporal lookahead barriers, and `10^8` integer fixed-point accounting.

## 1. Bitemporal Kernel & Sealed `Causal[T]`

Every market bar, trade tick, L1 quote, L2 order-book update, corporate action, fundamental metric, macro series, and corporate disclosure flows through `timeline.Fact`:

```text
Fact{
  TS: Timestamps{
    Event:     EventTs     (when it happened in market/real-world time)
    Available: AvailableTs (when a causal observer could first know it)
    Received:  ReceivedTs  (when the local system recorded it)
  },
  Seq:     uint64,
  Symbol:  string,
  Kind:    FactKind,
  Payload: any,
}
```

- **Causal Ordering & Validation**: `timeline.NewStream` enforces `EventTs > 0`, `AvailableTs >= EventTs`, and `ReceivedTs >= AvailableTs`, sorting facts deterministically by `(AvailableTs, EventTs, Seq)`.
- **Sealed Lookahead Barrier (`Causal[T]`)**: `internal/timeline.Causal[T]` holds unexported fields and can only be constructed inside `internal/timeline` (verified by `internal/archcheck` `causal_sealed` AST + `go/types` rules). `StreamCursor.NextAt(decisionTime)` refuses to release any fact with `AvailableTs > decisionTime`.
- **Deep Cloning on Access**: Slice-bearing payloads such as `OrderBookL2` (`Bids`, `Asks`) implement `timeline.Cloner` so neither `Causal[T].Value()` nor `Context.OrderBook()` can alias engine state.
- **Holdout Sealing**: Development runs physically filter out observations on or after `HoldoutStart` (`engine.FilterDevStream`). Unlocking holdout observations requires an unconsumed `HoldoutSession` / `HoldoutUnlockToken` owned solely by modules holding the `holdout_read` capability (`internal/court`, `internal/engine`).

## 2. `10^8` Fixed-Point Money Path & `math/big.Int` Conservation

Core trading packages (`fixed`, `timeline`, `instrument`, `data`, `engine`, `broker`, `cmd`, and all money-path `internal/*` packages) are verified by `internal/archcheck` `no_float` to contain **zero** `float32`, `float64`, `complex*`, or `unsafe` references.

- **Exact Integer Ticks**: Prices, quantities, notionals, ratios, and cash balances are represented as signed/unsigned `int64` ticks scaled by `10^8` (`fixed.Scale = 100_000_000`). Multiplication and scaling (`MulDivFloor`, `MulDivCeil`, `MulDivTrunc`, `CalcNotional`) use 128-bit intermediate arithmetic via `math/bits` and are continuously fuzzed against a `math/big.Rat` oracle (`FuzzMulDivMatchesBigRat`).
- **0-Tick Double-Entry Conservation (`VerifyConservation`)**: On every simulation step, `ConservationCheck.Verify` proves in arbitrary-precision `math/big.Int` that:

  $$\text{Cash} + \text{Pending} + \text{LongMV} - \text{ShortMV} = \text{InitialCash} + \text{RealizedPnL} + \text{UnrealizedPnL} + \text{Interest} + \text{Dividends} - \text{Fees} - \text{Taxes} - \text{BorrowFees} - \text{DivComp}$$

  to **0 ticks** (`410 ns/op`, `0 allocs/op`). Any fill or corporate-action error restores the ledger atomically via `Ledger.Clone()` / `restoreFrom()`.

## 3. L1/L2 Order Book & Liquidity Policies

- **Bar Matching & `LiquidityPolicy`**:
  - `LiquidityVolumeCap` (default for `MarketKRXKOSPI`, `MarketKRXKOSDAQ`, `MarketUS`): Caps cumulative per-bar fills at `MaxParticipationBps` of printed `bar.Volume`.
  - `LiquidityETFLP` (default for `MarketKRXETF`): Models continuous quotes from authorized KRX ETF Liquidity Providers so fills are not truncated by printed daily exchange volume while preserving KRX bar hygiene, tick-grid validation, price limits, and cash/position bounds.
- **L1/L2 Book-Walking Matcher (`internal/engine/matcher_l2.go`)**:
  - Maintains per-symbol sorted `OrderBookL2` state (`Bids` descending, `Asks` ascending) with strict monotonic `Sequence` validation (rejecting stale deltas or out-of-order snapshots).
  - Supports `OrderMarket` and `OrderLimit` with `TIFIOC`, `TIFFOK`, `TIFDay`, `TIFGTC` on both `OrderBookL2` and 1-level `QuoteL1` books.
  - Walks opposing levels in price-time priority, tracks intra-step consumed depth so concurrent orders in `sortOrdersCanonical` order never double-spend resting liquidity, enforces `TIFFOK` all-or-nothing depth pre-checks, and cancels unmatched `TIFIOC` remainders cleanly.

## 4. Multi-Currency & Perpetual Futures Ledger

`internal/ledger` supports multi-currency accounts (`KRW`, `USD`, `USDT`) and perpetual/dated futures contracts (`ContractSpec`, `DerivPosition`):

- **Per-Currency Isolation**: `DepositCurrency`, `ConvertFX`, `SettlePendingCurrency`, and per-currency attribution maps (`InitialByCurrency`, `FXFlowByCurrency`, `RealizedByCurrency`, `FeesByCurrency`, `TaxesByCurrency`, `FundingByCurrency`) keep single-currency paths allocation-free when `ForeignCash == nil`.
- **Derivatives Lifecycle**: Initial margin locking (`InitialMarginBps`), weighted-average entry updates, exact realized PnL with contract multipliers, periodic funding settlement (`ApplyFunding`), maintenance margin evaluation (`MarginStatus`), and mark-price liquidation (`Liquidate`) when equity drops below `MaintenanceMarginBps`.
- **Cross-Currency Conservation (`VerifyMultiConservation`)**:
  1. Verifies the 0-tick `math/big.Int` conservation identity independently for each active currency (invariant to FX mark moves).
  2. Verifies the `math/big.Rat` FX-weighted total identity across all active currencies to 0 ticks.

## 5. Formal Verification (TLA+ / TLC) & Architecture Policy

Every PR and release runs TLC model checking (`./scripts/verify.sh tla`) alongside `internal/archcheck`:

| Specification | Scope & Key Invariants |
| --- | --- |
| [`spec/arch/ArchitecturePolicy.tla`](../spec/arch/ArchitecturePolicy.tla) | Single normative source for `Modules`, acyclic `AllowedDependencies` (`IsAcyclic`), `FloatAllowed`, `AllowedEffects` (zero `"process"`, `"env"` exclusively on `internal/secrets`), and `AllowedCapabilityCallers` (`holdout_read`, `live_order_submit`). Parsed statically by `internal/archcheck` and checked by TLC. |
| [`specs/tla/execution/OrderLifecycle.tla`](../specs/tla/execution/OrderLifecycle.tla) | 9-state x 13-event (117-cell) WAL-backed order lifecycle (`transitions.json`), 1-intent safety+liveness, and `NotFoundAuthorityBound` recovery for `Unknown` orders (`heavy-tlc` adds 2-intent symmetry-reduced safety). |
| [`specs/tla/ledger/MultiCurrencyPerp.tla`](../specs/tla/ledger/MultiCurrencyPerp.tla) | Verifies `TypeOK`, `ConservationHolds`, `LiquidationTriggersBelowMaintenance`, and `NoNewExposureBelowMaintenance` across FX conversions, margin locking, funding, bounded price moves, and bankruptcy insurance absorb. |
| [`specs/tla/ManifestWrite.tla`](../specs/tla/ManifestWrite.tla) | Verifies `TypeOK`, `ConflictKeepsStored`, and `StoredStable` for atomic manifest persistence. |
| [`specs/tla/signals/SignalAggregation.tla`](../specs/tla/signals/SignalAggregation.tla) | Hierarchical 200-signal causal aggregation checked in `heavy-tlc`. |
