# `internal/engine`

## Overview
`internal/engine` implements `parangsae`'s bitemporal event-driven simulation and execution loop over [internal/timeline](../timeline/README.md) `Stream` facts. It combines zero-allocation `StreamCursor` ingestion, physical `00:00:00 KST` holdout sealing with concurrency-safe `HoldoutUnlockToken` / `HoldoutSession` capabilities, scoped zero-churn `CausalContext` isolation, intraday bitemporal fill eligibility (`BarOpenMicros(bar) >= submittedAt`), `OrderMarket` and `OrderLimit` (`TIFDay` / `TIFGTC`, `ReduceOnly`) execution with per-bar market statutory KRX tax, per-step double-entry ledger conservation, and 0-tick conservation-backed Symbol Episode `TradePnL` accounting.

## Interface
- Sentinel Errors & Constants:
  - `[engine.go:ErrHoldoutSealed]`, `[engine.go:ErrHoldoutTokenUsed]`, `[engine.go:ErrHoldoutTokenMismatch]`, `[engine.go:ErrInvalidDelay]`, `[engine.go:ErrContextClosed]`.
  - `[engine.go:MaxMissingBarSessions]` (`5`), `[engine.go:MaxGTCSessions]` (`20`).
- Holdout Sealing & Canonical Helpers:
  - `[engine.go:HoldoutUnlockToken]`, `[engine.go:NewHoldoutUnlockToken]`, `[engine.go:HoldoutUnlockToken.OpenSession]` — concurrency-safe (`atomic.Bool`) single-use preregistration token minting a scoped `*HoldoutSession`.
  - `[engine.go:HoldoutSession]`, `[engine.go:HoldoutSession.Close]` — multi-run holdout capability session invalidated atomically on `Close()`.
  - `[engine.go:HoldoutCutoff]` — returns `timeline.NewDecisionTime(d.KSTDayStartMicros())` (`00:00:00 KST`).
  - `[engine.go:BarOpenMicros]` — returns `bar.Date.USMarketOpenMicros()` for `instrument.MarketUS` and `bar.Date.KSTMarketOpenMicros()` otherwise.
  - `[engine.go:CompareOrderRequests]` — canonical deterministic comparator ordering `SideSell` before `SideBuy`, then `Symbol`, `ClientOrderID`, `Type`, `LimitPrice.Ticks()`, `Qty.Ticks()`, and `TIF`.
- Configuration & Result Types:
  - `[engine.go:RunConfig]` — `struct { Mode execution.Mode; InitialCash fixed.Cash; Costs instrument.CostSchedule; IdleCashRateBps fixed.Bps; FillDelayBars int; HoldoutStart timeline.Date; AllowHoldout bool; UnlockToken *HoldoutUnlockToken; HoldoutSession *HoldoutSession; Accounting ledger.LotAccounting }`.
  - `[engine.go:EquityPoint]` — `struct { Date timeline.Date; DecisionTime timeline.DecisionTime; Equity, Cash, PendingCash fixed.Cash }`.
  - `[engine.go:RejectedOrder]` — `struct { DecisionTime timeline.DecisionTime; Date timeline.Date; ClientOrderID, Symbol string; Side ledger.Side; Reason string }`.
  - `[engine.go:TradePnL]` — `struct { EntryDate, ExitDate timeline.Date; Symbol string; NetPnL fixed.Cash; EntryCost fixed.Notional; Closed bool }`.
  - `[engine.go:DecisionRecord]` — `struct { DecisionTime timeline.DecisionTime; Orders []execution.OrderRequest }`.
  - `[engine.go:RunResult]` — `struct { Mode execution.Mode; FinalLedger *ledger.Ledger; EquityCurve []EquityPoint; Fills []ledger.FillEvent; FillDecisionTimes []timeline.DecisionTime; AllFillsVerifiedRaw bool; RejectedOrders []RejectedOrder; Decisions []DecisionRecord; TradePnLs []TradePnL; ConservationErr error; Marks map[string]fixed.Price; VerifiedMarks map[string]bool; ZeroBasisEntitlements map[string]bool }`.
- Scoped Strategy Evaluation & Runner:
  - `[engine.go:CausalContext]` — step-scoped lookahead barrier exposing `[engine.go:CausalContext.DecisionTime]`, `[engine.go:CausalContext.Date]`, `[engine.go:CausalContext.Cash]`, `[engine.go:CausalContext.PendingCash]`, `[engine.go:CausalContext.PositionQty]`, `[engine.go:CausalContext.Position]`, `[engine.go:CausalContext.HeldSymbols]`, `[engine.go:CausalContext.HasPendingOrder]`, `[engine.go:CausalContext.Ledger]`, `[engine.go:CausalContext.StepFacts]`, `[engine.go:CausalContext.Facts]`, `[engine.go:CausalContext.LatestBar]`, and `[engine.go:CausalContext.ActiveDisclosures]`.
  - `[engine.go:Strategy]` — `interface { Name() string; OnDecision(ctx *CausalContext) ([]execution.OrderRequest, error) }`.
  - `[engine.go:Run]` — `func Run(stream *timeline.Stream, strat Strategy, cfg RunConfig) (*RunResult, error)`.

## Invariants
- Physical `00:00:00 KST` holdout boundary & concurrency-safe sessions: when `!cfg.AllowHoldout` and `!cfg.HoldoutStart.IsZero()`, `[engine.go:Run]` filters `effectiveStream = stream.FilterBefore(HoldoutCutoff(cfg.HoldoutStart))`, excluding pre-market `00:00..08:59 KST` holdout disclosures from Dev. When `cfg.AllowHoldout` is `true`, `HoldoutStart` must be non-zero (`ErrHoldoutSealed`), an unclosed `HoldoutSession` (or single-use `UnlockToken` atomically consumed via `CompareAndSwap`) is required (`ErrHoldoutSealed`, `ErrHoldoutTokenMismatch`, `ErrHoldoutTokenUsed`), and `effectiveStream = stream.FilterFrom(HoldoutCutoff(cfg.HoldoutStart))`.
- Scoped `CausalContext` closure: `[engine.go:Run]` closes `CausalContext` via `defer ctx.close()` immediately when `strat.OnDecision` returns, zeroing internal references and panicking with `[engine.go:ErrContextClosed]` on any post-step stashed method call. `HeldSymbols()` is always sorted ascending, `Position()` defensively copies FIFO lots, and `Ledger()` clones lazily on demand.
- Deterministic step sequencing & non-zero `curDate`: each step over `effectiveStream.Cursor()` executes in strict order:
  1. Ingest `cur.NextAt(dt)` facts: update `Marks[sym] = bar.RawClose` and `VerifiedMarks[sym] = true` (clearing `ZeroBasisEntitlements[sym]`) only when `bar.VerifiedRaw && !bar.IsDelisted && !bar.RawClose.IsZero()` (and on KRX tick grid for KRX markets), track `IsDelisted`, and index disclosures via `pit.DisclosureIndex.Add` (aborting on cycle/duplicate).
  2. Derive `curDate` from the maximum explicit bar/corp-action date in the step, else `timeline.DateFromKSTMicros(dt.Micros())`, clamped `>= prevDate` (never zero).
  3. Accrue overnight idle-cash interest (`AccrueIdleCashInterest`) BEFORE settling pending T+1/T+2 receivables (`SettlePending(curDate)`) BEFORE applying corporate actions (`ApplyCorpAction`) and refreshing unlisted entitlement marks (`max(0, uMark - subPrice)` inheriting `VerifiedMarks[underlying]` when `subPrice > 0`; `0` with `ZeroBasisEntitlements[entSym] = true` when `subPrice == 0`).
  4. Process queued orders: reject delisted symbols (`"delisted"`), expire missing-bar orders once `missingBarSessions >= max(MaxMissingBarSessions, cfg.FillDelayBars+4)` (`"expired_missing_bar"`), block retroactive intraday fills whenever `BarOpenMicros(bar) < po.submittedAt.Micros()` without decrementing `barsRemaining`, verify `ReduceOnly` (`SideSell`, `pos > 0`, `Qty <= pos`), evaluate `pit.CheckKRXBarHygiene` (resting `OrderLimit` + `TIFGTC` on halt/limit-lock up to `MaxGTCSessions`), execute `OrderMarket` or `OrderLimit` (KRX tick-grid check, reachability, gap price improvement, limit-clamped slippage, `TIFDay` vs `TIFGTC` TTL), and charge per-bar market sell tax via `cfg.Costs.SellTaxBpsForMarket(bar.Market, bar.Date)`.
  5. Close any active symbol episode whose total shares across `{root} U children[root]` reached `0` (`Closed: true`), canonicalize `OnDecision` output via `[engine.go:CompareOrderRequests]`, validate submissions synchronously (unique non-empty `ClientOrderID`, valid symbol/side/type/limit price/`ReduceOnly`, whole-share KRX `Qty`), and verify `led.VerifyConservation(res.Marks)` on every step.
- Exact 0-tick Symbol Episode conservation: active episodes link child `EntitlementSymbol -> rootSym(act.Symbol)` across `CorpRightsEntitlement` / `CorpRightsExercise`, fold buy outflows (`-(notional+fee+tax)`), sell net proceeds (`+(notional-fee-tax)`), cash dividends, split cash-in-lieu, rights exercise outflows, and delisting proceeds, and emit `Closed: false` open MTM episodes at stream end so `sum(tr.NetPnL) == FinalEquity - InitialCash - FinalLedger.InterestEarned` holds to **0 ticks**.

## Side Effects
- Atomically mutates `HoldoutUnlockToken.consumed` on `OpenSession` (or single-run `AllowHoldout` unlock) and `HoldoutSession.closed` on `Close()`.
- Allocates in-memory `*ledger.Ledger` and `RunResult` values and invokes `Strategy.OnDecision` / `Strategy.Name`; performs zero filesystem, network, process, or environment I/O.

## Verification
- Run: `go test -race ./internal/engine/...`
- Scale benchmark: `go test -bench=BenchmarkEngineRun10YearScale -benchmem ./internal/engine`
