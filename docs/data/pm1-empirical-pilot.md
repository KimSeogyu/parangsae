# PM1 multi-symbol carry empirical pilot on 2024 Binance Vision data (PR-06b)

| Field | Value |
| --- | --- |
| Classification | `PILOT_DIAGNOSTIC_NOT_FROZEN_PREREG` |
| Status | `ISSUES` (pipeline blockers found before 5-year backfill) |
| Date | 2026-12-16 (UTC) |
| Base commit | `f512be6d505ded3c94b925de64e4666680b73f09` |
| Structured output | `research/runs/pm1-pilot-2024/summary.json` (git history `0cd5712`) |

The compiled `parangsae-collect` and `pm_carry_batch` release binaries ran
cleanly on Window A (2024-03 high-funding bull regime) and on gap-free
sub-windows of Window B (2024-08 low-funding chop regime). In Window A, the
baseline config earned +3.32% over 34 days (+35.64% simple APR) at headline
cost and +3.30% at stress cost. In Window B, all gap-free runs stayed 100% flat
(0.00% return, 0 entries).

Full Window B runs aborted on a real 2-minute Binance Vision `mark-price-kline`
source absence on 2024-08-12 across all three symbols. `parangsae-collect verify`
exited with status 0 and reported `gaps=0` despite three unallowlisted kline
gaps on disk. Both pipeline bugs blocked the 5-year Dev backfill at commit
`f512be6d`.

This 2-month diagnostic run did not freeze
[2026-12-16-pm-multisymbol-carry.md](../../research/prereg/2026-12-16-pm-multisymbol-carry.md),
did not modify `research/trials.jsonl`, did not touch the 2025-10-01 holdout,
and is not statistical promotion evidence.

> **Post-pilot resolution status (2026-12-16).** The measurements below remain
> preserved as recorded at commit `f512be6d`. Every diagnostic item in Section 4
> (`PM-PILOT-01` through `PM-PILOT-05`) was resolved on `main` across commits
> `a0c1ce6` through `ec48352`. Those changes wired certified
> `--mark-absence-csv` and `--overlay` flags in `pm_carry_batch` and added
> `verify_kline_partition_gaps` plus 3 `--monthly-only` tests in `a7df775`.
> They also added 30-day trailing median `basket_low_funding` with
> `--warmup-from`, equal-slot allocation (`1 / n_universe`), single-path
> sub-wallet borrow interest (`accrue_subwallet_interest` in `a74a615`), and
> distinct `run_id` counting in `trial_count_total`.

## 1. Scope and fixed setup

All runs used the compiled release binaries from commit
`f512be6d505ded3c94b925de64e4666680b73f09` against public `data.binance.vision`
archives downloaded into `/tmp/parangsae-pm1-pilot/data` (deleted after the
pilot). Every `pm_carry_batch` invocation wrote to a throwaway trial ledger at
`/tmp/parangsae-pm1-pilot/pilot_trials_full.jsonl`. That ledger recorded 48
lines across 24 invocations (22 `RunFinished` and 2 `RunAborted`). Production
`research/trials.jsonl` remained untouched.

The pilot held these constants fixed across all runs:

- The core universe contains `BTCUSDT`, `ETHUSDT`, and `SOLUSDT` (3 symbols).
  `PmUniverse::default_large_cap_whitelist()` applied conservative rules with an
  extra 500 bps collateral haircut (`crates/backtest/src/pm_carry/sim.rs`, line
  40 at commit `f512be6d`). Effective collateral ratios were 90% BTC, 90% ETH,
  and 85% SOL, with maintenance margins of 40 bps BTC, 50 bps ETH, and 75 bps
  SOL.
- Initial capital is `30,000 USDT` (`3_000_000_000_000` ticks at scale `10^8`,
  about 40M KRW).
- Strategy pins are a 72-hour trailing funding window, a 35% per-symbol cap, a
  15% USDT buffer, a 600-second post-only maker slice timeout, no pyramiding,
  and no same-settlement re-entry.
- Cost pins are a 1.8 bps perp maker fee, a 7.5 bps spot taker fee, and 2 bps
  headline versus 5 bps stress spot taker slippage (`C_rt = 22.6 bps` headline,
  `28.6 bps` stress). The negative-USDT hourly borrow rate is `0.00002283`
  (about 20.0% APR).
- Causal rules set 1m bar availability to `close + 1 ms` and funding
  availability to `max(stored, settlement + 60 s)`. Maker fills require strict
  trade-through on a later 1m bar, and spot hedge fills occur at the next 1m
  open plus slippage. No fees, funding, or slippage were dropped.
- The prereg draft reference is
  [2026-12-16-pm-multisymbol-carry.md](../../research/prereg/2026-12-16-pm-multisymbol-carry.md)
  (`sha256=cfea9b9bc36453d4cff3ca6da8609e2e19e5cebe09e8feb4233d606677d0980a`,
  status `DRAFT_PRE_OUTCOME_UNFROZEN`).

The pilot used these build, ingest, verify, and representative backtest
commands:

```bash
sto-heavy -- cargo build --release \
	-p parangsae-collector --bin parangsae-collect \
	-p parangsae-backtest --bin pm_carry_batch

for ds in funding-rate um-kline spot-kline mark-price-kline; do
	target/release/parangsae-collect vision --dataset "$ds" \
		--symbol BTCUSDT --symbol ETHUSDT --symbol SOLUSDT \
		--from 2024-02-27 --to 2024-03-31 --data-dir /tmp/parangsae-pm1-pilot/data
	target/release/parangsae-collect vision --dataset "$ds" \
		--symbol BTCUSDT --symbol ETHUSDT --symbol SOLUSDT \
		--from 2024-07-29 --to 2024-08-31 --data-dir /tmp/parangsae-pm1-pilot/data
done

target/release/parangsae-collect verify --data-dir /tmp/parangsae-pm1-pilot/data

target/release/pm_carry_batch \
	--symbols BTCUSDT,ETHUSDT,SOLUSDT --from 2024-02-27 --to 2024-03-31 \
	--data-dir /tmp/parangsae-pm1-pilot/data \
	--prereg research/prereg/2026-12-16-pm-multisymbol-carry.md \
	--trials-log /tmp/parangsae-pm1-pilot/pilot_trials_full.jsonl \
	--out-dir /tmp/parangsae-pm1-pilot/out_full \
	--entry-multiple-bps 15000 --exit-persistence 3 --min-hold-hours 72 \
	--initial-usdt 30000 --attempt 1
```

## 2. Observed ingest, verify, and market regime data

Both windows span 34 inclusive UTC days (31 target days plus 3 days for the
72-hour funding lookback, because February 2024 had 29 days). Each clean 34-day
kline window has `34 * 1,440 = 48,960` 1m bars per symbol across 36 archives
(34 daily plus 2 monthly). Each clean 34-day funding window has `34 * 3 = 102`
settlements per symbol on an 8-hour cadence across 2 monthly archives. Total
disk size before deletion was 167 MB across 660 manifest archives
(`3 symbols * (3 * 36 + 2) * 2 windows`).

| Window | Dates (inclusive) | Dataset | Exit | Rows inserted of expected (per symbol) | Rows unchanged (per symbol) | Gaps (per symbol) | Conflicts | Faults | Archives (per symbol) | Wall time |
| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| A | `2024-02-27..2024-03-31` (34d) | `funding-rate` | 0 | 102 / 102 | 0 | 0 | 0 | 0 | 2 | 3 s |
| A | `2024-02-27..2024-03-31` (34d) | `um-kline` | 0 | 48,960 / 48,960 | 48,960 | 0 | 0 | 0 | 36 | 65 s |
| A | `2024-02-27..2024-03-31` (34d) | `spot-kline` | 0 | 48,960 / 48,960 | 48,960 | 0 | 0 | 0 | 36 | 70 s |
| A | `2024-02-27..2024-03-31` (34d) | `mark-price-kline` | 0 | 48,960 / 48,960 | 48,960 | 0 | 0 | 0 | 36 | 67 s |
| B | `2024-07-29..2024-08-31` (34d) | `funding-rate` | 0 | 102 / 102 | 0 | 0 | 0 | 0 | 2 | 2 s |
| B | `2024-07-29..2024-08-31` (34d) | `um-kline` | 0 | 48,960 / 48,960 | 48,960 | 0 | 0 | 0 | 36 | 66 s |
| B | `2024-07-29..2024-08-31` (34d) | `spot-kline` | 0 | 48,960 / 48,960 | 48,960 | 0 | 0 | 0 | 36 | 67 s |
| B | `2024-07-29..2024-08-31` (34d) | `mark-price-kline` | 1 | 48,958 / 48,960 | 48,958 | 1 | 0 | 0 | 36 | 67 s |

Window B `mark-price-kline` reported this fault for all three symbols:

```text
first_fault=grid missing slots 1723456920000000..=1723456980000000
```

Those timestamps are `2024-08-12 10:02:00 UTC` and `2024-08-12 10:03:00 UTC`.
Direct inspection of the raw Binance Vision daily (`*-1m-2024-08-12.zip`) and
monthly (`*-1m-2024-08.zip`) archives confirmed that `markPriceKlines` has
1,438 rows on 2024-08-12 for `BTCUSDT`, `ETHUSDT`, and `SOLUSDT`. At
`10:01:00 UTC`, those symbols had truncated sample counts of 24, 18, and 20. Both `um-kline`
and `spot-kline` contain all 1,440 minutes (for example, `BTCUSDT` `um-kline`
recorded 2,034 and 1,875 trades during those two minutes). This matches the
2-minute `known_source_absence` cataloged for `BTCUSDT` in
[coverage-exclusions.csv](coverage-exclusions.csv).

Full verification on the data directory exited with status 0 in 5 s:

```text
verify rows_inserted=0 rows_unchanged=0 gaps=0 allowlisted_gaps=0 conflicts=0 faults=0 quarantined=0 archives=660 symbols=all, datasets=all, days=all, archives=660/660 in scope
```

Filtered verification on the known gap partition
(`--dataset mark-price-kline --symbol BTCUSDT --from 2024-08-12 --to 2024-08-12`)
also exited with status 0:

```text
verify rows_inserted=0 rows_unchanged=0 gaps=0 allowlisted_gaps=0 conflicts=0 faults=0 quarantined=0 archives=2 symbols=BTCUSDT, datasets=mark-price-kline, days=2024-08-12..2024-08-12, archives=2/660 in scope
```

The table below reports underlying market regimes measured directly from the
raw Vision CSV archives (`N = 102` funding settlements per symbol per 34-day
window, 8-hour cadence):

| Window | Symbol | Spot open to close (USDT) | Spot move | Nonpositive settlements | Sum funding (bps) | Mean funding (bps/8h) | Simple funding APR | Min and max funding (bps) | Max 72h sum (bps) |
| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| A (34d) | `BTCUSDT` | 54,476.48 to 71,280.01 | +30.85% | 0 / 102 | 357.53 | 3.505 | 38.38% | 1.000 / 8.815 | 57.59 |
| A (34d) | `ETHUSDT` | 3,175.95 to 3,645.29 | +14.78% | 0 / 102 | 366.78 | 3.596 | 39.38% | 1.000 / 10.172 | 56.15 |
| A (34d) | `SOLUSDT` | 109.90 to 202.45 | +84.21% | 0 / 102 | 451.92 | 4.431 | 48.51% | 1.000 / 11.926 | 77.35 |
| B (34d) | `BTCUSDT` | 68,249.88 to 58,973.99 | -13.59% | 37 / 102 | 17.58 | 0.172 | 1.89% | -1.123 / 1.000 | 9.22 |
| B (34d) | `ETHUSDT` | 3,270.16 to 2,513.01 | -23.15% | 33 / 102 | 23.59 | 0.231 | 2.53% | -1.067 / 1.000 | 9.82 |
| B (34d) | `SOLUSDT` | 184.91 to 135.35 | -26.80% | 32 / 102 | 25.55 | 0.251 | 2.74% | -1.029 / 1.000 | 8.94 |

## 3. Observed `pm_carry_batch` results

Each 34-day, 3-symbol 1m simulation ran in 214 to 242 ms (wall clock) in
release mode. The 14-day and 19-day sub-windows ran in 92 to 125 ms. Every run
used `initial_usdt = 30,000 USDT` and carries the label
`PILOT_DIAGNOSTIC_NOT_FROZEN_PREREG`.

### 3.1 Portfolio summary across Window A and Window B

| Window (days, 1m bars per sym) | Config (`k`, `p`, `H_min`) | Cost | Outcome | Net return (bps, %) | Simple APR | Daily and annual Sharpe | Daily and min MDD | Min `uniMMR` | Funding net (USDT) | Fees paid (USDT) | Interest (USDT) | Slippage plus basis MTM (USDT) | Entries, exits, timeouts | Flat and low-fund days |
| --- | --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| A 34d (`2024-02-27..03-31`, 48,960) | `k=1.5`, `p=3`, `H=72` | Headline | Finished | +332 / +3.32% | +35.64% | 1.42 / 27.19 | 0.04% / 0.80% | 129.94x | +1,056.48 | 23.64 | 0.00 | -36.34 | 3 / 0 / 1 | 2 / 1 |
| A 34d (`2024-02-27..03-31`, 48,960) | `k=1.5`, `p=3`, `H=72` | Stress | Finished | +330 / +3.30% | +35.42% | 1.38 / 26.35 | 0.07% / 0.80% | 129.91x | +1,056.48 | 23.64 | 0.00 | -43.97 | 3 / 0 / 1 | 2 / 1 |
| A 34d (`2024-02-27..03-31`, 48,960) | `k=1.0`, `p=3`, `H=72` | Headline | Finished | +362 / +3.62% | +38.86% | 1.18 / 22.48 | 0.21% / 0.83% | 119.98x | +1,159.30 | 23.68 | 0.00 | -50.85 | 3 / 0 / 1 | 1 / 1 |
| A 34d (`2024-02-27..03-31`, 48,960) | `k=1.0`, `p=3`, `H=72` | Stress | Finished | +359 / +3.59% | +38.53% | 1.13 / 21.65 | 0.23% / 0.83% | 119.96x | +1,159.17 | 23.68 | 0.00 | -58.49 | 3 / 0 / 1 | 1 / 1 |
| A 34d (`2024-02-27..03-31`, 48,960) | `k=2.0`, `p=3`, `H=72` | Headline | Finished | +308 / +3.08% | +33.06% | 1.21 / 23.13 | 0.15% / 0.80% | 133.85x | +1,012.60 | 23.68 | 0.00 | -64.64 | 3 / 0 / 3 | 2 / 1 |
| A 34d (`2024-02-27..03-31`, 48,960) | `k=2.0`, `p=3`, `H=72` | Stress | Finished | +306 / +3.06% | +32.85% | 1.18 / 22.61 | 0.16% / 0.80% | 133.82x | +1,012.48 | 23.68 | 0.00 | -72.28 | 3 / 0 / 3 | 2 / 1 |
| A 31d (`2024-03-01..03-31`, 44,640) | `k=1.5`, `p=3`, `H=72` | Headline | Finished | +289 / +2.89% | +34.02% | 1.28 / 24.52 | 0.11% / 0.80% | 131.97x | +922.24 | 23.63 | 0.00 | -32.93 | 3 / 0 / 0 | 1 / 1 |
| A 31d (`2024-03-01..03-31`, 44,640) | `k=1.5`, `p=3`, `H=72` | Stress | Finished | +286 / +2.86% | +33.67% | 1.25 / 23.87 | 0.12% / 0.80% | 131.94x | +922.14 | 23.63 | 0.00 | -40.55 | 3 / 0 / 0 | 1 / 1 |
| B full 34d (`2024-07-29..08-31`) | `k=1.5`, `p=3`, `H=72` | Headline | Aborted | N/A | N/A | N/A | N/A | N/A | N/A | N/A | N/A | N/A | N/A | N/A |
| B full 31d (`2024-08-01..08-31`) | `k=1.5`, `p=3`, `H=72` | Headline | Aborted | N/A | N/A | N/A | N/A | N/A | N/A | N/A | N/A | N/A | N/A | N/A |
| B-pre 14d (`2024-07-29..08-11`, 20,160) | `k in {1.0, 1.5, 2.0}`, `p=3`, `H=72` (plus `k=1.0, p=1, H=24`) | Headline and Stress (7 runs) | Finished | 0 / 0.00% | 0.00% | undef | 0.00% / 0.00% | undef | 0.00 | 0.00 | 0.00 | 0.00 | 0 / 0 / 0 | 14 / 3 |
| B-post 19d (`2024-08-13..08-31`, 27,360) | `k in {1.0, 1.5, 2.0}`, `p=3`, `H=72` (plus `k=1.0, p=1, H=24`) | Headline and Stress (7 runs) | Finished | 0 / 0.00% | 0.00% | undef | 0.00% / 0.00% | undef | 0.00 | 0.00 | 0.00 | 0.00 | 0 / 0 / 0 | 19 / 8 |

`pilot_trials_full.jsonl` recorded these exact abort messages:

- For `2024-07-29..=2024-08-31`, `run pm1-0a534d2cacfd-2024-07-29-2024-08-31-a3 aborted: BTCUSDT bars are not aligned at row 48960`.
- For `2024-08-01..=2024-08-31`, `run pm1-0a534d2cacfd-2024-08-01-2024-08-31-a4 aborted: BTCUSDT bars are not aligned at row 44640`.

### 3.2 Per-symbol breakdown on Window A (2024-03 bull regime)

| Run (`p=3`, `H_min=72`) | `BTCUSDT` funding (USDT, share) | `ETHUSDT` funding (USDT, share) | `SOLUSDT` funding (USDT, share) | `BTCUSDT` fees (USDT) | `ETHUSDT` fees (USDT) | `SOLUSDT` fees (USDT) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| A 34d `k=1.5` Headline | +256.84 (24.31%) | +261.96 (24.80%) | +537.69 (50.89%) | 6.96 | 7.00 | 9.68 |
| A 34d `k=1.5` Stress | +256.84 (24.31%) | +261.96 (24.80%) | +537.69 (50.89%) | 6.96 | 7.00 | 9.68 |
| A 34d `k=1.0` Headline | +269.92 (23.28%) | +275.94 (23.80%) | +613.43 (52.91%) | 6.99 | 6.99 | 9.70 |
| A 34d `k=1.0` Stress | +269.92 (23.29%) | +275.82 (23.79%) | +613.43 (52.92%) | 6.99 | 6.99 | 9.70 |
| A 34d `k=2.0` Headline | +257.05 (25.38%) | +259.69 (25.64%) | +495.86 (48.97%) | 6.98 | 6.98 | 9.71 |
| A 34d `k=2.0` Stress | +257.05 (25.39%) | +259.57 (25.64%) | +495.86 (48.98%) | 6.98 | 6.98 | 9.72 |
| A 31d `k=1.5` Headline | +230.12 (24.95%) | +234.40 (25.42%) | +457.72 (49.63%) | 6.95 | 7.00 | 9.68 |
| A 31d `k=1.5` Stress | +230.12 (24.96%) | +234.29 (25.41%) | +457.72 (49.64%) | 6.95 | 7.00 | 9.68 |

### 3.3 Accounting and numerical checks for the reported figures

1. **Window A annual Sharpe of 22 to 27.** Across 34 days with 3 entries, 0
   exits, and 0 nonpositive funding settlements, equity rose almost
   monotonically every day (`daily_sharpe = 1.4234`,
   `1.4234 * sqrt(365) = 27.19`). This sample covers one bull regime with
   `T = 34` days and zero regime exits, so it is not an estimate of multi-year
   Sharpe.
2. **Gap of 36.34 USDT between `net_pnl_usdt` and `funding - fees` in A 34d `k=1.5` Headline.**
   `final_equity - initial_usdt` equals `+996.50 USDT`, while
   `1,056.48 - 23.64 = +1,032.84 USDT`. Two items excluded from `fees_paid`
   explain the `-36.34 USDT` gap. Entry taker slippage (about 2 bps on about
   25,415 USDT of spot buys) cost about 5.08 USDT. Open spot-perp basis drift
   from entry fill to the 2024-03-31 23:59 UTC mark-to-market close accounted
   for about 31.26 USDT. Under Stress (5 bps slippage, or +3 bps extra on about
   25,415 USDT), the residual shifted by `-7.63 USDT` (from `-36.34` to
   `-43.97 USDT`), matching `25,415 * 0.0003 = 7.62 USDT`.
3. **Drop of 0.13 USDT in `ETHUSDT` funding under Stress at `k=1.0`.** In
   `k=1.0`, SOL entered first. Higher entry slippage (+3 bps) on SOL reduced
   remaining `usdt_balance` by about 3.1 USDT. That reduction lowered
   `spendable` for the later BTC and ETH entries and floored ETH's quantized
   `entry_qty` down by one lot step (`0.001 ETH`).
4. **Window B stayed 100% flat across all 14 gap-free runs.** Even at the
   loosest grid point (`k=1.0`, `H_min=72`), entry requires 72-hour trailing
   funding of at least `1.0 * 22.6 = 22.6 bps` (`67.8 bps` at `H_min=24`).
   Maximum 72-hour trailing funding in August 2024 peaked at 9.22 bps (BTC),
   9.82 bps (ETH), and 8.94 bps (SOL). The hysteresis gate prevented churn
   during the August 5 crash and summer chop, recording 0 bps return and 0 fees.
5. **`min_uni_mmr` stayed near 120x to 134x.** At about 85% capital deployment
   (about 25,500 USDT across 3 symbols), weighted maintenance margin started
   near 140 USDT (about 0.55%). It rose toward about 210 USDT as SOL (+84%) and
   BTC (+31%) rallied. Hedged adjusted equity stayed near about 27,000 USDT
   after the 5% extra spot collateral haircut (`27,000 / 210`, about 129x).
6. **Intraday minute MDD (80 bps) is 20x daily MDD (4 bps) in A 34d `k=1.5`.**
   Transient intraday basis widening between spot close and perp mark close
   during March volatility produced up to 0.80% mark-to-market drawdown. That
   drawdown mean-reverted before the 00:00 UTC daily equity snapshot.

## 4. Real-data pipeline and modeling diagnostics

All file line numbers in this section refer to commit `f512be6d`.

### PM-PILOT-01, `pm_carry_batch` aborts on known `mark-price-kline` absences (blocker)

- **Locations at commit `f512be6d`.** `crates/backtest/src/pm_carry/mod.rs`
  lines 247 to 266 and `crates/backtest/src/pm_carry/sim.rs` lines 297 to 302.
  Compare `crates/backtest/src/engine.rs` lines 1095 to 1120.
- **Observed failure.** Running `pm_carry_batch` over
  `2024-07-29..2024-08-31` or `2024-08-01..2024-08-31` wrote `RunAborted` with
  `BTCUSDT bars are not aligned at row 48960` (and `44640`). `mark.len()` was
  48,958 (and 44,638), whereas `perp.len()` and `spot.len()` were 48,960 (and
  44,640) because of the 2024-08-12 10:02 to 10:03 UTC Vision absence across
  all three symbols.
- **Root cause.** `crates/backtest/src/pm_carry/mod.rs` line 249 hardcoded
  `overlays: Vec::new()` and lacked a `MarkAbsence` carry-forward path. By
  contrast, `crates/backtest/src/engine.rs` lines 1095 to 1120 already carried
  the preceding mark across certified `known_source_absence` minutes such as
  2024-08-12 10:02 to 10:03 UTC. Also, `check_tapes` in `sim.rs` lines 297 to
  302 reported `index: n` (the total tape length) instead of the first
  misaligned bar index, so the error hid the gap date.
- **Impact.** A 5-year backfill (`2020-12-18..2025-09-30`) covers 2024-08-12
  and other Vision mark-price holes or monthly versus daily conflict days such
  as 2023-11-10. Running frozen Dev trials without certified `MarkAbsence`
  carry and overlay CLI wiring would burn DSR trial counts on `RunAborted`.

### PM-PILOT-02, `parangsae-collect verify` exits 0 on unallowlisted kline gaps (high)

- **Locations at commit `f512be6d`.** `crates/collector/src/run.rs` lines 1456
  to 1517 and 1608 to 1682. Compare lines 1695 to 1716.
- **Observed failure.** `parangsae-collect vision` exited with status 1 and
  wrote `gaps/mark-price-kline/symbol={BTCUSDT,ETHUSDT,SOLUSDT}/date=2024-08-12/part.parquet`.
  Both full `parangsae-collect verify --data-dir /tmp/parangsae-pm1-pilot/data`
  (660 archives) and filtered `verify` on `2024-08-12` (2 archives) exited with
  status 0 and reported `gaps=0 faults=0`.
- **Root cause.** `verify_funding_archive` (lines 1695 to 1716) recomputed
  `funding_window` gaps and compared them against `store::load_gaps`.
  `verify_kline_archive` (lines 1608 to 1682) checked only raw CSV to Parquet
  row equality and never called `kline_day_gaps` or checked stored `gaps/`
  partitions.
- **Impact.** An operator who trusts `parangsae-collect verify` exit 0 after a
  5-year multi-symbol backfill misses real kline grid gaps until backtests
  abort.

### PM-PILOT-03, `day.low_funding` drifts from Prereg section 8 Gate G4 (medium)

- **Locations at commit `f512be6d`.** `crates/backtest/src/pm_carry/sim.rs`
  lines 401 to 408 and 469 to 479, and
  [2026-12-16-pm-multisymbol-carry.md](../../research/prereg/2026-12-16-pm-multisymbol-carry.md)
  section 8.
- **Observed behavior.** `sim.rs` lines 469 to 479 marked `day.low_funding`
  when the 72-hour trailing visible basket sum was `<= 0`, instead of Prereg G4's
  trailing 30-day median annualized funding `< 5% APR`. Because `PmBatchRequest`
  had no separate `warmup_start`, day 0 opened at `00:00:00 UTC` with zero
  visible funding rows (`available = settlement + 60 s`). It evaluated `0 <= 0`
  and marked day 0 `low_funding = true` even in 38% to 49% APR March 2024. In
  August 2024 (1.89% to 2.74% APR, below 5% APR), only 3 of 14 B-pre days and
  8 of 19 B-post days were marked `low_funding`.

### PM-PILOT-04, first-mover 35% cap concentrates gross funding in `SOLUSDT` (medium)

- **Locations at commit `f512be6d`.** `crates/backtest/src/pm_carry/allocator.rs`
  lines 173 to 193.
- **Observed behavior.** In Window A `k=1.5` Headline, entry fees were
  `1.8 + 7.5 = 9.3 bps`. SOL paid `9.68 USDT` (about 10,406 USDT notional,
  34.7% of equity), BTC paid `6.96 USDT` (about 7,480 USDT, 24.9%), and ETH
  paid `7.00 USDT` (about 7,529 USDT, 25.1%). SOL crossed the entry hurdle
  first while `n_active = 1`, so `target_notional` gave SOL the full 35% cap.
  That left 50% (25% each) for BTC and ETH when they entered later. SOL also
  rallied +84.21% (which grew short mark notional) at 48.51% APR funding. As a
  result, SOL supplied 50.89% of gross funding at `k=1.5` and 52.91% at
  `k=1.0`, near Prereg Gate G6's 60% single-symbol limit.

### PM-PILOT-05, zero negative-USDT interest and physical-row `trial_count_total` (info)

- **Locations at commit `f512be6d`.** `crates/sim/src/pm_carry.rs` lines 260 to
  280 and `crates/backtest/src/pm_carry/metrics.rs` lines 172 to 180.
- **Observed behavior.** `total_interest_paid` was `0` across all 22 finished
  runs, even during March 2024's +84% SOL and +31% BTC rallies. `PmCarryLedger`
  tracked one unified `usdt_balance` starting with a 15% buffer (about 4,500
  USDT). Unrealized perp losses reduced `total_equity` and `adjusted_equity`
  (affecting `uniMMR`), not `usdt_balance`. With 0 exits and 0 negative funding
  settlements in Window A, `usdt_balance` only increased. Separately,
  `trial_count_total` counted every non-empty line in `trials.jsonl`
  (`RunStarted`, `RunFinished`, and `RunAborted`), so each completed run added
  2 to the count (`1, 3, 5, ...` during sequential runs).

## 5. Observed, inferred, and unknown

### Observed

- `parangsae-collect vision` ingested 660 archives (167 MB) across `BTCUSDT`,
  `ETHUSDT`, and `SOLUSDT` for both 34-day windows with 0 conflicts and 0 row
  faults. Seven of 8 invocations exited with status 0. Window B
  `mark-price-kline` exited with status 1 because of the 2-minute absence on
  2024-08-12 10:02 to 10:03 UTC across all three symbols.
- `parangsae-collect verify` exited with status 0 and reported `gaps=0` on the
  same directory, confirming a gap-checking blind spot in `verify_kline_archive`.
- `pm_carry_batch` completed 22 finished pilot runs (92 to 242 ms each) and 2
  aborted runs (full Window B 34d and 31d on 2024-08-12).
- On Window A (`2024-02-27..2024-03-31`, 34d, 30,000 USDT), `k=1.5, p=3, H=72`
  earned +332 bps (+996.50 USDT, +35.64% simple APR) at Headline cost and +330
  bps (+988.87 USDT, +35.42% simple APR) at Stress cost. Daily MDD was 0.04% to
  0.07%, minute MDD was 0.80%, `min_uni_mmr` was 129.9x, entries were 3, exits
  were 0, and borrow interest was 0 USDT.
- On gap-free Window B sub-windows (`2024-07-29..2024-08-11` 14d and
  `2024-08-13..2024-08-31` 19d), every tested config stayed 100% flat (0
  entries, 0 fees, 0 bps return).

### Inferred

- Both `PM-PILOT-01` (certified `MarkAbsence` carry-forward plus overlay CLI
  support in `pm_carry_batch`) and `PM-PILOT-02` (kline grid-gap checks in
  `verify_kline_archive`) needed fixes before the 5-year M1-2 backfill. Without
  those fixes, known Vision absences trigger `RunAborted` during Dev OOS runs.
- In a multi-year run with exits after large rallies, negative-USDT borrow
  interest can still occur in live Binance PM. Realized USD-M perp losses can
  sit in the UM sub-wallet before Cross Margin spot proceeds transfer. The
  single unified `usdt_balance` in commit `f512be6d` did not model sub-wallet
  transfer latency.

### Unknown

- Full 5-year (`2020-12-18..2025-09-30`) gap, conflict, and
  funding-interval-change profiles across `BTCUSDT`, `ETHUSDT`, `SOLUSDT`,
  `BNBUSDT`, and `XRPUSDT`.
- Multi-regime turnover, exit-timing drag, realized negative-USDT borrow
  interest during rally unwinds, and Gate G1 to G6 pass rates across bear,
  sideways, and crash-to-bull transitions.
- Real live maker fill probability on Binance `/papi/v1` (1m strict
  trade-through can overstate post-only fill rates, so Milestone 3 Shadow Live
  must measure it).
- Holdout (`2025-10-01..present`) behavior, which remains locked and untouched.
