# PM multi-symbol positive-funding carry protocol (draft)

Status: DRAFT_PRE_OUTCOME_UNFROZEN.
Protocol version: `PM1-2026-12-16-draft`.
Intended repository path: `research/prereg/2026-12-16-pm-multisymbol-carry.md`.
No PM1 strategy outcome has been read or produced.
Results seen before drafting: none.

This draft is not a preregistration yet. It records the intended semantic
choices for Milestone 1 of `docs/blueprint-pm-carry.md`. Freezing needs the
open decisions in the last section closed, a ledger `N_global` read, a sha256
recorded in the ledger, and `chmod 444` before the first `RunStarted`. After
freezing, any change is a new file with suffix `-r2`, and N carries over.
Freezing grants no dataset, study, holdout, key, or live-order authority.

The sealed H1 to H5 and C1 studies remain unchanged. C1 stays a separate
single-symbol, isolated-wallet, unborrowed study. PM1 does not reuse C1
outcomes, and it does not reopen C1.

## 1. Hypothesis and estimand

Hypothesis: on Binance Standard Portfolio Margin, a 3-to-5-symbol large-cap
basket of paid spot longs, each hedged by an equal-quantity short in the
linear USDT perpetual, entered only when trailing funding clears a multiple of
round-trip cost, earns positive net return after fees, slippage, and
negative-USDT borrow interest.

Estimand: daily net return of one continuous modeled PM account that runs the
train-selected policy on the declared conditional model snapshot. It is not a
reconstruction of a real historical account, a capacity estimate, an
intraminute liquidation study, or a risk-free yield.

Why the edge can exist: leveraged long demand on perpetuals pays positive
funding to shorts more often than not. The counterparty is the leveraged long
who pays for leverage without spot custody.

What falsifies it beyond the gates: net funding income below fees, slippage,
and interest across the Dev OOS window. Another falsifier is income that comes
only from one symbol or one regime, so the basket adds nothing over BTC.

Scope is positive-funding carry only. There is no spot-borrow short, no
negative-funding reverse carry, no cross-symbol rotation for rate ranking, and
no leverage beyond the hedge.

## 2. Universe

| Rule | Value |
| --- | --- |
| Core symbols, always eligible | `BTCUSDT`, `ETHUSDT`, `SOLUSDT` |
| Optional symbols | `BNBUSDT`, `XRPUSDT` |
| Optional admission | Admit per fold, from train-window data only, when trailing 30-day median daily spot quote volume is at least 25% of `SOLUSDT`'s and every carry-critical dataset passes source admission for the fold |
| Single-symbol cap | 35% of deployable capital per leg notional |
| USDT interest buffer | 15% of equity held back as undeployed USDT |
| Deployable capital | equity times 0.85 |
| Per-leg size | min(cap, equal share of deployable across currently admitted symbols with an open entry signal) |

The cap is fixed at 35%, the conservative end of the blueprint's 35% to 40%
band. The buffer is fixed at 15%, the conservative end of 10% to 15%. Fixing
both keeps them out of the trial grid.

A core symbol that fails source admission for any day in Dev OOS stops the run
as `INCONCLUSIVE_TECHNICAL`. No two-symbol substitute is run. An optional
symbol that fails admission is excluded for that fold only. The exclusion is
logged and counts as no exposure, not as a dropped day.

Listing dates: all five perpetuals and spot pairs listed on Binance before
2020-12-18 (inferred from public listing history, not verified against Vision
for every dataset in this draft). If M1-2 backfill finds a dataset whose first
Vision archive is later than the Dev start, that symbol is ineligible until its
first full train window of admitted data exists. It is never back-filled or
proxied from another symbol.

## 3. Data

| Dataset | Use | Visibility rule |
| --- | --- | --- |
| `spot-kline` 1m | spot fill reference and daily valuation | close plus 1 ms |
| `um-kline` 1m | perp fill reference | close plus 1 ms |
| `mark-price-kline` 1m | funding notional proxy, risk rail, valuation | close plus 1 ms |
| `funding-rate` | settled funding rate and settlement key | settlement plus 60 s floor |

Collection uses `parangsae-collect vision`, with `--symbol` repeated once per
symbol, and `verify --symbol` to check one symbol's archives. The
2-day probe in `docs/data/multisymbol-vision-probe.md` is evidence that the
collector path works for all five symbols. It is not source admission. Source
admission per symbol uses the same gap, quarantine, and conflict policy style as
C1, with a per-symbol certified gap profile written before outcomes.

Funding settlements are read from observed settlement timestamps. The model
does not assume an 8-hour grid. A symbol whose funding interval changes (for
example to 4 hours) keeps every observed settlement. Trailing-window features
use time windows, not row counts.

Not available from Vision, so modeled as assumptions:

- Historical PM collateral ratios. Use the ratio table snapshot pinned at
  freeze, with a uniform extra 5-point haircut.
- Historical USDT borrow rates. Use the fixed rate in section 4.
- Order book depth and maker queue position. Use the maker fill rule in
  section 4.
- Historical BNB fee-discount eligibility. Assume the discount always applies.

## 4. Cost model

All money and quantity use checked fixed point at scale 100,000,000, matching
`PmCarryLedger` (PR-01). Fees round against the trader.

| Item | Headline | Stress |
| --- | ---: | ---: |
| Perp maker fee (BNB-discounted) | 1.8 bps | 1.8 bps |
| Spot taker fee (BNB-discounted) | 7.5 bps | 7.5 bps |
| Slippage per taker fill | 2 bps | 5 bps |
| Slippage per maker fill | 0 bps | 0 bps |
| Negative-USDT borrow interest | hourly rate 0.00002283 (about 20.0% APR) on the negative balance | same |

Headline round-trip cost `C_rt` per unit notional is two perp maker fees, two
spot taker fees, and two taker slippages: 3.6 + 15.0 + 4.0 = 22.6 bps. Stress
`C_rt` is 28.6 bps.

Maker fill rule: a post-only perp limit fills only when a later 1m bar trades
strictly through the limit price. An unfilled slice after 600 seconds cancels.
The spot hedge is a taker fill at the next 1m open after the perp fill is known,
plus slippage. Hedge failure in the model stops the trial as technical, since
the 2-leg failure path belongs to Milestone 2, not to this backtest.

Borrow interest: when the shared USDT balance is below zero at an hour key, the
hour accrues `|balance| * 0.00002283`, rounded against the trader. The rate is
exact at the ledger's 1e-8 `Ratio` scale (`negative_usdt_hourly_rate`, PR-01).
It is a conservative assumption, not a measured historical rate.

## 5. Rule

Decision time: each UTC hour plus 1,000 microseconds. Inputs must be
causally available at that instant.

Trailing funding `F72(s)`: sum of settled funding rates for symbol `s` with
settlement key in the last 72 hours. `H_min` is the minimum hold in hours.
Projected income per unit notional is `F72(s) * H_min / 72`.

Entry for symbol `s` when all hold:

- `s` is admitted for the fold and flat.
- The latest settled funding rate is positive.
- Projected income is at least `k * C_rt` at headline cost.
- After entry, the leg notional stays within the 35% cap and the buffer holds.

Exit for symbol `s` when either holds:

- Held at least `H_min` hours and the last `p` consecutive settled rates are
  nonpositive.
- A risk rail fires: drawdown or `uniMMR` limits from `docs/blueprint-pm-carry.md`
  section 1, modeled at minute samples.

No pyramiding, no rebalance to equal weight while held, and no same-settlement
re-entry after an exit. Fixed, not swept: the 72-hour window, the 35% cap, the
15% buffer, the borrow rate, the 600-second slice deadline. The 35% cap
overrides the 40% `conservative_default()` in PR-02's `PmAllocationPolicy`.

## 6. Grid and trial count

| Parameter | Values |
| --- | --- |
| Entry multiple `k` | 1.0, 1.5, 2.0 |
| Exit persistence `p` (settlements) | 1, 3 |
| Minimum hold `H_min` (hours) | 24, 72 |

Grid size: 12 configs. Each config runs at headline cost for selection. The
selected policy also runs once at stress cost. Trials added by this family:
at most 13 identities.

DSR uses N equal to the count of all `trials.jsonl` rows at evaluation,
including every `RunAborted`, failed, and retried row, and never less than the
ledger `N_global` read at freeze plus 13. No grid extension follows any result.

## 7. Splits

Dev OOS: `[2020-12-18T00:00:00Z, 2025-10-01T00:00:00Z)`. The walk-forward
calendar is the C1 calendar in
`research/prereg/2026-10-24-c1-positive-funding-carry.md` (warmup from
2020-12-18, train 365 days, one-day separation, test and step 90 days, 15
folds, last test 119 days). Reusing it keeps fold boundaries comparable.

Selection: the highest headline train daily net Sharpe picks the next fold's
config. Ties go to the earlier grid order (`k`, then `p`, then `H_min`). If no
config has a positive defined train Sharpe, the next fold is flat.

Holdout: `[2025-10-01T00:00:00Z, E)`, one shot. `E` is the last complete UTC
day before the holdout launch grant and is written into that grant. Opening the
holdout needs explicit human approval after the Dev verdict is PASS. The
holdout runs only the frozen Dev selection rule, at headline and stress cost,
once. No result from it changes any parameter.

## 8. Promotion gates

All gates use the stitched Dev OOS headline account unless stated. Daily
returns at 00:00 UTC, ddof 1, times sqrt(365), T calendar days.

- [ ] G1: net Sharpe at least 1.5.
- [ ] G2: maximum drawdown of daily equity at most 5%.
- [ ] G3: DSR above 0.95 with N from section 6.
- [ ] G4: cumulative net return over low-funding days is at least zero
  (`>= 0`). A low-funding day is one where the trailing 30-day median
  annualized funding of the core three symbols is below 5% APR, which includes
  every persistent negative-funding regime. A policy that stays flat and holds
  USDT on those days scores exactly zero and passes. Any net loss on those days
  fails, including fees, slippage, and borrow interest from entries and exits
  that churn without earning. G4 does not relax G1 to G3, which still apply to
  the full Dev OOS account.
- [ ] G5: positive cumulative net return at stress cost (necessary local
  screen).
- [ ] G6: net income is not concentrated. No single symbol supplies more than
  60% of cumulative gross funding income.
- [ ] G7: the holdout, when opened, has positive net return and MDD at most 5%.

Verdicts: a technical, input, clock, or arithmetic failure gives
`INCONCLUSIVE_TECHNICAL`. A valid failure of any gate gives `REJECT`. All gates
passing on Dev gives `DEV_PASS`, which only permits asking for the holdout.
`DEV_PASS` plus G7 permits asking for Shadow Live (Milestone 3).

## 9. Fallback and abort rules

- Headline Dev OOS net return at or below zero: `REJECT`. No new grid, cost, or
  universe rescue. The account policy falls back to holding USDT, and
  Milestones 2 to 5 do not start on this family.
- Positive net return but any gate fails: `REJECT` for this pin. A re-test
  needs a new idea in a new file, with N carried over.
- A technical stop in any unit stops the invocation, records `RunAborted`, and
  counts toward N. No automatic retry and no partial-window rescue.
- Holdout net return at or below zero: `REJECT`. The holdout is spent.

## 10. Known failure modes, stated before results

- Maker fills in 1m bars overstate fill probability. Shadow Live must measure
  it before any capital decision.
- PM collateral ratios and borrow rates are assumptions, so solvency paths are
  conditional on them.
- Funding regimes cluster. 2021 and early 2024 may carry most income.
- Optional-symbol admission adds selection on liquidity, which is causal but
  adds variance.

## 11. Open decisions before freeze

- Optional-symbol liquidity threshold (25% of `SOLUSDT`) is a placeholder.
- Collateral ratio snapshot source and its pinned date.
- Per-symbol certified gap profiles from the M1-2 backfill.
- The pinned content hash of the full M1-2 backfill. The status stays
  `DRAFT_PRE_OUTCOME_UNFROZEN` until it is recorded here.
- The ledger `N_global` value at freeze.
