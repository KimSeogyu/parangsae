# court

## Overview

Package `court` (`parangsae/internal/court`) implements the 4-proposition adversarial refutation court that evaluates a `TrialRequest` into a binary `Verdict` (`PROVEN_VALID` vs `REFUTED`) across causality/no-lookahead (P1), real fills and 0-tick accounting conservation (P2), excess return over risk-free cash under `+1 bar` delay, `2x` friction, and top-1 outlier removal (P3), and preregistered single-shot sealed holdout verification (P4). This package is explicitly granted `FloatAllowed` exclusively to compute non-gating `eval.AppendixStats` diagnostics.

## Interface

- `type Status string` and constants `StatusProvenValid` (`"PROVEN_VALID"`), `StatusRefuted` (`"REFUTED"`) `[court.go:Status]` `[court.go:StatusProvenValid]` `[court.go:StatusRefuted]`
- `type Proposition struct { Index int; Name string; Passed bool; Summary string; Counterexample string }` `[court.go:Proposition]`
- `type Verdict struct { Status Status; HypothesisID string; PreregSHA256 string; CumulativeTrialsM int; Propositions [4]Proposition; NetExcessTicks int64; RiskFreeEndTicks int64; FinalEquityTicks int64; Appendix eval.AppendixStats }` `[court.go:Verdict]`
- `type TrialRequest struct { HypothesisID string; PreregSHA256 string; CumulativeTrialsM int; Stream *timeline.Stream; StrategyFactory func() engine.Strategy; Config engine.RunConfig; HoldoutStream *timeline.Stream; HoldoutToken *engine.HoldoutUnlockToken }` `[court.go:TrialRequest]`
- `func Judge(req TrialRequest) (Verdict, error)` `[court.go:Judge]`
- `func FormatVerdict(v Verdict) string` `[court.go:FormatVerdict]`

## Invariants

- Fail-closed binary conjunction: `Judge` initializes `Verdict.Status = StatusRefuted`, forces `devCfg.AllowHoldout = false` and `devCfg.UnlockToken = nil` for all development runs, and sets `Verdict.Status = StatusProvenValid` if and only if all four propositions (`p1.Passed && p2.Passed && p3.Passed && p4.Passed`) pass `[court.go:Judge]`.
- Proposition 1 (`Index: 1`, `"Causality (No Lookahead)"`): for streams with `>= 2` decision timestamps, evaluates in-bounds cutoffs (`ci > 0 && ci < len(times)`) from `{len(times)/3, (2*len(times))/3}`, mutates all facts after each cutoff via `stream.MutateAfter` (`MarketBar` OHLC set to `999_999`, `DisclosureRecord` `ReportName` set to `"MUTATED_FUTURE_AMENDMENT"` with `nil` payload), and requires equal prefix counts and 0-tick equality of `Equity`/`Cash` and order `Symbol`/`Qty`/`Side` across entries with `DecisionTime <= cutoff` `[court.go:judgeCausality]` `[court.go:firstPrefixDiff]`.
- Proposition 2 (`Index: 2`, `"Real Fills & Exact Conservation"`): requires `res.ConservationErr == nil` and `res.FinalLedger.VerifyConservation(res.Marks) == nil` `[court.go:judgeAccountingAndFills]`.
- Proposition 3 (`Index: 3`, `"Real Edge & Fragility Survival"`): requires `len(baseRes.Fills) > 0` and strictly positive excess equity (`finalEq - rfEnd > 0`) over a simulated idle-cash baseline (`computeRiskFreeEnd`) across the base run, a `+1` bar entry-delay run (`FillDelayBars + 1`), a checked `2x` friction run (`Costs.Scaled(2)` failing closed on error), and after subtracting `maxTrade = max(0, max_i(TradePnL.NetPnL))` (`len(baseRes.TradePnLs) >= 2 && netExcess - maxTrade > 0`) `[court.go:computeRiskFreeEnd]` `[court.go:judgeRealEdgeAndFragility]`.
- Proposition 4 (`Index: 4`, `"Unseen Proof (Prereg + Sealed Holdout)"`): requires `PreregSHA256 != ""`, `CumulativeTrialsM >= 1`, non-nil `HoldoutToken` and `HoldoutStream`, a succeeding authenticated holdout `engine.Run` (`AllowHoldout = true`, `UnlockToken = req.HoldoutToken`), and passing P1, P2, and P3 checks on `HoldoutStream` `[court.go:judgeUnseenProof]`.
- `Verdict` summary fields (`NetExcessTicks`, `RiskFreeEndTicks`, `FinalEquityTicks`, and `Appendix`) are computed from the base development run (`baseRes`), extracting `(dates, equityTicks)` into `eval.DailyExcessReturns(dates, equityTicks, devCfg.IdleCashRateBps)` for time-aware excess-return `eval.AnnualizedSharpe(excess, periodsPerYear)` and `eval.DSR(excess, max(1, CumulativeTrialsM), 0)`, and evaluating `eval.MaxDrawdown(eq)` with error handling `[court.go:Judge]` `[court.go:buildAppendix]`.
- `FormatVerdict` renders `"TRUE "` vs `"FALSE"` per proposition and prints `Counterexample` lines only when `!p.Passed && p.Counterexample != ""` `[court.go:FormatVerdict]`.

## Side Effects

- Consumes caller-supplied `*engine.HoldoutUnlockToken` (`req.HoldoutToken`) in place when P4 executes the authenticated holdout `engine.Run` on a config with non-zero `HoldoutStart` `[court.go:judgeUnseenProof]`.
- Invokes `req.StrategyFactory()` multiple times and runs freshly constructed `engine.Strategy` instances across base, future-mutated (P1), delayed/2x-cost (P3), and holdout (P4) simulations; performs zero disk, network, environment, or process I/O and does not mutate `req.Stream` or `req.HoldoutStream` in place `[court.go:Judge]` `[court.go:judgeCausality]` `[court.go:judgeRealEdgeAndFragility]` `[court.go:judgeUnseenProof]`.

## Verification

- Run: `go test -race ./internal/court/...`
