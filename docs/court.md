# Epistemic Court & Beta Audit

`parangsae` separates **true alpha discovery** (`TrackAlpha`) from **portfolio/beta audit** (`TrackBetaAudit`) so passive factor exposures are never misclassified as statistical alpha, while still receiving full causality, accounting, and execution stress checks.

## 1. Track 1: Alpha Court (`TrackAlpha`, Default)

Alpha Court evaluates four mechanical propositions and returns one of four mutually exclusive verdicts:

| Verdict | Meaning | Holdout State |
| --- | --- | --- |
| **`PROVEN_VALID`** | P1–P3 passed, `DSR >= 0.95` at canonical `M`, and sealed single-shot Holdout passed | Evaluated once & recorded |
| **`DEV_PASS`** | P1–P3 and dev P4 (`DSR >= 0.95` in canonical `research/prereg/trials.jsonl`) passed | Still sealed |
| **`UNCOUNTED_PASS`** | Dev gates passed in a scratch/unlogged run (`--scratch-trial-log` or empty `TrialLog`) | Still sealed |
| **`REFUTED`** | At least one proposition P1–P4 failed (with explicit counterexample) | Sealed or failed |

### The Four Propositions

1. **P1 — Causality (0-Tick Prefix Invariance)**:
   Mutates future facts (prices, volumes, disclosures, corporate actions, fundamentals, macro series, L1/L2 ticks) after each sampled decision cutoff (`<= 32` cutoffs concurrently) and verifies the simulated ledger and equity prefix up to the cutoff is identical to **0 ticks**.
2. **P2 — Real Fills & 0-Tick Ledger Conservation**:
   Requires verified raw prices (`VerifiedRaw == true` for bars or valid L1/L2 book marks), executes deterministic fills under explicit fee/slippage schedules, verifies `math/big.Int` double-entry conservation on every step, and ensures every open position's terminal mark is at most `engine.MaxMissingBarSessions` market sessions old.
3. **P3 — Real Edge & Fragility Survival**:
   Strategy ending equity must strictly beat idle-cash risk-free compounding (`IdleCashRateBps`) with non-zero fills, and net excess return must remain strictly positive across all three adversarial perturbations:
   - **`+1 bar` Entry Delay**: `FillDelayBars + 1` (plus `+1` causal step on L1/L2 streams).
   - **`2x` Friction Stress**: Doubled commission, slippage, and applicable taxes (`Costs.Scaled(2)`).
   - **Drop Top-1 Contributor**: Removes the larger of the single best trade episode PnL and the best symbol-aggregated net PnL, plus the idle-cash interest that capital could have earned from its entry date to the end of the run.
4. **P4 — Multiple-Testing Preregistration & Sealed Single-Shot Holdout**:
   - Preregistration markdown must reside inside `<repo>/research/prereg/` (SHA-256 anchored).
   - Trial count `M` is read from the repository's single append-only hash-chained `research/prereg/trials.jsonl` (`prev_sha256`).
   - Deflated Sharpe Ratio must satisfy **`DSR >= 0.95`** given `M` and return skewness/kurtosis.
   - Single-shot Holdout (`--unlock-holdout` with `--holdout-stream`) can be unlocked **at most once** per `(hypothesis_id, prereg_sha256, holdout_stream_sha256)` and must pass P1–P3 on the holdout window.

## 2. Track 2: Portfolio / Beta Audit (`TrackBetaAudit`)

Passive indexing, risk parity, trend-following overlays, and benchmark-relative portfolios typically earn market risk premia rather than `DSR >= 0.95` excess return over cash. Running them through Alpha Court rejects them (`REFUTED`), whereas bypassing the court loses causality and accounting guarantees.

`TrackBetaAudit` solves this cleanly without relaxing Alpha Court:

| Proposition | Alpha Court (`TrackAlpha`) | Portfolio / Beta Audit (`TrackBetaAudit`) |
| --- | --- | --- |
| **P1 Causality** | 0-tick future-mutation prefix invariance | **Identical** (`judgeCausality`) |
| **P2 Conservation & Marks** | 0-tick `big.Int` conservation & fresh marks | **Identical** (`judgeRealFillsAndFreshMarks`) |
| **P3 Survival** | Beat `IdleCashRateBps` + `+1 bar` + `2x` cost + drop-top-1 | `finalEq > 0` + survives `+1 bar` delay & `2x` cost (`Portfolio Survival`) |
| **P4 Evaluation** | Prereg + `trials.jsonl` `DSR >= 0.95` + Holdout | Computes `BetaAuditMetrics` (`RawAnnualSharpe`, `ExcessAnnualSharpe`, `CAGR`, `AnnualVol`, `MaxDrawdown`, plus `BenchmarkCAGR`, `BenchmarkSharpe`, `TrackingError`, `InformationRatio`, `Beta`) |
| **Holdout Unlock** | Single-shot via `--unlock-holdout` | **Forbidden** (`ErrBetaAuditHoldoutForbidden`) |
| **Live Gate** | `PROVEN_VALID` satisfies `--mode=live` | `AUDIT_PASS` **never** satisfies `VerifyProvenReceipt` for `--mode=live` |

### Exact Beta Audit Metric Definitions

- `RawAnnualSharpe`: Annualized Sharpe ratio over daily session-close returns with `0 bps` risk-free rate.
- `ExcessAnnualSharpe`: Annualized Sharpe ratio over daily excess returns relative to `IdleCashRateBps`.
- `TrackingError` & `InformationRatio`: Sample standard deviation of daily `(strategy_return - benchmark_return)` annualized by `sqrt(periodsPerYear)`, and annualized mean active return divided by `TrackingError` (`0` when `TrackingError == 0`).
- `Beta`: `Cov(strategy_return, benchmark_return) / Var(benchmark_return)` over aligned benchmark dates.
