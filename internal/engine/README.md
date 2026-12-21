# engine

## Overview

Package `engine` (`parangsae/internal/engine`) implements the bitemporal event-driven simulation and execution loop over `timeline.Stream` facts. It enforces physical holdout sealing with single-use preregistration unlock tokens, causal lookahead isolation via `CausalContext`, minimum `>= 1` bar fill delay, KRX bar hygiene filtering, integer fixed-point slippage/fee/tax/settlement accounting (`parangsae/internal/fixed`, `parangsae/internal/ledger`), causal intrinsic/carrying marks for unlisted rights entitlements, and per-step accounting conservation checks.

## Interface

- Sentinel errors: `ErrHoldoutSealed`, `ErrHoldoutTokenUsed`, `ErrInvalidDelay` `[engine.go:ErrHoldoutSealed]` `[engine.go:ErrHoldoutTokenUsed]` `[engine.go:ErrInvalidDelay]`
- `type HoldoutUnlockToken struct { PreregSHA256 string; HypothesisID string }` and `func NewHoldoutUnlockToken(preregSHA256, hypothesisID string) (*HoldoutUnlockToken, error)` `[engine.go:HoldoutUnlockToken]` `[engine.go:NewHoldoutUnlockToken]`
- `type RunConfig struct { Mode execution.Mode; InitialCash fixed.Cash; Costs instrument.CostSchedule; IdleCashRateBps fixed.Bps; FillDelayBars int; HoldoutStart timeline.Date; AllowHoldout bool; UnlockToken *HoldoutUnlockToken; Accounting ledger.LotAccounting }` `[engine.go:RunConfig]`
- `type EquityPoint struct { Date timeline.Date; DecisionTime timeline.DecisionTime; Equity fixed.Cash; Cash fixed.Cash; PendingCash fixed.Cash }` `[engine.go:EquityPoint]`
- `type RejectedOrder struct { Date timeline.Date; Symbol string; Side ledger.Side; Reason string }` `[engine.go:RejectedOrder]`
- `type TradePnL struct { EntryDate timeline.Date; ExitDate timeline.Date; Symbol string; NetPnL fixed.Cash; EntryCost fixed.Notional }` `[engine.go:TradePnL]`
- `type DecisionRecord struct { DecisionTime timeline.DecisionTime; Orders []execution.OrderRequest }` `[engine.go:DecisionRecord]`
- `type RunResult struct { Mode execution.Mode; FinalLedger *ledger.Ledger; EquityCurve []EquityPoint; Fills []ledger.FillEvent; RejectedOrders []RejectedOrder; Decisions []DecisionRecord; TradePnLs []TradePnL; ConservationErr error; Marks map[string]fixed.Price }` `[engine.go:RunResult]`
- `type CausalContext struct` with read-only accessors `DecisionTime() timeline.DecisionTime`, `Date() timeline.Date`, `Ledger() *ledger.Ledger`, `Facts() []timeline.Causal[timeline.Fact]`, `LatestBar(symbol string) (pit.MarketBar, bool)`, and `ActiveDisclosures() []pit.DisclosureRecord` `[engine.go:CausalContext]` `[engine.go:CausalContext.DecisionTime]` `[engine.go:CausalContext.Date]` `[engine.go:CausalContext.Ledger]` `[engine.go:CausalContext.Facts]` `[engine.go:CausalContext.LatestBar]` `[engine.go:CausalContext.ActiveDisclosures]`
- `type Strategy interface { Name() string; OnDecision(ctx *CausalContext) ([]execution.OrderRequest, error) }` `[engine.go:Strategy]`
- `func Run(stream *timeline.Stream, strat Strategy, cfg RunConfig) (*RunResult, error)` `[engine.go:Run]`

## Invariants

- `NewHoldoutUnlockToken` requires both `preregSHA256 != ""` and `hypothesisID != ""`, returning `ErrHoldoutSealed` otherwise `[engine.go:NewHoldoutUnlockToken]`.
- `Run` validates `cfg.Costs.Validate() == nil` and enforces `cfg.FillDelayBars >= 1` (`ErrInvalidDelay`); orders emitted by `strat.OnDecision` at step `dt` are queued after that step's fill pass with `barsRemaining = cfg.FillDelayBars` and decrement only on subsequent steps containing a `timeline.FactBar` for the order's symbol `[engine.go:Run]`.
- When `!cfg.HoldoutStart.IsZero()`, `Run` computes cutoff `timeline.NewDecisionTime(cfg.HoldoutStart.KSTMarketOpenMicros())`: if `!cfg.AllowHoldout`, the stream is truncated via `stream.FilterBefore(cutoff)`; if `cfg.AllowHoldout`, `cfg.UnlockToken` must be non-nil with non-empty `PreregSHA256` (`ErrHoldoutSealed`) and unconsumed (`ErrHoldoutTokenUsed`), and is immediately marked consumed `[engine.go:Run]`.
- `CausalContext` enforces a bitemporal lookahead and mutation barrier: `Facts()` delegates to `stream.CausalSlice(decision)`, `ActiveDisclosures()` resolves point-in-time disclosures at `decision` via `pit.ResolveDisclosuresAt`, and `Run` passes defensive clones of the ledger (`led.Clone()`), latest bars map (`copyBars`), and disclosures slice while `CausalContext.Ledger()` returns another `Clone()` `[engine.go:CausalContext.Facts]` `[engine.go:CausalContext.ActiveDisclosures]` `[engine.go:CausalContext.Ledger]` `[engine.go:Run]`.
- Each decision step executes in fixed order: (1) ingest newly causal `FactBar`, `FactDisclosure`, and `FactCorpAction` payloads (recording `directBarMark[symbol] = true` and updating `Marks[symbol] = bar.RawClose` when non-zero), (2) accrue overnight idle-cash interest across positive calendar-day advances (`AccrueIdleCashInterest`) BEFORE settling pending receivables due on `curDate` (`SettlePending`) BEFORE applying corporate actions (`ApplyCorpAction`, tracking `(underlying, subPrice)` specs for `CorpRightsEntitlement`), (3) evaluate queued orders due on symbols with a step bar, (4) invoke `strat.OnDecision(ctx)` and queue resulting orders, and (5) refresh derived marks for any active entitlement position lacking a direct bar mark (`0` when `subPrice == 0`, else `max(0, Marks[underlying] - subPrice)`), verify conservation (`led.VerifyConservation(res.Marks)`), and append `EquityPoint` `[engine.go:Run]`.
- Due orders failing `pit.CheckKRXBarHygiene(bar, isBuy) == pit.HygieneOK` or `led.ApplyFill(ev)` are recorded in `RunResult.RejectedOrders` without aborting `Run`; valid fills apply `fixed.ApplySlippage(bar.RawOpen, cfg.Costs.SlippageBps, isBuy)`, ceiling fee (`FeeCeil`), sell-only ceiling tax (`cfg.Costs.SellTaxBpsForMarket(bar.Market, bar.Date)`), and `T+0` buy settlement vs `T+1` NYSE (`instrument.MarketUS`) or `T+2` KRX sell settlement `[engine.go:Run]`.
- `led.VerifyConservation(res.Marks)` must pass on every decision step; any failure sets `res.ConservationErr` and aborts `Run` immediately `[engine.go:Run]`.
- `RunResult.EquityCurve` is sorted ascending by `DecisionTime.Micros()` before return `[engine.go:Run]`.

## Side Effects

- Mutates caller-supplied `*HoldoutUnlockToken` (`consumed = true`) in place when `HoldoutStart` is non-zero and `AllowHoldout` is `true` `[engine.go:Run]`.
- Allocates and mutates an in-memory `*ledger.Ledger` (`RunResult.FinalLedger`) and `RunResult` slices/maps across simulation steps, and invokes caller-provided `Strategy.OnDecision` (and `Strategy.Name` on error) callbacks; performs zero filesystem, network, process, or environment I/O `[engine.go:Run]`.

## Verification

- Run: `go test -race ./internal/engine/...`
