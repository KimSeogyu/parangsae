# PM1 multi-symbol positive-funding carry protocol (r2)

Status: `FROZEN_APPROVED_ONE_SHOT_HOLDOUT`.
Human approval and Holdout launch grant: `2026-12-17T14:14:52Z` (operator granted freeze of `PM1-r2` and one-shot Headline plus Stress Holdout execution).
Protocol version: `PM1-2026-12-17-r2`.
Code commit pin: `9dfe60d` (PR `#57` on `main`, syncing `d5333de` PR `#55` and `c53553b` PR `#56`).
Repository path: `research/prereg/2026-12-17-pm1-multisymbol-carry-r2.md`.
Supersedes: `research/prereg/2026-12-16-pm-multisymbol-carry.md` (preserved unchanged, SHA-256 `cfea9b9bc36453d4cff3ca6da8609e2e19e5cebe09e8feb4233d606677d0980a`).
Dev outcomes seen before freezing: `docs/data/pm1-dev-2023-2025-evaluation.md` (`2023-05-01` to `2025-09-30` Dev window only).
Holdout window grant: `2025-10-01` through `2026-11-30` inclusive (`E = 2026-11-30`, 14 complete calendar months, `T = 426` scored Holdout days, 30-day causal warmup `2025-09-01` to `2025-09-30`). Binance Vision HTTP checks at freeze time returned `200` for `2026-11` and `404` for `2026-12` across all four datasets and all three core symbols.
Holdout status at freeze: untouched and absent from disk (`holdout_files=0`).

This revision closes every open decision from Section 11 of `2026-12-16-pm-multisymbol-carry.md`. The human approval on `2026-12-17T14:14:52Z` authorizes freezing this file (`chmod 444`) and running the one-shot Holdout (`Headline` and `Stress`, once each) on `2025-10-01` through `2026-11-30`. Freezing grants no API key or live-order authority.

The sealed H1 to H5 and C1 studies remain unchanged. `TS-PM2` (`research/prereg/2026-12-17-ts-pm2-tokenized-stock-carry.md`) remains a separate tokenized-equity protocol. Standalone `PM1-r2` Holdout scoring uses only the three core crypto symbols below.

## 1. Hypothesis and estimand

Hypothesis: on Binance Standard Portfolio Margin, a fixed 3-symbol large-cap crypto basket (`BTCUSDT`, `ETHUSDT`, `SOLUSDT`) of paid spot longs hedged by equal-quantity USD-M linear perpetual shorts, entered only when trailing 72-hour funding clears `0.35 * C_rt` with non-negative entry basis (`min_entry_basis_bps = 0`) and exited only after 72 hours minimum hold plus 6 consecutive nonpositive settlements, earns positive net return after fees, slippage, and sub-wallet borrow interest.

Estimand: daily 00:00 UTC net return of one continuous fixed-point Portfolio Margin account (`SCALE = 10^8`, no `f64`) running the single frozen policy (`k = 0.35`, `p = 6`, `H_min = 72`, `min_entry_basis_bps = 0`) at `0.85x` deployable capital (`15%` USDT buffer). The model evaluates Headline cost under Binance PM Auto-Repay plus VIP 0 `1,000 USDT` realized-wallet interest rules, and Stress cost under `5 bps` taker slippage plus `IncludeUnrealizedUmPnl` interest with a `0 USDT` free band.

Why the edge can exist: leveraged long demand on crypto perpetuals pays positive funding to short hedgers across most market regimes. The counterparty is the leveraged long who pays for leverage without holding spot collateral.

What falsifies the hypothesis on Holdout:

- Cumulative Headline Holdout net return at or below zero, or daily maximum drawdown above `5%` (Gate G7).
- Cumulative Stress Holdout net return at or below zero (Gate G5).
- Single-symbol funding concentration above `60%` of positive gross funding income (Gate G6).
- Live Shadow Live maker fill rates or entry basis costs that push realized round-trip cost above the `22.6 bps` Headline budget.

Scope is positive-funding carry only. There is no spot-borrow short, no negative-funding reverse carry, no cross-symbol rate ranking rotation, and no leverage beyond the 1:1 spot-perpetual hedge.

## 2. Universe and pinned collateral ratios

Optional symbols (`BNBUSDT`, `XRPUSDT`) and the placeholder liquidity rule from the 2026-12-16 draft are dropped. `PM1-r2` trades only the fixed 3-symbol core universe verified on disk.

| Rule | Pinned value |
| --- | --- |
| Core symbols (fixed, always eligible) | `BTCUSDT`, `ETHUSDT`, `SOLUSDT` |
| Optional symbols | None (dropped to eliminate liquidity-selection variance) |
| Single-symbol cap | `35%` of total equity per leg notional (`3_500 bps`) |
| USDT interest buffer | `15%` of total equity held as undeployed USDT (`1_500 bps`) |
| Deployable capital | `0.85 * equity` |
| Per-leg target notional | `min(equity * 0.35, deployable / 3, spendable / n_new)` with `spendable = max(0, usdt - reserve) / (1 + C_rt)` |
| Initial account capital | `20,000 USDT` (`2_000_000_000_000` ticks) |

The table below pins the Binance Standard Portfolio Margin tier-1 collateral ratios and maintenance margin rates from `PmUniverse::default_large_cap_whitelist()` (`crates/core/src/pm_universe.rs`, pinned `2026-12-16` UTC), with the uniform `-500 bps` extra safety haircut applied in `crates/backtest/src/pm_carry/math.rs` (`haircut_collateral_ratio_bps`):

| Symbol | Spot tick, step, and min notional | Perp tick, step, and min notional | Pinned PM collateral ratio | Extra haircut | Effective backtest collateral ratio | Perp maintenance margin |
| --- | --- | --- | ---: | ---: | ---: | ---: |
| `BTCUSDT` | `0.01`, `0.00001`, `5 USDT` | `0.10`, `0.001`, `100 USDT` | `95%` (`9_500 bps`) | `-500 bps` | `90%` (`9_000 bps`) | `40 bps` |
| `ETHUSDT` | `0.01`, `0.0001`, `5 USDT` | `0.01`, `0.001`, `20 USDT` | `95%` (`9_500 bps`) | `-500 bps` | `90%` (`9_000 bps`) | `50 bps` |
| `SOLUSDT` | `0.01`, `0.001`, `5 USDT` | `0.01`, `1.0`, `5 USDT` | `90%` (`9_000 bps`) | `-500 bps` | `85%` (`8_500 bps`) | `75 bps` |

For Dev and Holdout backtests, these pinned values keep the solvency rail comparable across runs. Before any live Canary orders (`Milestone 4`), `PmRuleProvenance::AssumedDefault` must be replaced by `PmRuleProvenance::VerifiedExchangeSnapshot` captured from live `exchangeInfo` and read-only `GET /sapi/v1/portfolio/collateralRate`.

## 3. Verified Dev dataset, gap profile, and content hashes

The verified Dev dataset spans `2023-04-01` through `2025-09-30` inclusive (914 calendar days: 30-day causal warmup `2023-04-01` to `2023-04-30`, plus 884 scored Dev days `2023-05-01` to `2025-09-30`). The earlier `2020-12-18` to `2023-03-31` range is excluded from `PM1-r2` Dev scoring because of documented Binance Vision historical anomalies (6 spot maintenance months, `SOLUSDT` November 2022 mid-month 8h-to-4h funding interval change, and 2021 to 2023 `mark-price-kline` and `um-kline` absences).

| Dataset | Coverage (`2023-04-01..=2025-09-30`) | Visibility rule | Verified gaps |
| --- | --- | --- | --- |
| `spot-kline` 1m | 914/914 days per symbol (1,316,160 bars/symbol) | `close_time + 1 ms` | `0` |
| `um-kline` 1m | 914/914 days per symbol (1,316,160 bars/symbol) | `close_time + 1 ms` | `0` |
| `mark-price-kline` 1m | 914/914 days per symbol (3 certified 2m absences) | `close_time + 1 ms` | `3` (venue-wide `2024-08-12 10:02..10:03 UTC`) |
| `funding-rate` | 914/914 days per symbol | `max(stored, settlement + 60 s)` | `0` |

`parangsae-collect verify --from 2023-04-01 --to 2025-09-30` verified `360/360` monthly archives (`30 months * 4 datasets * 3 symbols`) with `faults=0`, `conflicts=0`, and `gaps=3`. Every gap in the Dev window is the certified 2-minute Binance Vision `mark-price-kline` absence on `2024-08-12` (`first_missing_open_us = 1723456920000000`, `last_missing_open_us = 1723456980000000`, `missing_minutes = 2`, `source_status = known_source_absence`) recorded in `docs/data/coverage-exclusions.csv`.

Measured SHA-256 content hashes (verified on `2026-12-17` UTC, `holdout_files = 0`):

| Artifact | Scope | Measured SHA-256 |
| --- | --- | --- |
| Dev Parquet tree (`part.parquet`) | 10,968 files (`4 datasets * 3 symbols * 914 days`, `2023-04-01..=2025-09-30`) | `6a9474d263b8e0dcac85088d5fbdcbedc53c7e55825f353c86392b334498f1c1` |
| Dev archive checksum list (`sha256  path`) | 360 monthly Vision archives (`2023-04..=2025-09`, `BTC`/`ETH`/`SOL`) | `0ae4634011a9c7a0a070dfaa1c9497abe6754a2adf66ae2d9036a74ac3fc3863` |
| Dev manifest JSONL subset | 360 canonical rows in `data/manifest/objects.jsonl` (`2023-04..=2025-09`) | `c8f5d8c125f538bfde202b295310dca006a326a14c43e46e5e95ca4373d06e15` |
| Full manifest file | `data/manifest/objects.jsonl` (696 rows) | `935f0429e79cb2b97e3f1837f2e37a5287cbf86cb19b4e3bd9ea08fa99f098e6` |
| Certified gap exclusions CSV | `docs/data/coverage-exclusions.csv` | `53076d2f1b72d14c948988176cae0ad56a467270bdbcf2e5ad33cd8927404be3` |
| Prior draft preregistration | `research/prereg/2026-12-16-pm-multisymbol-carry.md` | `cfea9b9bc36453d4cff3ca6da8609e2e19e5cebe09e8feb4233d606677d0980a` |

Run these commands from the repository root to verify every digest and confirm zero Holdout partitions exist on disk:

```bash
	# 1. Verify 10,968 Dev parquet files (2023-04-01..=2025-09-30)
	find data/parquet -type f -name 'part.parquet' \
		| awk -F/ '$4 ~ /^symbol=(BTCUSDT|ETHUSDT|SOLUSDT)$/ && $5 >= "date=2023-04-01" && $5 <= "date=2025-09-30"' \
		| LC_ALL=C sort \
		| xargs sha256sum \
		| sha256sum

	# 2. Verify 360 Dev monthly archive checksums (independent of fetch timestamp)
	jq -r 'select((.symbol == "BTCUSDT" or .symbol == "ETHUSDT" or .symbol == "SOLUSDT") and (.path | test("2023-(0[4-9]|1[0-2])|2024-[0-9]{2}|2025-0[1-9]"))) | "\(.sha256)  \(.path)"' \
		data/manifest/objects.jsonl \
		| LC_ALL=C sort \
		| sha256sum

	# 3. Verify zero Holdout partitions (>= 2025-10-01)
	find data/parquet -type d -name 'date=*' \
		| awk -F'date=' '$2 >= "2025-10-01"' \
		| wc -l
```

## 4. Cost, Auto-Repay, and sub-wallet interest model

All accounting runs in `PmCarryLedger` (`crates/sim/src/pm_carry.rs`) at fixed-point scale `10^8` (`forbid(unsafe_code)`, `deny(clippy::float_arithmetic)`). Fees and interest round against the trader.

| Item | Headline (`PmCostModel::headline()`) | Stress (`PmCostModel::stress()`) |
| --- | --- | --- |
| Perp maker fee (BNB-discounted) | `1.8 bps` (`18_000` ticks) | `1.8 bps` (`18_000` ticks) |
| Spot taker fee (BNB-discounted) | `7.5 bps` (`75_000` ticks) | `7.5 bps` (`75_000` ticks) |
| Taker slippage per spot fill | `2.0 bps` (`20_000` ticks) | `5.0 bps` (`50_000` ticks) |
| Maker slippage per perp fill | `0 bps` | `0 bps` |
| Round-trip cost `C_rt` | `22.6 bps` (`226_000` ticks) | `28.6 bps` (`286_000` ticks) |
| Auto-Repay (`auto_repay_subwallets`) | Active before hourly interest accrual (sweeps positive CM USDT to cover negative UM wallet balance) | Active before hourly interest accrual |
| UM interest basis (`PmInterestBasis`) | `RealizedWalletOnly` (matches Binance Standard PM official rule) | `IncludeUnrealizedUmPnl` (conservative rally stress bound) |
| UM interest-free threshold (`um_free_threshold`) | `1,000 USDT` (Binance VIP 0 tier) | `0 USDT` |
| Negative-USDT hourly borrow rate | `0.00002283` (`2_283` ticks, about `20.0%` APR) | `0.00002283` (`2_283` ticks, about `20.0%` APR) |

**Maker fill rule.** A post-only perp limit fills only when a later 1m bar trades strictly through the limit price (`high > limit` for a sell, `low < limit` for a buy). An unfilled slice cancels after `600` seconds. The spot hedge executes as a taker fill at the next 1m bar open after the perp fill is known, slipped against the trader.

## 5. Frozen strategy rule for one-shot Holdout

`PM1-r2` freezes one single policy for one-shot Holdout. No parameter sweep or re-selection runs on Holdout.

| Parameter | Frozen value | CLI flag |
| --- | --- | --- |
| Entry cost multiple `k` | `0.35` (`3_500 bps` of `C_rt`, requiring `F72 >= 7.91 bps`) | `--entry-multiple-bps 3500` |
| Exit persistence `p` | `6` consecutive matching settlements | `--exit-persistence 6` |
| Minimum hold `H_min` | `72` hours | `--min-hold-hours 72` |
| Entry basis floor `min_entry_basis_bps` | `0 bps` (`perp >= spot` required on entry) | `--min-entry-basis-bps 0` |
| Exit predicate | `FundingExitPredicate::NonPositive` (`rate <= 0`) | Fixed in `PmCarryStrategyConfig::pm1` |
| Trailing funding window | `72` hours (time-based, interval-agnostic) | Fixed (`72`) |
| Maker slice deadline | `600` seconds (`600_000_000` microseconds) | Fixed (`600_000_000`) |

Decision time is each UTC hour plus `1,000` microseconds (`open_i + 1 ms`), reading only causally available bars and funding rows.

Entry for symbol `s` occurs when all conditions hold:

1. `s` is flat and not waiting on a resting order.
2. The latest causally visible regular funding rate is strictly positive (`rate > 0`) and newer than the settlement seen at the last exit.
3. Trailing 72-hour cumulative funding satisfies `F72(s) * (H_min / 72) >= k * C_rt` at Headline `C_rt = 22.6 bps` (exact cross-multiplication in `i128`).
4. Current entry basis `(perp_open - spot_open) / spot_open` is at least `0 bps` (`min_entry_basis_bps = 0`).
5. Target leg notional fits within the `35%` symbol cap, `15%` USDT buffer, and leg minimum notional grids.

Exit for symbol `s` occurs when either condition holds:

1. Position age is at least `72` hours and the last `6` consecutive causally visible regular settlements satisfy `FundingExitPredicate::NonPositive` (`rate <= 0`).
2. A risk rail fires at any 1-minute close (`uniMMR <= 2.5x` or drawdown `>= 4%` unwinds; `uniMMR <= 1.8x` or drawdown `>= 6%` halts).

No pyramiding, no rebalance while held, and no same-settlement re-entry after an exit.

## 6. Dev evidence summary and cumulative trial count (`N_global`)

On the verified Dev scored window (`2023-05-01` to `2025-09-30`, `T = 884` days, 30-day warmup from `2023-04-01`, `20,000 USDT` initial capital, `docs/data/coverage-exclusions.csv`), the frozen `PM1-r2` policy at commit `d5333de` produced these observed results. The persisted Headline report lives in `data/dev_eval_2023_2025/reports-pm-post55/`, and the Stress row was verified at the same commit:

| Scenario | Net return | Simple APR | Ann. Sharpe | Daily MDD | Minute MDD | Min `uniMMR` | LowF return | Funding (USDT) | Fees (USDT) | Interest (USDT) | Machine verdict |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| Headline (`RealizedWalletOnly`, VIP 0 `1,000 USDT`, `22.6 bps`) | `+37.63%` | `+15.54%` | `8.61` | `0.58%` | `2.47%` | `38.98x` | `+82 bps` | `+7,797.21` | `152.34` | `0.54` | `PASS` |
| Stress (`IncludeUnrealizedUmPnl`, `0 USDT`, `28.6 bps`) | `+7.61%` | `+3.14%` | `2.33` | `5.41%` | `6.37%` | `37.74x` | `-239 bps` | `+5,667.04` | `101.02` | `3,896.30` | `FAIL(G2,G4)` (clears G5 `> 0`) |

All cumulative trials across observed repository ledgers are accounted for below so DSR never understates selection bias:

| Source ledger or record | Status | Counted trials | Details |
| --- | --- | ---: | --- |
| `data/dev_eval_2023_2025/trials.jsonl` | Observed on disk | `31` | 62 lines. 24 pre-Auto-Repay Dev grid runs, 6 Auto-Repay and VIP 0 Dev runs, and 1 post-PR-#55 Dev Headline run |
| `data/dev_eval_2023_2025/diag/diag_trials.jsonl` | Observed on disk | `6` | 12 lines: 6 post-hoc hurdle diagnostic runs (`5` unique `run_id`s beyond `trials.jsonl`) |
| `research/runs/pm1-pilot-2024/summary.json` | Observed on disk | `24` | 2024 pilot (`22 RunFinished`, `2 RunAborted` in deleted `/tmp` log) |
| `docs/data/pm1-dev-2023-2025-evaluation.md` Section 5 | Observed in report | `4` | Post-`a74a615` sub-wallet interest re-measurement runs (unpersisted) |
| **Subtotal. PM1 family pre-Holdout** | **Observed** | **`65`** | `31` persisted in `data/dev_eval_2023_2025/trials.jsonl` plus `34` diagnostic and pilot invocations |
| Legacy directional exploratory rows (`research/strategy-queue-v2.md`) | Observed in report | `13` | Legacy `exploratory` rows before attempt-0 |
| `research/ledger/wf-batch/attempt0-06ea184-trials.jsonl` | Observed on disk | `37` | 37 distinct `trial_id`s (`967` fold `run_id`s, `1,933` lines) |
| `research/runs/wf-batch-attempt1-8afa8d1/trials.jsonl` | Observed on disk | `43` | 43 distinct `trial_id`s (`1,242` fold `run_id`s, `2,484` lines) |
| **Cumulative `N_global` floor before Holdout** | **Observed** | **`158`** | `93` historical directional plus `65` PM1 family |
| Planned one-shot Holdout runs (Headline + Stress, 1 config) | Budgeted | `2` | `1` Headline + `1` Stress for `k=0.35, p=6, H=72` |
| **Post-Holdout `N_global` ceiling** | **Frozen pin** | **`160`** | `158 + 2`. Any `RunAborted` increments `N` and is never deleted |

Unknown outside this checkout. `research/trials.jsonl` for the sealed H1 to H5 and C1 studies is not present on disk in this branch (`docs/data/h1-h2-reconstructed-snapshot.md` notes 3 local `attempt2` H1 and H2 IDs). When evaluating Holdout DSR, pass `N = max(trial_count_total(trials_log), 160)`. At `N = 160` and `T = 884`, Dev Headline DSR remains `1.000` (`annual_sharpe = 8.61` clears the `N = 160` threshold cleanly).

## 7. Splits and one-shot Holdout discipline

1. **Verified Dev window (scored, read).** `[2023-05-01T00:00:00Z, 2025-10-01T00:00:00Z)` (`T = 884` calendar days) with 30-day causal warmup `[2023-04-01T00:00:00Z, 2023-05-01T00:00:00Z)`.
2. **Approved one-shot Holdout window (untouched at freeze).** `[2025-10-01T00:00:00Z, 2026-12-01T00:00:00Z)` (`2025-10-01` through `2026-11-30` inclusive, `E = 2026-11-30`, 14 complete calendar months, `T = 426` scored days) with 30-day causal warmup `[2025-09-01T00:00:00Z, 2025-10-01T00:00:00Z)`. `E = 2026-11-30` is the last complete Vision-admissible UTC day before the `2026-12-17T14:14:52Z` human Holdout launch grant because Binance Vision publishes monthly `fundingRate` archives (`2026-11` returns HTTP 200 and `2026-12` returns HTTP 404). Opening Holdout satisfies all three rules:
   - Human approval and `chmod 444` freeze of this file (`2026-12-17T14:14:52Z`).
   - Explicit human Holdout grant recording end date `E = 2026-11-30`.
   - Exactly two runs (`Headline` and `Stress`) of the frozen config `k = 0.35`, `p = 6`, `H_min = 72`, `min_entry_basis_bps = 0`. No parameter changes follow any Holdout outcome.
3. **Shadow Live and public-feed paper validation (Milestone 3).** Minimum 7 to 14 continuous days of public-feed paper (`pm_paper_live`) plus signed read-only `/papi/v1` Shadow Live (`parangsae-pm-shadow` once built), verifying maker fill parity, realized entry basis, `uniMMR` parity within `50 bps`, zero reconciliation drift, and watchdog drills per `docs/ops/pm-shadow-live-runbook.md`.

## 8. Promotion gates

All gates use daily 00:00 UTC equity returns (`ddof = 1`, `sqrt(365)`, exact `T` calendar days) evaluated by `PmBacktestReport::evaluate_gates(&PmGatePolicy::prereg_dev_headline())` unless noted.

- [x] **G1 (Dev Sharpe).** Dev Headline annualized net Sharpe `>= 1.5` (observed: `8.61`).
- [x] **G2 (Dev MDD).** Dev Headline daily equity MDD `<= 5.0%` (observed `0.58%`).
- [x] **G3 (Dev DSR).** Dev Headline DSR `> 0.95` at `N >= 160` (observed `1.000`).
- [x] **G4 (Dev low-funding resilience).** Cumulative Headline return over low-funding days (trailing 30-day median core annualized funding `< 5%` APR) `>= 0 bps` (observed: `+82 bps`).
- [x] **G5 (Dev Stress survival).** Cumulative Dev Stress net return `> 0` (observed: `+7.61%`).
- [x] **G6 (Dev concentration).** No single symbol supplies more than `60%` of cumulative positive funding income (observed: `BTCUSDT` `20.63%`, `ETHUSDT` `22.63%`, `SOLUSDT` `56.74%`).
- [ ] **G7 (Holdout Headline + Stress).** On one-shot Holdout `2025-10-01` through `2026-11-30` (`E = 2026-11-30`, `T = 426` days):
  - Headline net return `> 0` and daily equity MDD `<= 5.0%` (and machine-checked `PmGateVerdict::Pass` preferred; positive return + `MDD <= 5%` is the hard G7 floor).
  - Stress cumulative net return `> 0` (G5 on Holdout).
  - No single symbol supplies `> 60%` of Holdout positive funding income (G6 on Holdout).
- [ ] **G8 (Shadow Live sign-off).** Every criterion in `docs/ops/pm-shadow-live-runbook.md` Section 7 passes before requesting Canary (`Milestone 4`).

## 9. Portfolio integration readiness (`PM1 + PM2` idle-USDT allocator)

`IdleUsdtSleeveAllocator` (`crates/backtest/src/pm_carry/allocator.rs`) pairs `PM1` (Priority 1, core crypto) and `TS-PM2` (Priority 2, tokenized single stocks) on one Portfolio Margin account via a single immutable `IdleUsdtHandoff`:

- **Disjoint symbol ownership.** `PM1` owns `BTCUSDT`, `ETHUSDT`, and `SOLUSDT` (`CarryAssetClass::Crypto`). `TS-PM2` owns matched `*BUSDT` and `*USDT` tokenized equities (`CarryAssetClass::TokenizedEquity`). Construction and allocation refuse overlapping or unauthorized symbols.
- **Budget invariant.** `PM1` allocates first up to `0.85 * equity`. `TS-PM2` deploys only `idle_usdt_budget = min(deployable - pm1_used - pm2_used, max(0, free_usdt - 0.15 * equity) / (1 + C_rt))`, capped at `25%` of deployable capital per equity pair.
- **Independent gating.** `PM1` Holdout runs strictly standalone first. `TS-PM2` activation requires its own separate freeze, Holdout pass (`PmGatePolicy::ts_pm2_headline()` enforcing `G1_EXCESS_RF >= 400 bps`), and live `*B` collateral ratio verification (`GET /sapi/v1/portfolio/collateralRate`).

## 10. Fallback and abort rules

- If Holdout Headline net return is `<= 0` or Holdout daily MDD exceeds `5.0%`, record `REJECT`. Holdout is spent and no rescue grid runs.
- If a technical, clock, gap, or arithmetic failure occurs during Holdout, `pm_carry_batch` records `RunAborted`, increments `N`, and exits non-zero. Fix the verified technical defect before a logged retry; never drop `RunAborted` rows.
- If Shadow Live shows realized round-trip costs above `22.6 bps` or unexplained `ReconciliationMismatch`, hold in Shadow Live and do not request Canary authority.

## 11. Exact operator commands (freeze, one-shot Holdout, and paper live)

Do not run Steps 1 to 3 below without explicit human approval.

### Step 1. Freeze this preregistration (after human approval)

```bash
	chmod 444 research/prereg/2026-12-17-pm1-multisymbol-carry-r2.md
	sha256sum research/prereg/2026-12-17-pm1-multisymbol-carry-r2.md
```

### Step 2. Backfill and verify Holdout archives (approved `2026-12-17T14:14:52Z`, `E = 2026-11-30`)

```bash
	export HOLDOUT_END="2026-11-30"

	sto-heavy -- cargo build --release \
		-p parangsae-collector --bin parangsae-collect \
		-p parangsae-backtest --bin pm_carry_batch --bin pm_paper_live

	for ds in funding-rate um-kline spot-kline mark-price-kline; do
		target/release/parangsae-collect vision --dataset "$ds" --monthly-only \
			--symbol BTCUSDT --symbol ETHUSDT --symbol SOLUSDT \
			--from 2025-10-01 --to "$HOLDOUT_END" --jobs 8 --min-interval-ms 25 --data-dir ./data
	done

	target/release/parangsae-collect verify --data-dir ./data \
		--symbol BTCUSDT --symbol ETHUSDT --symbol SOLUSDT \
		--from 2025-10-01 --to "$HOLDOUT_END"
```

### Step 3. Execute one-shot Holdout (Headline and Stress, single frozen config)

```bash
	export HOLDOUT_END="2026-11-30"
	mkdir -p data/holdout_2025_2026/reports

	# Headline (RealizedWalletOnly, VIP 0 1,000 USDT band, 22.6 bps RT)
	target/release/pm_carry_batch \
		--symbols BTCUSDT,ETHUSDT,SOLUSDT \
		--warmup-from 2025-09-01 --from 2025-10-01 --to "$HOLDOUT_END" \
		--data-dir ./data \
		--prereg research/prereg/2026-12-17-pm1-multisymbol-carry-r2.md \
		--trials-log data/dev_eval_2023_2025/trials.jsonl \
		--out-dir data/holdout_2025_2026/reports \
		--mark-absence-csv docs/data/coverage-exclusions.csv \
		--entry-multiple-bps 3500 --exit-persistence 6 --min-hold-hours 72 \
		--min-entry-basis-bps 0 --initial-usdt 20000 --attempt 1 \
		--unlock-holdout

	# Stress (IncludeUnrealizedUmPnl, 0 USDT band, 28.6 bps RT)
	target/release/pm_carry_batch \
		--symbols BTCUSDT,ETHUSDT,SOLUSDT \
		--warmup-from 2025-09-01 --from 2025-10-01 --to "$HOLDOUT_END" \
		--data-dir ./data \
		--prereg research/prereg/2026-12-17-pm1-multisymbol-carry-r2.md \
		--trials-log data/dev_eval_2023_2025/trials.jsonl \
		--out-dir data/holdout_2025_2026/reports \
		--mark-absence-csv docs/data/coverage-exclusions.csv \
		--entry-multiple-bps 3500 --exit-persistence 6 --min-hold-hours 72 \
		--min-entry-basis-bps 0 --initial-usdt 20000 --attempt 1 \
		--stress --unlock-holdout
```

### Step 4. Launch public-feed paper runner (`pm_paper_live`, zero API keys)

Pass the verified `PASS` report JSON produced by `pm_carry_batch` (either the Dev `PASS` report for pre-Holdout public-feed drills, or the Holdout `PASS` report after Step 3):

```bash
	target/release/pm_paper_live \
		--symbols BTCUSDT,ETHUSDT,SOLUSDT \
		--entry-multiple-bps 3500 --exit-persistence 6 --min-hold-hours 72 \
		--min-entry-basis-bps 0 --initial-usdt 20000 \
		--from-passing-report data/dev_eval_2023_2025/reports-pm-post55/pm1-094a5bdb6058-2023-05-01-2025-09-30-a3.json \
		--poll-interval-sec 5 --heartbeat-timeout-sec 15 --slippage-bps 2 \
		--max-clock-skew-ms 250 \
		--state-dir /var/lib/parangsae/paper-live
```
