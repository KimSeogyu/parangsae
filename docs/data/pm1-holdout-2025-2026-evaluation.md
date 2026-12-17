# PM1 multi-symbol carry one-shot Holdout evaluation (2025-10-01 to 2026-11-30)

This report records the single, frozen, one-shot Holdout evaluation of the `PM1-r2` carry policy (`k = 0.35`, `p = 6`, `H_min = 72`, `min_entry_basis_bps = 0`, `20,000 USDT` initial capital) over `2025-10-01` through `2026-11-30` inclusive.

| Field | Value |
| --- | --- |
| Classification | `FROZEN_ONE_SHOT_HOLDOUT_FINAL` (Holdout is now spent; no parameter changes follow) |
| Human approval and launch grant | `2026-12-17T14:14:52Z` |
| Frozen protocol file | [2026-12-17 PM1-r2 preregistration](../../research/prereg/2026-12-17-pm1-multisymbol-carry-r2.md) (`chmod 444`, commit `6c29604`) |
| Frozen protocol SHA-256 | `991072773bc613b70fefa56c7250be14d5d7933e4f2106e47d0bb05bd3dae255` |
| Code base pin | `9dfe60d` (PR `#57` on `main`, syncing PR `#55` `d5333de` and PR `#56` `c53553b`) |
| Holdout scored window | `2025-10-01` through `2026-11-30` inclusive (`E = 2026-11-30`, 14 complete calendar months, `T = 426` days) |
| Causal warmup window | `2025-09-01` through `2025-09-30` inclusive (`30` calendar days, `43,200` 1m bars per symbol) |
| Gate G7 verdict | **`PASS`** (Headline `+0.64%` net, `0.09%` daily MDD, machine `PASS`; Stress `+0.36%` net; max symbol share `59.41%`) |

## 1. Holdout dataset ingestion and verification

Binance Vision publishes `fundingRate` archives monthly only. Before freezing `PM1-r2`, HTTP `HEAD` checks confirmed status `200` for `2026-11` and status `404` for `2026-12` across all four datasets (`funding-rate`, `um-kline`, `spot-kline`, `mark-price-kline`) and all three core symbols (`BTCUSDT`, `ETHUSDT`, `SOLUSDT`). That pinned the last complete Vision-admissible UTC day at `E = 2026-11-30` (`426` scored days, zero partial-month funding gaps).

Monthly ingestion (`parangsae-collect vision --monthly-only --from 2025-10-01 --to 2026-11-30 --jobs 8 --min-interval-ms 25`) produced complete zero-gap data for `funding-rate`, `um-kline`, and `spot-kline`, and flagged one missing UTC day (`2026-06-29`, `1,440` minutes) in Binance Vision's `2026-06` monthly `mark-price-kline` archives for all three symbols. Binance Vision's official daily `markPriceKlines` archives for `2026-06-29` returned HTTP `200` for `BTCUSDT`, `ETHUSDT`, and `SOLUSDT`. Ingesting those three daily Vision archives (`parangsae-collect vision --dataset mark-price-kline --from 2026-06-29 --to 2026-06-29`) filled `2026-06-29` completely with `1,440` bars per symbol and zero faults.

| Dataset | Holdout coverage (`2025-10-01..=2026-11-30`) | Rows per symbol | Archives verified | Gaps, conflicts, faults |
| --- | --- | ---: | ---: | --- |
| `funding-rate` | `426 / 426` days per symbol | `1,278` (8h settlements) | `42` monthly | `0`, `0`, `0` |
| `um-kline` 1m | `426 / 426` days per symbol | `613,440` | `42` monthly | `0`, `0`, `0` |
| `spot-kline` 1m | `426 / 426` days per symbol | `613,440` | `42` monthly | `0`, `0`, `0` |
| `mark-price-kline` 1m | `426 / 426` days per symbol | `613,440` | `42` monthly plus `3` daily (`2026-06-29`) | `0`, `0`, `0` |

Exact `parangsae-collect verify` results and cryptographic digests after ingestion:

- `parangsae-collect verify --symbol BTCUSDT --symbol ETHUSDT --symbol SOLUSDT --from 2025-10-01 --to 2026-11-30 --data-dir ./data` returned `gaps=0 allowlisted_gaps=0 conflicts=0 faults=0 quarantined=0 archives=171` (`171/848` in scope).
- `parangsae-collect verify --symbol BTCUSDT --symbol ETHUSDT --symbol SOLUSDT --from 2025-09-01 --to 2026-11-30 --data-dir ./data` (including the 30-day warmup) returned `gaps=0 allowlisted_gaps=0 conflicts=0 faults=0 quarantined=0 archives=183` (`183/848` in scope).
- Holdout Parquet tree (`5,112` `part.parquet` files across `4 datasets * 3 symbols * 426 days`) SHA-256 is `87824d630d069663b6a74e837c3584ecdd8abc2860727dad6a1eb83f079da80f`.
- Holdout Vision archive checksum list (`171` archives in `data/manifest/objects.jsonl` for `2025-10` through `2026-11`) SHA-256 is `c7957591c11a7ef736e36185a8904b9a655fd7ee35151e43050ab20e25716a3b`.

Run these commands from the repository root to reproduce the Holdout Parquet tree hash and verification counts:

```bash
	find data/parquet -type f -name 'part.parquet' \
		| awk -F/ '$4 ~ /^symbol=(BTCUSDT|ETHUSDT|SOLUSDT)$/ && $5 >= "date=2025-10-01" && $5 <= "date=2026-11-30"' \
		| LC_ALL=C sort \
		| xargs sha256sum \
		| sha256sum

	./target/release/parangsae-collect verify \
		--symbol BTCUSDT --symbol ETHUSDT --symbol SOLUSDT \
		--from 2025-10-01 --to 2026-11-30 --data-dir ./data
```

## 2. One-shot Holdout results (Headline and Stress)

`pm_carry_batch` ran once at Headline cost and once at Stress cost with `--warmup-from 2025-09-01 --from 2025-10-01 --to 2026-11-30 --entry-multiple-bps 3500 --exit-persistence 6 --min-hold-hours 72 --min-entry-basis-bps 0 --initial-usdt 20000 --attempt 1 --unlock-holdout`. Both runs logged `RunStarted` and `RunFinished` to `data/dev_eval_2023_2025/trials.jsonl` (`66` total lines, `33` distinct persisted trials, `prereg_sha256 = 991072773bc613b70fefa56c7250be14d5d7933e4f2106e47d0bb05bd3dae255`), bringing the cumulative `N_global` ledger total to `160` (`158` pre-Holdout plus `2` Holdout runs, matching the `PM1-r2` ceiling with zero `RunAborted` rows).

| Metric | Headline Holdout (`RealizedWalletOnly`, VIP 0 `1,000 USDT`, `22.6 bps` RT) | Stress Holdout (`IncludeUnrealizedUmPnl`, `0 USDT`, `28.6 bps` RT) |
| --- | ---: | ---: |
| Run ID | `pm1-ed1a18e60f90-2025-10-01-2026-11-30-a1` | `pm1-30f1539a1022-2025-10-01-2026-11-30-a1` |
| Canonical `metrics_digest` (12-char prefix) | `45e7b9597c8e` | `8b0709766eb0` |
| Scored days (`T`) and 1m bars per symbol | `426` days (`613,440` bars/symbol) | `426` days (`613,440` bars/symbol) |
| Initial equity (USDT) | `20,000.00` | `20,000.00` |
| Final equity (USDT) | `20,127.20` (`+127.20`) | `20,072.38` (`+72.38`) |
| Cumulative net return | `+0.64%` (`+64 bps`) | `+0.36%` (`+36 bps`) |
| Simple APR (`net_return * 365 / 426`) | `+0.54%` (`+54 bps`) | `+0.31%` (`+31 bps`) |
| Annualized net Sharpe (daily Sharpe) | `3.58` (`0.1874`) | `2.02` (`0.1058`) |
| Daily equity MDD | `0.09%` (`9 bps`) | `0.10%` (`10 bps`) |
| Minute equity MDD | `0.54%` (`54 bps`) | `0.54%` (`54 bps`) |
| Minimum `uniMMR` | `220.77x` (`2,207,711 bps`) | `220.48x` (`2,204,786 bps`) |
| Low-funding days (`< 5%` APR 30d median) | `320 / 426` (`75.1%`) | `320 / 426` (`75.1%`) |
| Low-funding regime return (Gate G4) | `+18 bps` | `+8 bps` |
| Flat days in USDT | `324 / 426` (`76.1%`) | `324 / 426` (`76.1%`) |
| Entries, exits, maker timeouts | `2`, `1`, `1` | `2`, `1`, `1` |
| Cumulative funding net (USDT) | `+151.26` | `+151.26` |
| Cumulative fees paid (USDT) | `14.62` | `14.62` |
| Cumulative sub-wallet interest (USDT) | `0.00` | `50.10` |
| PSR z-score (daily, zero benchmark) | `3.153` | `1.862` |
| DSR at logged `trials.jsonl` `N` (`32` / `33`) | `0.987` (`SR* = 2.82`) | `0.813` (`SR* = 3.01`) |
| DSR at cumulative `N_global = 160` (`SR0 = 1.35`) | `0.975` (`z = 1.968`) | `0.733` (`z = 0.623`) |
| Machine `PmGateVerdict` | **`PASS`** (`failures: []`) | `FAIL(G3_DSR_BELOW_FLOOR)` (clears G5 `> 0`) |

Both persisted reports live in `data/holdout_2025_2026/reports/`:

- Headline report: `data/holdout_2025_2026/reports/pm1-ed1a18e60f90-2025-10-01-2026-11-30-a1.json` (canonical `metrics_digest` `45e7b9597c8e799b32dc80596ebd7c68423ce22ffb8f66d15276bf44c77b2217`, file SHA-256 `11a2a68aaa9fc79d944aab4dbd7d6a89b187aab20f17d35dabd754add292c395`).
- Stress report: `data/holdout_2025_2026/reports/pm1-30f1539a1022-2025-10-01-2026-11-30-a1.json` (canonical `metrics_digest` `8b0709766eb08b2b484f72020e32df159b34f627eebabd53b68ff69f9df53dcb`, file SHA-256 `c8f0b7d4729322c9b4e4a855dd807cabc786ef7b6b469c42fb43b72bc86f3d0e`).

**PnL accounting reconciliation.** In Headline, funding (`+151.26 USDT`) minus fees (`14.62 USDT`) and interest (`0.00 USDT`) equals `+136.64 USDT`, while final equity rose `+127.20 USDT`. The `-9.44 USDT` difference comes from taker entry and exit slippage plus basis and mark-to-market on the open hedge leg (since `n_entries = 2` and `n_exits = 1`). In Stress, the additional `50.10 USDT` unrealized-PnL borrow interest plus `3 bps` extra taker slippage reduced final equity by `54.81 USDT` relative to Headline.

## 3. Symbol attribution

Both Headline and Stress took the same two entries (`BTCUSDT` and `SOLUSDT`) and never entered `ETHUSDT` across the 426-day Holdout window.

| Symbol | Headline funding net (USDT) | Share of positive funding | Headline fees (USDT) | Stress fees (USDT) |
| --- | ---: | ---: | ---: | ---: |
| `BTCUSDT` | `+89.86` (`8_986_349_462` ticks) | `59.41%` (`5,941 bps`) | `5.24` | `5.24` |
| `ETHUSDT` | `0.00` (`0` ticks) | `0.00%` (`0 bps`) | `0.00` | `0.00` |
| `SOLUSDT` | `+61.40` (`6_139_949_865` ticks) | `40.59%` (`4,059 bps`) | `9.37` | `9.38` |
| **Total** | **`+151.26`** | **`100.00%`** | **`14.62`** | **`14.62`** |

No single symbol exceeded the `60.0%` Gate G6 cap. `BTCUSDT` sat `59 bps` below the `60.0%` limit (`59.41%`), while `ETHUSDT` contributed zero trades and zero funding.

## 4. Regime analysis and honest limitations

The 2025-10 to 2026-11 Holdout window tested `PM1-r2` in a severe crypto bear market and funding compression regime, directly contrasting with the 2023 to 2025 Dev bull market (`+15.54%` APR, `107 / 884` flat days).

1. **Low-funding dominance (`75.1%` of Holdout).** `320` of `426` scored days had trailing 30-day median core annualized funding below `5%` APR. Under that compression, the frozen entry hurdle (`F72 >= 7.91 bps`) and non-negative basis floor (`min_entry_basis_bps = 0`) kept the account flat in USDT for `324` of `426` days (`76.1%`).
2. **Capital preservation worked as designed.** Staying flat during compressed funding and negative basis capped daily drawdown at `0.09%` (`0.10%` Stress), kept minute drawdown at `0.54%`, kept `uniMMR` above `220x`, incurred `0.00 USDT` Headline borrow interest, and produced positive return during Low-Funding days (`+18 bps` Headline, `+8 bps` Stress).
3. **Low absolute yield and tiny trade count (critical caveats).**
   - `+0.54%` simple APR (Headline) and `+0.31%` simple APR (Stress) are far below the `15%` to `30%` target APR in [the PM carry blueprint](../blueprint-pm-carry.md) and far below risk-free T-bill or idle-USDT yield. In a prolonged crypto bear market, standalone `PM1` preserves capital but sits mostly idle in uninvested USDT.
   - Only `2` entries occurred over 14 months (`BTCUSDT` once, `SOLUSDT` once, `ETHUSDT` zero times). Although Headline Sharpe (`3.58`) and DSR (`0.987` at `N = 32`, `0.975` at `N_global = 160`) clear their numerical thresholds on `T = 426` daily observations, the positive return rests on two trades rather than a broad sequence of independent round trips.
   - `BTCUSDT` funding concentration (`59.41%`) cleared the `60.0%` Gate G6 ceiling by only `59 bps`.
   - These results are final for `PM1-r2`. Under the one-shot Holdout protocol, no parameter tuning or rescue grid may run on `2025-10-01..=2026-11-30`.

## 5. Gate G7 verdict and next milestone

Every preregistered Gate G7 criterion in `PM1-r2` Section 8 passed:

| Gate criterion (`PM1-r2` Section 8) | Threshold | Observed Holdout value | Verdict |
| --- | --- | --- | --- |
| G7 Headline net return | `> 0` | `+0.64%` (`+64 bps`, `+127.20 USDT`) | **PASS** |
| G7 Headline daily MDD | `<= 5.0%` | `0.09%` (`9 bps`) | **PASS** |
| G7 Headline machine `PmGateVerdict` | `PASS` (preferred) | `PASS` (Sharpe `3.58`, DSR `0.987` at `N=32` and `0.975` at `N_global=160`, LowF `+18 bps`) | **PASS** |
| G7 Stress survival (G5 on Holdout) | `> 0` | `+0.36%` (`+36 bps`, `+72.38 USDT`, daily MDD `0.10%`) | **PASS** |
| G7 Single-symbol share (G6 on Holdout) | `<= 60.0%` | `BTCUSDT` `59.41%`, `SOLUSDT` `40.59%`, `ETHUSDT` `0.00%` | **PASS** |

**Overall Gate G7 verdict.** `PASS` (capital-preservation pass with low bear-market utilization).

`PM1-r2` satisfies the statistical promotion floor to proceed through Milestone 3 (continued public-feed `pm_paper_live` observation and, if approved, building the signed read-only `/papi/v1` Shadow Live daemon `parangsae-pm-shadow`). Because `PM1` stayed `76.1%` flat in USDT during the 2026 crypto bear market, deploying idle USDT into an uncorrelated yield sleeve (such as `TS-PM2` after its own independent freeze and Holdout, or low-risk cash yield outside crypto carry) is the primary economic lever for improving full-cycle APR without relaxing `PM1`'s risk gates.
