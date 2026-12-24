# Court and beta audit

The court runs a strategy several times under changed conditions and returns a verdict with its evidence. There are two tracks, because "is this computed correctly?" and "does this beat luck?" are different questions.

## Alpha court (`TrackAlpha`, the default)

| Verdict | Meaning | Holdout |
| --- | --- | --- |
| `PROVEN_VALID` | P1 to P4 passed, holdout included | Opened once and recorded |
| `DEV_PASS` | P1 to P3 and the development part of P4 passed in a counted run | Still sealed |
| `UNCOUNTED_PASS` | The same checks passed, but the run was not counted | Still sealed |
| `REFUTED` | At least one proposition failed; the verdict names the counterexample | Sealed, or opened and failed |

### The four propositions

1. **P1, no lookahead.** The court changes prices, filings and other facts after a decision time (up to 32 different times) and runs again. Everything before that time must be identical to the last tick.
2. **P2, real fills and exact books.** Fills need verified raw prices or a valid book. The ledger must balance to 0 ticks after every step. The price that values an open position must be at most `engine.MaxMissingBarSessions` sessions old.
3. **P3, the edge survives.** Final equity must beat idle cash at `IdleCashRateBps`, with at least one fill. It must still do so when
   - every order is delayed by one more bar,
   - commission, slippage and taxes are doubled,
   - the best contributor is taken away: the larger of the best single trade and the best symbol, plus the interest that money could have earned.
4. **P4, not luck.** The hypothesis is written down before the run (preregistration). The Deflated Sharpe Ratio must be at least 0.95, given the number of trials so far. Then the holdout must pass P1 to P3.

### Where a verdict can count

The number of trials comes from one append-only log, `research/prereg/trials.jsonl`, of the repository whose `go.mod` declares `module github.com/KimSeogyu/parangsae`. The preregistration file must be in `research/prereg/` of that same repository.

So `DEV_PASS` and `PROVEN_VALID` are possible only inside a clone or fork. Any other module can run with `ScratchTrialLogPath`, or without `PreregPath` but with `PreregSHA256` set (best result `UNCOUNTED_PASS`), or use `TrackBetaAudit`.

On the command line, `court` and `compare` end the development period at 2025-01-01 and ignore later data in `--stream`.

### The holdout opens once for the whole repository

`--unlock-holdout` with `--holdout-stream` is refused when an earlier unlock in the log

- has the same hypothesis id, **or**
- has the same preregistration digest, **or**
- has the same holdout data digest, **or**
- covers a period that overlaps this one by even one day.

One unlock therefore closes that period for **every** strategy in the log, also for hypotheses that were registered earlier and never opened it. Before the unlock is written, the court refuses a holdout stream that it can see is unfit: no prices, broken book updates, a symbol on another kind of market than in development, a new symbol that the account cannot trade (a perpetual or another currency), or no bar or book on which an order could fill one bar late. A stream refused by these checks does not use up the period, but **the run still counts as one more trial**, because its development result is already known. The court also refuses a holdout stream that has no tradable symbol in common with development, because the result would say nothing about the strategy that passed. One shared symbol is enough, and the court cannot tell whether the strategy ever trades it. For a built-in strategy that chooses symbols from filings, a holdout with only new symbols is also accepted when at least one of them that the account can trade has a filing in it, because new companies file in a later period. A strategy written with the Go SDK cannot read filings, so the rule always applies to it.

The command itself stops earlier, with exit code `2` and without counting a trial, when the holdout shares no tradable symbol with development (with the filing rule above), when any output path cannot be written, when the initial cash or the idle rate is invalid, when the development data cannot be replayed even without an order, or when the bars of a stream lack the fixed symbols of a monthly ETF strategy, or a stream with traded ETF bars lacks the series of `regime_switch`. A run that would be recorded in a trial log also stops there when the `--market` account can trade nothing before 2025-01-01, for example because `--stream` names the holdout file, or when the benchmark has fewer than three closes. These checks look at the data, not at the strategy: development data without ETF bars for `etf_cta` or without filings for `tender` still counts a trial, although it cannot trade. With `--unlock-holdout` it stops when `--receipt-out` is missing or cannot be written.

The unlock is written before the holdout runs. If the run then crashes or stops with an error, the period stays used, and no command can undo that. When an error leaves the holdout undecided, the trial log records the result as `HOLDOUT_NOT_EVALUATED`; the printed verdict and the receipt still say `REFUTED`, with the error in P4. After a crash the log holds the unlock without a result. Decide which hypothesis gets the period first. The refusal always says `holdout already unlocked for hypothesis or prereg`, also when only the dates overlap.

### Fill size of KRX ETFs

For `--market KRX_ETF` the default liquidity policy (`auto`) of the command line is `etf_lp` in the beta audit. It assumes that a liquidity provider quotes any size, so fills have **no size limit**, even on a day with almost no trading. The receipt records `liquidity_policy: etf_lp` next to a `max_participation_bps` that was not applied.

An alpha result under `etf_lp` could depend on fills that no market would give, so the alpha track refuses it and `auto` means `volume_cap` there: fills are limited to `--max-participation-bps` of the day's volume. Pass `--liquidity-policy volume_cap` to audit a portfolio under the same limit.

## Beta audit (`TrackBetaAudit`)

Index portfolios, risk parity and similar strategies earn market returns. They rarely show a Deflated Sharpe Ratio of 0.95 over cash, so the alpha court refutes them. The beta audit still checks that they are computed correctly.

| Proposition | Alpha court | Beta audit |
| --- | --- | --- |
| P1 no lookahead | Required | Same check |
| P2 real fills and exact books | Required | Same check |
| P3 | Beats idle cash after delay, doubled costs and removal of the best contributor | At least one fill and a final equity above zero, also after delay and with doubled costs |
| P4 | Preregistration, trial count, `DSR >= 0.95`, holdout | Reports the figures below; no threshold |
| Holdout unlock | Once | Refused |
| Accepted by `--mode=live` | `PROVEN_VALID` only | Never |

A beta audit does not need a preregistration. Leave `--prereg` out: with a file from `research/prereg/` the run is added to the canonical log and raises the trial count for later alpha runs.

**`AUDIT_PASS` needs fills.** A strategy without a single fill, in the base run or under delay or doubled costs, gets `AUDIT_FAIL`. The verdict names the most common reason for rejected orders.

Definitions of the figures:

- `RawAnnualSharpe`: yearly Sharpe ratio of daily session-close returns, with a risk-free rate of 0.
- `ExcessAnnualSharpe`: the same over `IdleCashRateBps`.
- `TrackingError`: yearly standard deviation of the daily difference between strategy and benchmark return.
- `InformationRatio`: yearly mean of that difference divided by `TrackingError`; 0 when `TrackingError` is 0.
- `Beta`: `Cov(strategy, benchmark) / Var(benchmark)` over the common dates.
