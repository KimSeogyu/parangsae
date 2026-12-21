# `internal/engine`

## Overview
`internal/engine` implements `parangsae`'s bitemporal event-driven simulation and execution loop over [internal/timeline](../timeline/README.md) `Stream` facts. It combines zero-allocation `StreamCursor` ingestion, market-aware physical holdout sealing with unexported/minted `HoldoutUnlockToken` / `HoldoutSession` capabilities (`RunConfig.AuthorizeHoldout`), scoped zero-churn `CausalContext` isolation, strict opening-auction fill eligibility (`BarOpenMicros(bar) > submittedAt`), `OrderMarket` and `OrderLimit` (`TIFDay` / `TIFGTC`, `ReduceOnly`) execution with statutory settlement-date (`T+2` KRX) sell transaction tax, per-step double-entry ledger conservation, split/halt/unverified/delisted `VerifiedMarks` invalidation, and multi-hop 0-tick conservation-backed Symbol Episode `TradePnL` accounting.

## Interface
- Sentinel Errors & Constants:
  - `[engine.go:ErrHoldoutSealed]`, `[engine.go:ErrHoldoutTokenUsed]`, `[engine.go:ErrHoldoutTokenMismatch]`, `[engine.go:ErrInvalidDelay]`, `[engine.go:ErrContextClosed]`.
  - `[engine.go:MaxMissingBarSessions]` (`5`), `[engine.go:MaxGTCSessions]` (`20`).
- Holdout Sealing, Boundary Filtering & Canonical Helpers:
  - `[engine.go:HoldoutUnlockToken]`, `[engine.go:NewHoldoutUnlockToken]`, `[engine.go:HoldoutUnlockToken.OpenSession]` — sealed (all fields unexported, `minted: true` exclusively from `NewHoldoutUnlockToken`) concurrency-safe (`atomic.Bool`) single-use preregistration token minting a scoped `*HoldoutSession`.
  - `[engine.go:HoldoutSession]`, `[engine.go:HoldoutSession.Close]` — sealed (`minted: true` exclusively from `OpenSession`) multi-run holdout capability session invalidated atomically on `Close()`.
  - `[engine.go:HoldoutCutoff]` — returns `timeline.NewDecisionTime(d.KSTDayStartMicros())` (`00:00:00 KST`).
  - `[engine.go:BarOpenMicros]` — returns `bar.Date.USMarketOpenMicros()` for `instrument.MarketUS` and `bar.Date.KSTMarketOpenMicros()` otherwise.
  - `[engine.go:FactPayloadDateAndMarket]`, `[engine.go:FactHoldoutCutoffMicros]`, `[engine.go:IsDevFact]`, `[engine.go:IsValidHoldoutFact]`, `[engine.go:FilterDevStream]`, `[engine.go:FilterHoldoutStream]` — market- and payload-date-aware Dev/Holdout fact boundary validators and stream filters (`USMarketOpenMicros` for `MarketUS`, `HoldoutCutoff` for non-US).
  - `[engine.go:CompareOrderRequests]` — canonical deterministic comparator ordering `SideSell` before `SideBuy`, then `Symbol`, `ClientOrderID`, `Type`, `LimitPrice.Ticks()`, `Qty.Ticks()`, and `TIF`.
- Configuration & Result Types:
  - `[engine.go:RunConfig]` — `struct { Mode execution.Mode; InitialCash fixed.Cash; Costs instrument.CostSchedule; IdleCashRateBps fixed.Bps; FillDelayBars int; HoldoutStart timeline.Date; StopAfterDecision timeline.DecisionTime; Accounting ledger.LotAccounting }` with unexported `allowHoldout` / `holdoutSession` controlled via `[engine.go:RunConfig.AuthorizeHoldout]`, `[engine.go:RunConfig.SealHoldout]`, and `[engine.go:RunConfig.HoldoutAuthorized]`.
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
- Sealed holdout capabilities & market-aware boundary filtering: `HoldoutUnlockToken`, `HoldoutSession`, and `RunConfig` carry zero exported holdout fields, preventing JSON/reflection/composite-literal forgery. When holdout is not authorized and `!cfg.HoldoutStart.IsZero()`, `[engine.go:Run]` filters via `FilterDevStream(stream, cfg.HoldoutStart)` (retaining `MarketUS` bars with `Date < HoldoutStart` while excluding pre-market `00:00..08:59 KST` holdout disclosures and any `Date >= HoldoutStart` facts). When authorized via `RunConfig.AuthorizeHoldout(sess)`, `Run` requires non-zero `HoldoutStart` and a minted, unclosed `*HoldoutSession` (`ErrHoldoutSealed`, `ErrHoldoutTokenUsed`) and filters via `FilterHoldoutStream(stream, cfg.HoldoutStart)`. When `cfg.StopAfterDecision.Micros() > 0`, the step loop halts immediately once `dt > cfg.StopAfterDecision`.
- Scoped `CausalContext` closure: `[engine.go:Run]` closes `CausalContext` via `defer ctx.close()` immediately when `strat.OnDecision` returns, zeroing internal references and panicking with `[engine.go:ErrContextClosed]` on any post-step stashed method call.
- Deterministic step sequencing, mixed `MarketUS`/KST dates & mark invalidation: each step over `effectiveStream.Cursor()` executes in strict order:
  1. Ingest `cur.NextAt(dt)` facts (`stepBars`, `stepActions`, `pit.DisclosureIndex.Add`).
  2. Derive `ctxDate` (`explicitDate` when non-zero so `MarketUS` bars always expose their exact session date in `ctx.Date()`, else `DateFromKSTMicros(dt.Micros())`) and monotonic `acctDate` (advancing to KST day `D` on disclosure-only steps only once `dt.Micros() >= D.KSTMarketOpenMicros()`, preventing premature `01:00 KST` settlement while the prior UTC/NYSE day is still open).
  3. Accrue overnight idle-cash interest (`AccrueIdleCashInterest`) on `acctDate` advances BEFORE settling pending receivables (`SettlePending(acctDate)`) BEFORE applying corporate actions (`ApplyCorpAction`). On `CorpSplit` (`Num != Den`), `VerifiedMarks[sym]` is immediately deleted and pre-split `Marks[sym]` is scaled by `Den/Num` via `fixed.MulDivTrunc`; on `CorpRightsExercise` into a newly listed or not-yet-marked target `act.Symbol`, `Marks[act.Symbol]` is provisionally seeded from `act.CashPerShare` (or average position cost basis) with `VerifiedMarks[act.Symbol]` left unset (`false`) until a verified `FactBar` arrives; on `CorpDelist`, `Marks[sym]` and `VerifiedMarks[sym]` are deleted.
  4. Apply `stepBars` close marks: set `Marks[sym] = bar.RawClose` and `VerifiedMarks[sym] = true` only when `!delistedSyms[sym] && bar.VerifiedRaw && !bar.IsDelisted && !bar.IsHalted && bar.RawClose.Ticks() > 0` (and KRX tick-grid aligned for KRX markets); otherwise delete `VerifiedMarks[sym]` immediately. Refresh unlisted entitlement marks from underlying marks.
  5. Process queued orders: reject delisted symbols, expire missing-bar orders, block same-open/retroactive fills whenever `BarOpenMicros(bar) <= po.submittedAt.Micros()` (so exact `09:00:00 KST` submissions execute at the next session's open), enforce `ReduceOnly` and `pit.CheckKRXBarHygiene`, compute statutory settlement date (`AddKRXTradingDays(bar.Date, 2)` for KRX, `AddNYSETradingDays(bar.Date, 1)` for `MarketUS`) BEFORE evaluating `cfg.Costs.SellTaxBpsForMarket(bar.Market, settleDate)`, and apply fills.
  6. Close flat active episode trees (`episodeTotalQtyTicks == 0`), invoke `OnDecision`, canonicalize/validate new orders, verify `led.VerifyConservation(res.Marks)`, and append `EquityPoint`.
- Multi-hop 0-tick Symbol Episode conservation: `reparentEpisodeTree` merges connected symbol trees and active episodes across arbitrary multi-hop `CorpRightsEntitlement` and `CorpRightsExercise` chains (including pre-purchased rights and cross-symbol exercises) so `sum(tr.NetPnL) == FinalEquity - InitialCash - FinalLedger.InterestEarned` holds to **0 ticks**.

## Side Effects
- Atomically mutates `HoldoutUnlockToken.consumed` on `OpenSession` and `HoldoutSession.closed` on `Close()`.
- Allocates in-memory `*ledger.Ledger` and `RunResult` values and invokes `Strategy.OnDecision` / `Strategy.Name`; performs zero filesystem, network, process, or environment I/O.

## Verification
- Run: `go test -race ./internal/engine/...`
- Scale benchmark: `go test -bench=BenchmarkEngineRun10YearScale -benchmem ./internal/engine`
