# PM1 multi-symbol carry Dev evaluation (2023-05-01 to 2025-09-30)

| Field | Value |
| --- | --- |
| Classification | `DEV_OOS_UNFROZEN_DIAGNOSTIC` (Holdout `2025-10-01..present` untouched and locked) |
| Date | 2026-12-16 (UTC) |
| Initial measurement code head | `d66d15a5e727107141e0c536c882564d7256371d` (`feat/pm-multisymbol-carry` with `--monthly-only` collector flag) |

## 1. 5-year backfill inventory (2020-12-18 to 2025-09-30, 58 months, 3 symbols)

The backfill ran `parangsae-collect vision --monthly-only --jobs 8 --min-interval-ms 25`
across `BTCUSDT`, `ETHUSDT`, and `SOLUSDT` for `funding-rate`, `um-kline`,
`spot-kline`, and `mark-price-kline`. Wall time was 6m 29s, and disk usage was
2.6 GB in `./data`.

Data completeness splits into two periods:

- **2023-04-01 to 2025-09-30 (914 days, 2.5 years).** All 914/914 days exist on
  disk for all 3 symbols and all 4 datasets.
  `parangsae-collect verify --from 2023-04-01 --to 2025-09-30` verified 360/360
  monthly archives with `faults=0`, `conflicts=0`, and `gaps=3`. Those 3 gaps
  are solely the certified 2-minute `2024-08-12 10:02..10:03 UTC` Binance
  Vision `mark-price-kline` absence across `BTCUSDT`, `ETHUSDT`, and `SOLUSDT`
  ([coverage-exclusions.csv](coverage-exclusions.csv)).
- **2020-12-18 to 2023-03-31 (unpatched historical anomalies).** Three sets of
  source anomalies remain unpatched in this earlier range.
  - `spot-kline` rejected 6 monthly archives per symbol on Binance spot
    maintenance days where one 1m bar had a truncated `close_time`. Those
    months are `2020-12`, `2021-02`, `2021-04`, `2021-08`, `2021-12`, and
    `2023-03`, matching the 6 daily-only dates documented in C1.
  - `SOLUSDT` `funding-rate` rejected `2022-11` because Binance switched SOL
    funding from 8h to 4h mid-month during the November 2022 FTX collapse
    (`line 29 funding_interval_hours is 4, declared 8`).
  - `SOLUSDT` `um-kline` (`2022-02-26..28`, `2022-04-01..02`) and
    `mark-price-kline` (2021 to 2023 outages) have real Vision source absences
    logged in `./data/gaps/`.

## 2. Draft prereg grid results (884 scored days plus 30-day warmup, `30,000 USDT`)

These runs used `--warmup-from 2023-04-01 --from 2023-05-01 --to 2025-09-30`,
giving `T = 884` scored days (2.42 years, 1,272,960 1m bars per symbol). Costs
were Headline `22.6 bps` (2 bps taker slippage) and Stress `28.6 bps` (5 bps
taker slippage), with BNB-discounted fees (1.8 bps perp maker, 7.5 bps spot
taker). Portfolio pins were a 35% per-symbol cap, a 15% USDT buffer, equal-slot
sizing, and an extra 500 bps spot collateral haircut.

| Cost | `k` | `p` | `H_min` | Net % | APR % | Ann Sharpe | Daily MDD | Min MDD | Min `uniMMR` | Funding (USDT) | Fees (USDT) | Entries, exits, timeouts | Flat / 884d | LowF (bps) | DSR prob | BTC, ETH, SOL % |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- | --- | ---: | ---: | --- |
| Headline | 1.0 | 1 | 72 | +14.11% | +5.82% | 5.85 | 0.38% | 1.63% | 71.6x | +4,464.61 | 120.87 | 6/6/2 | 644/884 | 0 | 1.000 | 22.5 / 30.7 / 46.8 |
| Headline | 1.0 | 3 | 72 | +16.23% | +6.70% | 6.78 | 0.17% | 1.63% | 71.6x | +5,004.96 | 115.39 | 6/6/2 | 505/884 | -1 | 1.000 | 23.0 / 34.9 / 42.0 |
| Headline | 1.5 | 3 | 72 | +9.30% | +3.83% | 5.57 | 0.08% | 1.17% | 108.1x | +2,842.79 | 69.52 | 4/4/0 | 649/884 | 0 | 1.000 | 28.2 / 38.4 / 33.4 |
| Headline | 2.0 | 3 | 72 | +6.13% | +2.53% | 4.90 | 0.08% | 1.03% | 125.7x | +1,871.89 | 48.86 | 3/3/3 | 663/884 | 0 | 1.000 | 20.0 / 31.1 / 48.8 |
| Stress | 1.0 | 3 | 72 | +16.10% | +6.64% | 6.70 | 0.20% | 1.63% | 71.5x | +5,004.75 | 115.38 | 6/6/2 | 505/884 | -2 | 1.000 | 23.0 / 34.9 / 42.0 |
| Stress | 1.5 | 3 | 72 | +9.22% | +3.80% | 5.51 | 0.09% | 1.17% | 108.0x | +2,842.79 | 69.51 | 4/4/0 | 649/884 | 0 | 1.000 | 28.2 / 38.4 / 33.4 |

All `H_min = 24` configs with `k >= 1.5` stayed 100% flat (884/884 days)
because `F_72h * (24/72) >= 1.5 * 22.6 bps` requires `F_72h >= 101.7 bps`
(about 123% APR).

**Machine-checked gate note (added after this measurement in `ec48352`).**
`PmBacktestReport::evaluate_gates` and `pm_carry_batch` now emit `PmGateVerdict`
(`PASS` or `FAIL(...)`) against `PmGatePolicy::prereg_dev_headline()`. Under
that check, the Headline `k=1.0, p=3` row (`LowF = -1 bps`) fails with
`FAIL(G4_LOW_FUNDING_NEGATIVE)`. Against the observed Dev diagnostic count
(`trial_count_total = 30`), it also fails `TRIAL_BUDGET_EXCEEDED` when
`with_max_trials(13)` is applied. That behavior is verified by
`pm_gate_verdict_fails_past_dev_draft_k1_p3_on_g4_and_trial_budget` in
`crates/backtest/tests/pm_carry_backtest.rs`.

## 3. Post-hoc hurdle diagnostic for the 6.7% APR ceiling

Binance's default positive funding rate is
`+1 bp / 8h = +9 bps / 72h (+10.95% APR)`. A threshold of `k = 1.0`
(`22.6 bps / 72h`, about 27.5% APR) kept the strategy flat in 0% USDT for 57%
to 73% of all days. The table below tests lower 72h entry hurdles
(`k in {0.35, 0.50, 0.70}`) and persistence `p in {3, 6}` at Headline cost
(`H_min = 72`, same 884-day Dev window):

| Label | `k` | `p` | `H_min` | Net % | APR % | Ann Sharpe | Daily MDD | Min MDD | Min `uniMMR` | Funding (USDT) | Fees (USDT) | Entries, exits, timeouts | Flat / 884d | LowF (bps) | BTC, ETH, SOL % |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- | --- | ---: | --- |
| Post-hoc | 0.35 | 3 | 72 | +28.98% | +11.96% | 7.75 | 0.39% | 2.44% | 40.9x | +9,299.47 | 424.97 | 21/21/2 | 187/884 | +25 | 24.7 / 28.5 / 46.8 |
| Post-hoc | 0.35 | 6 | 72 | +38.86% | +16.04% | 9.01 | 0.56% | 2.44% | 38.9x | +12,040.60 | 250.61 | 13/10/1 | 71/884 | +98 | 21.0 / 23.8 / 55.2 |
| Post-hoc | 0.50 | 3 | 72 | +21.51% | +8.88% | 7.07 | 0.18% | 2.05% | 52.6x | +6,630.78 | 161.05 | 8/8/1 | 435/884 | -2 | 22.7 / 30.5 / 46.8 |
| Post-hoc | 0.50 | 6 | 72 | +29.44% | +12.15% | 8.44 | 0.45% | 2.05% | 52.6x | +9,037.98 | 125.38 | 6/5/1 | 149/884 | +68 | 20.4 / 26.0 / 53.6 |
| Post-hoc | 0.70 | 3 | 72 | +17.80% | +7.34% | 7.02 | 0.22% | 1.70% | 67.5x | +5,533.23 | 134.85 | 7/7/0 | 479/884 | -3 | 25.9 / 31.5 / 42.6 |
| Post-hoc | 0.70 | 6 | 72 | +24.02% | +9.91% | 8.45 | 0.36% | 1.70% | 67.5x | +7,428.44 | 99.73 | 5/4/1 | 193/884 | +56 | 23.8 / 27.3 / 48.9 |

## 4. Known modeling limits before holdout and shadow live

Three modeling limits apply to the results in Sections 2 and 3:

- **Post-hoc selection risk.** `k=0.35, p=6` was discovered on Dev. Freeze it
  in a revised protocol file before opening the untouched Holdout
  (`2025-10-01..present`) once.
- **UM sub-wallet borrow interest (updated after measurement).** At measurement
  commit `d66d15a5`, `crates/backtest/src/pm_carry/sim.rs` called unified
  `accrue_negative_usdt_interest` and reported `0.00 USDT` interest. Commit
  `a74a615` deleted `accrue_negative_usdt_interest` and wired
  `crates/backtest/src/pm_carry/sim.rs` to
  `PmCarryLedger::accrue_subwallet_interest` with
  `PmCostModel.um_free_threshold = Cash(0)`. Re-run this Dev grid at current
  HEAD before freezing a revised preregistration so the results include UM
  sub-wallet negative-balance interest during rallies.
- **Live post-only fill probability.** Strict trade-through on 1m bars can
  overstate post-only maker fills. Milestone 3 Shadow Live on the personal
  Linux host must measure real maker fill rates and spreads.

## 5. Post-`a74a615` Sub-Wallet Borrow Interest Re-Measurement (2026-12-16, `20,000 USDT`)

Commit `a74a615` wired `PmCarryLedger::accrue_subwallet_interest` with
`um_free_threshold = Cash(0)` and no CM-to-UM USDT transfer in
`crates/backtest/src/pm_carry/sim.rs`. Re-running the same 884-day Dev window
(`--warmup-from 2023-04-01 --from 2023-05-01 --to 2025-09-30`, Headline cost,
`20,000 USDT`) invalidated the pre-`a74a615` tables in Sections 2 and 3. All four
tested configs failed `PmGateVerdict`:

| `k` | `p` | `H_min` | Net % | APR % | Ann Sharpe | Daily MDD | LowF (bps) | Funding (USDT) | Fees (USDT) | Sub-wallet Interest (USDT) | Flat / 884d | Machine Verdict |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| 1.0 | 3 | 72 | -7.73% | -3.19% | -3.62 | 15.61% | -652 | +2,777.94 | 43.09 | 4,277.84 | 615/884 | `FAIL(NON_POSITIVE_NET_RETURN,G1,G2,G3,G4)` |
| 1.5 | 3 | 72 | +2.32% | +0.95% | +1.53 | 4.33% | -170 | +1,887.84 | 45.67 | 1,389.09 | 649/884 | `FAIL(G4_LOW_FUNDING_NEGATIVE)` |
| 0.50 | 6 | 72 | -11.22% | -4.63% | -3.66 | 20.56% | -1,071 | +5,295.28 | 63.66 | 7,418.45 | 432/884 | `FAIL(NON_POSITIVE_NET_RETURN,G1,G2,G3,G4,G6)` |
| 0.35 | 6 | 72 | -17.36% | -7.16% | -5.18 | 27.63% | -1,323 | +5,641.82 | 98.00 | 8,952.20 | 422/884 | `FAIL(NON_POSITIVE_NET_RETURN,G1,G2,G3,G4)` |

**Observed model driver (uncalibrated bound).** This run assumed
`um_free_threshold = Cash(0)`, a flat `0.00002283/hr` (about 20% APR) borrow
rate, and no CM-to-UM USDT transfer in `crates/backtest/src/pm_carry/sim.rs`.
Unrealized perp short losses during the 2023 to 2025 bull rallies pushed
`um_effective_usdt` deeply negative. Those deficits accrued sub-wallet borrow
interest equal to 73.6% (`k=1.5`) to 158.7% (`k=0.35`) of cumulative funding
income.

## 6. Auto-repay, VIP 0, and `min_entry_basis_bps >= 0` parity evaluation (2026-12-16, `20,000 USDT`)

Three model updates followed Section 5. First,
`PmCarryLedger::auto_repay_subwallets()` wired Binance PM Auto-Repay and Fund
Auto-Collection before interest accrual. Second, Headline used
`PmInterestBasis::RealizedWalletOnly` with the VIP 0 `1,000 USDT` free band,
while Stress kept `IncludeUnrealizedUmPnl`, a `0 USDT` band, and 5 bps
slippage. Third, `min_entry_basis_bps = 0` was unified across
`crates/backtest/src/pm_carry/sim.rs` and
`crates/backtest/src/pm_carry/paper/mod.rs`.

Re-running the 884-day Dev window
(`--warmup-from 2023-04-01 --from 2023-05-01 --to 2025-09-30`, persistent log
`data/dev_eval_2023_2025/trials.jsonl`, cumulative `N = 25..30`, reports in
`data/dev_eval_2023_2025/reports-pm-autorepay/`) produced these results:

| Cost | `k` | `p` | `H_min` | Net % | APR % | Ann Sharpe | Daily MDD | Min MDD | LowF (bps) | DSR (`N`) | Funding (USDT) | Fees (USDT) | Interest (USDT) | Flat / 884d | Machine Verdict |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| Headline | 1.0 | 3 | 72 | +16.22% | +6.69% | 6.78 | 0.16% | 1.63% | -1 | 1.000 (25) | +3,334.11 | 76.84 | 0.00 | 505/884 | `FAIL(G4_LOW_FUNDING_NEGATIVE)` |
| Headline | 1.5 | 3 | 72 | +9.27% | +3.82% | 5.58 | 0.08% | 1.16% | 0 | 1.000 (26) | +1,888.57 | 46.07 | 0.00 | 649/884 | `PASS` |
| Stress | 1.5 | 3 | 72 | +7.16% | +2.95% | 4.82 | 0.16% | 1.19% | 0 | 1.000 (29) | +1,888.57 | 46.07 | 407.03 | 649/884 | `PASS` |
| Headline | 0.50 | 6 | 72 | +29.39% | +12.13% | 8.44 | 0.45% | 2.04% | +68 | 1.000 (27) | +6,015.00 | 83.47 | 0.00 | 149/884 | `PASS` |
| Headline | 0.35 | 6 | 72 | +37.63% | +15.53% | 8.61 | 0.57% | 2.47% | +82 | 1.000 (28) | +7,797.21 | 152.34 | 0.00 | 107/884 | `PASS` |
| Stress | 0.35 | 6 | 72 | +7.61% | +3.14% | 2.33 | 5.40% | 6.37% | -241 | 0.989 (30) | +5,667.04 | 101.02 | 3,895.55 | 447/884 | `FAIL(G2,G4)` (positive G5) |

Section 5's negative returns stemmed from two model omissions. Missing CM-to-UM
Auto-Repay left realized post-rally UM deficits paying 20% APR indefinitely
even while flat in CM cash. The model also charged 20% APR on unrealized UM
PnL. Under Binance PM's Auto-Repay and VIP 0 `1,000 USDT` realized-wallet rule,
`k=0.35, p=6, H=72, basis>=0` achieved `+15.53%` net APR, passed all Dev
Headline gates (`PASS`), and remained `+7.61%` positive under extreme Stress.
Holdout (`2025-10-01..present`) remains locked until a revised `-r2`
preregistration is frozen and explicitly approved.

## 7. Post-PR-#55 re-measurement (2026-12-17, commit `d5333de`, `20,000 USDT`)

PR `#55` (`d5333de`) hardened sub-wallet interest accrual, switched low-funding
regime return to compounded equity, and added all 10 `strategy` fields and all 7
`costs` fields to `pm_carry_batch` report JSON. Historical rows in Sections 2,
3, 5, and 6 remain unchanged above.

Re-running the frozen `PM1-r2` policy (`k = 0.35`, `p = 6`, `H_min = 72`,
`min_entry_basis_bps = 0`, `20,000 USDT`) on the same 884-day Dev window
(`--warmup-from 2023-04-01 --from 2023-05-01 --to 2025-09-30`) logged one
persisted Headline run to `data/dev_eval_2023_2025/trials.jsonl` (`N = 31`,
report
`data/dev_eval_2023_2025/reports-pm-post55/pm1-094a5bdb6058-2023-05-01-2025-09-30-a3.json`)
and verified Stress at the same commit:

| Cost | `k` | `p` | `H_min` | Net % | APR % | Ann Sharpe | Daily MDD | Min MDD | LowF (bps) | DSR (`N`) | Funding (USDT) | Fees (USDT) | Interest (USDT) | Flat / 884d | Machine Verdict |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| Headline | 0.35 | 6 | 72 | +37.63% | +15.54% | 8.61 | 0.58% | 2.47% | +82 | 1.000 (31) | +7,797.21 | 152.34 | 0.54 | 107/884 | `PASS` |
| Stress | 0.35 | 6 | 72 | +7.61% | +3.14% | 2.33 | 5.41% | 6.37% | -239 | 0.988 (32, unpersisted) | +5,667.04 | 101.02 | 3,896.30 | 447/884 | `FAIL(G2,G4)` (positive G5) |

The post-PR-#55 Headline report passes `pm_paper_live --from-passing-report`
with provenance `VERIFIED_PASS:5d7b1ef34455`. Pre-PR-#55 reports in
`reports-pm-autorepay/` fail that check because they omit
`strategy.trailing_funding_window_hours` and the `costs` block.
