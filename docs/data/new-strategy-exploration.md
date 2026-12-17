# New strategy exploration and falsification on Binance public data

We explored and empirically tested four new strategy structures on Binance public market data to determine whether any candidate earns a place alongside `PM1` (`+15.53%` Headline APR on 884-day Dev; `+9.69%` Headline and `+5.97%` Stress APR on 639-day `2024-01` to `2025-09` Dev) and `TS-PM2` (`+4.44%` Headline and `+4.17%` Stress APR on 92-day Dev).

Three candidates failed adversarial falsification and are rejected (`N1`, `N3`, and `N4`). One candidate (`N2`, regime-gated COIN-M quarterly delivery cash-and-carry on `BTCUSD_*` and `ETHUSD_*` when annualized contango is at least `8%`) survived as a conditional opportunistic bull-regime sleeve that sits flat in current live contango (`+2.20%` to `+2.75%` APR on `2026-12-17`).

- **Reject `N1` (gold and commodity RWA carry).** Same-asset gold carry (`PAXGUSDT` and `XAUTUSDT`) returned `+3.88%` to `+3.93%` Headline APR in 2026 Dev (`+3.03%` to `+3.77%` Stress), below both the `4.0%` risk-free benchmark and `TS-PM2`. Cross-instrument `PAXG` spot against `XAUUSDT` TradFi perpetual carry depended on a Q1 2026 launch anomaly (`+52.22%` January funding) before dropping to `+3.36%` raw funding APR from April through October, while weekend TradFi oracle closure produced `-312.5 bps` basis shocks (`3.23%` hourly MDD). None of the seven non-gold commodities (`XAG`, `XPT`, `XPD`, `COPPER`, `CL`, `BZ`, `NATGAS`) has a Binance spot hedge.
- **Conditional go `N2` (regime-gated COIN-M quarterly delivery carry, flat now).** Unconditional rolling failed in low-contango regimes (`+3.74%` APR in 2025 Q2 to Q3, `+2.20%` to `+2.75%` live on `2026-12-17`). Gating entry to annualized basis of at least `8%` on 1x coin-collateralized `BTCUSD_*` and `ETHUSD_*` earned `+9.72%` Headline APR and `+9.55%` Stress APR across 634 Dev days (`2024-01-01` to `2025-09-26`), with `$0.0` USDT borrow interest and zero rally liquidation risk. It beats `PM1` under Stress (`+9.55%` versus `+5.97%`) on the same window, but it carries `11x` larger mark-to-market drawdown (`2.38%` versus `0.19%`), thin live delivery liquidity (`$6.3M` and `$2.4M` 24h volume), and `dapi` execution requirements not present in `parangsae`.
- **Reject `N3` (top-8 liquid crypto dynamic funding carry rotation).** Zero-buffer rotation destroyed `+7.84%` APR in churn (`+1.85%` APR, 176 swaps, `$2,346` fees). High-buffer rotation (`30` to `50 bps`) performed zero swaps and lost to static 3-coin `PM1` under Stress (`+5.43%` versus `+5.97%` APR). Low-buffer rotation (`15 bps`, 1 swap) added `+1.19%` Headline APR (`+10.88%` versus `+9.69%`) at the cost of lower excess Sharpe (`+6.2` versus `+6.3` Headline, `+2.0` versus `+2.4` Stress), `6.2x` higher Stress hourly MDD (`2.92%` versus `0.47%`), and `min uniMMR` dropping from `12.8x` to `5.1x`.
- **Reject `N4` (extreme funding settlement microstructure).** The post-settlement fade hypothesis had the wrong sign (`-58.16 bps` gross from `T+5m` to `T+60m`, `t = -4.01`). Causal pre-to-post harvest (`T-15m` to `T+15m`) collapsed from `+8.69 bps` net to `-5.27 bps` after removing the top two days. Reversing the sign to post-settlement continuation failed threshold continuity (`-4.13 bps` net at `3 bps` across 166 timestamp-clustered events, `-16.26%` in 2024 H2) and had only two events across all nine months of 2025 at `5 bps`.

This document is a Dev diagnostic and prototype decision record. The script `research/tools/new_strategy_scout.sh` is a throwaway diagnostic instrument, not production trading code. This report issues no Holdout or live-readiness verdict.

## Reproducible lever and dual holdout fence

The deterministic shell script `research/tools/new_strategy_scout.sh` fetches Binance Vision monthly archives into gitignored `./data/scout_probe/raw/`, verifies every archive against its official `.CHECKSUM` SHA-256 digest, enforces both Holdout fences before download and after verification, and runs every simulation and adversarial check in `awk`.

Run the diagnostic lever from the repository root to reproduce every historical number in this report:

```bash
./research/tools/new_strategy_scout.sh
```

| Verification item | Observed value |
| --- | --- |
| Crypto Dev window (`N2`, `N3`, `N4`) | `2024-01-01` to `2025-09-30` (`2023-12` warmup for `N3`; `634` days for `N2`, `639` days for `N3` and `N4`) |
| Locked Crypto Holdout | `2025-10-01` to present (`crypto_holdout_files=0`) |
| TradFi and RWA Dev window (`N1`) | `2025-04-01` to `2026-10-31` (`PAXG`), `2026-01-01` to `2026-10-31` (`XAU`, 304 days), `2026-04-01` to `2026-10-31` (`XAUT`, 214 days) |
| Locked TradFi and RWA Holdout | `2026-11-01` to present (`tradfi_holdout_files=0`) |
| Vision archives verified | `901/901` monthly zips passed SHA-256 checksum verification (`holdout_files=0`, `0` errors) |
| Live public probes (`2026-12-17 UTC`) | `api.binance.com`, `fapi.binance.com`, and `dapi.binance.com` (`exchangeInfo`, `ticker/24hr`, `bookTicker`, `premiumIndex`) |
| Benchmark note | Deterministic replay on static verified archives, single full run, `0` parse or download errors, throughput checkpoint `n/a` |

Held constants across all Portfolio Margin simulations (`N1`, `N2` USD-M, and `N3`) match `crates/sim/src/pm_carry.rs` parity: `20,000 USDT` starting equity, `15%` USDT buffer (`85%` deployable), `500 bps` extra collateral haircut, `5%` maintenance margin, `0.00002283/hr` (`~20%` APR) borrow rate, Auto-Repay sub-wallet sweep, `22.6 bps` round-trip Headline cost with VIP 0 `1,000 USDT` realized-only free band, and `28.6 bps` round-trip Stress cost with `IncludeUnrealizedUmPnl` and `0 USDT` free band. All fills execute strictly causally at the next bar open.

## Candidate comparison summary

| Candidate | Dev window and denominator | Headline APR | Stress APR | Ex-top ablation | Hourly MDD (HL / STR) | `SR(Rf=4%)` (HL / STR) | Verdict | Primary limiter or kill reason |
| --- | --- | ---: | ---: | ---: | ---: | ---: | --- | --- |
| `PM1` static 3-coin baseline (`BTC/ETH/SOL`) | `2024-01` to `2025-09` (639d, 8 entries) | `+9.69%` | `+5.97%` | `+9.26%` (ex-2d) | `0.19%` / `0.47%` | `+6.3` / `+2.4` | Baseline | UM sub-wallet interest under Stress (`$1,228.7`) |
| `TS-PM2` baseline (9 single stocks, prior report) | `2026-08` to `2026-10` (92d, 10 entries) | `+4.44%` | `+4.17%` | `9/9` positive | `0.19%` (1m) | `+1.4` | Baseline | Needs PM collateral (`>= 0.85x`) |
| `N1a` same-asset gold (`PAXG` / `XAUT` always-on) | `2026-01..10` (304d) / `2026-04..10` (214d) | `+3.93%` / `+3.88%` | `+3.03%` / `+3.77%` | `+3.71%` / `+3.67%` (ex-2d) | `0.37%` / `0.41%` | `-0.1` / `-1.8` | `REJECT` | Net APR sits below `Rf = 4.0%` and `TS-PM2` |
| `N1b` cross-gold (`PAXG` spot + `XAU` perp, `PM_k035`) | `2026-01..10` (304d, 3 entries) | `+3.10%` | `+2.91%` | `+1.12%` (ex-2d) | `2.50%` / `2.50%` | `-0.3` / `-0.4` | `REJECT` | Post-Q1 funding dropped to `+3.36%`; `-312.5 bps` weekend basis shock |
| `N2` COIN-M quarterly delivery (`CM_GATE8`, `BTC+ETH`) | `2024-01..2025-09` (634d, 7 expiries, 8 rolls) | `+9.72%` | `+9.55%` | `+5.87%` (ex-top-Q) | `2.38%` / `2.45%` | `+1.5` / `+1.5` | `CONDITIONAL GO` | Zero borrow interest and beats `PM1` Stress, but flat now (`2.5%` live basis) and `11x` higher MDD |
| `N3` Top-8 altcoin rotation (`ROT3_BUF15` / `BUF30`) | `2024-01..2025-09` (639d, 10 entries) | `+10.88%` / `+10.28%` | `+6.12%` / `+5.43%` | `+10.38%` / `+9.85%` (ex-2d) | `0.36%` / `2.92%` | `+6.2` / `+2.0` | `REJECT` | Worse `SR(Rf=4%)` than `PM1`, `6.2x` Stress MDD, `min uniMMR` `5.1x` versus `12.8x` |
| `N4` extreme funding microstructure (`5 bps` fade / `3 bps` cont) | `2024-01..2025-09` (203 / 492 trades) | `-68.16 bps` / `-4.13 bps` | `-72.16 bps` / `-8.13 bps` | `-76.54 bps` / `-10.45 bps` | n/a | n/a | `REJECT` | Fade has wrong sign; continuation fails `3 bps` threshold, 2024 H2, and 2025 event count |

## Candidate N1 gold and commodity RWA carry

Live public probes on `2026-12-17` confirmed that Binance lists ten gold and commodity perpetuals (`PAXGUSDT`, `XAUTUSDT`, `XAUUSDT`, `XAGUSDT`, `XPTUSDT`, `XPDUSDT`, `COPPERUSDT`, `CLUSDT`, `BZUSDT`, and `NATGASUSDT`), all settling on 4-hour funding intervals. Only two have Binance spot pairs with `isMarginTradingAllowed = true`: `PAXGUSDT` (`$6.77M` spot 24h volume, `0.03 bps` spread; `$60.3M` perp volume, `0.03 bps` spread) and `XAUTUSDT` (`$10.2M` spot volume, `0.03 bps` spread; `$32.6M` perp volume, `0.03 bps` spread). `XAUUSDT` (`TRADIFI_PERPETUAL`) trades `$2.19B` per day at `0.03 bps` spread, but has no Binance spot token. None of the seven non-gold commodities has a Binance spot hedge, so their funding rates (`XAG +19.91%`, `XPD +19.73%`, `XPT +16.85%`, `COPPER +11.29%`, `CL -26.52%`, `BZ -26.12%`, `NATGAS +53.45%`) cannot be harvested delta-neutrally on Binance.

### Same-asset gold carry fails the risk-free hurdle

Raw annualized funding on `PAXGUSDT` (`+4.95%` across 3,473 rows) and `XAUTUSDT` (`+5.33%` across 1,283 rows) leaves too little margin after `85%` PM capital deployment, round-trip fees, and rally borrow interest:

- `PAXG_PAXG` (`2026-01` to `2026-10`, 304 days, always-on): `+3.93%` Headline APR (`+3.03%` Stress, `$141.3` borrow interest, `+2.31%` uncollateralized `0.5x` cash, `SR(Rf=4%) = -0.1` Headline and `-1.8` Stress).
- `PAXG_PAXG` (`2026-08` to `2026-10`, 92 days, matching `TS-PM2` Dev): `+4.42%` Headline APR and `+3.29%` Stress APR, trailing `TS-PM2` (`+4.44%` Headline and `+4.17%` Stress).
- `PAXG_PAXG` (`2025-04` to `2025-09`, 183 days): `+4.86%` Headline APR, dropping to `+3.70%` Stress APR (`SR(Rf=4%) = -0.1`).
- `XAUT_XAUT` (`2026-04` to `2026-10`, 214 days, always-on): `+3.88%` Headline APR (`+3.77%` Stress, `SR(Rf=4%) = -0.1`).
- Both same-asset pairs trade at a structurally negative perpetual-minus-spot basis (`PAXG` mean `-4.4 bps`, `sd 1.4 bps`; `XAUT` mean `-4.8 bps`, `sd 1.2 bps`). Applying `PM1`'s `basis >= 0` entry gate kept `PAXG` flat `66.3%` of 2026 Dev (`+1.11%` APR) and kept `XAUT` flat `100.0%` of the time (`0.00%` APR).

### Cross-instrument gold carry fails premise and tracking-error attacks

Pairing `PAXGUSDT` spot with `XAUUSDT` TradFi perpetual initially showed `+10.29%` Headline APR (`+9.76%` Stress) on always-on 304-day 2026 Dev. Two forensic checks broke that result:

1. **Q1 2026 launch anomaly.** `XAUUSDT` onboarded on `2025-12-11` and paid `+52.22%` APR in January 2026, `+14.85%` in February, and `+24.51%` in March. Across the mature seven-month period from April through October 2026, cumulative funding was `+1.96%` (`+3.36%` raw APR), including `-20.22%` APR in April. Removing the top two days cut `PAXG_XAU` always-on APR nearly in half from `+10.29%` to `+5.30%`, and `PM_k035` gating yielded `+3.10%` Headline APR (`+1.12%` ex-top-2-days, `SR(Rf=4%) = -0.3`).
2. **Weekend oracle tracking shock.** `PAXGUSDT` trades 24 hours a day on crypto venues while `XAUUSDT` tracks TradFi gold markets that close on weekends. Weekend `XAU - PAXG` basis RMS was `42.4 bps` (`min -312.5 bps`, `max +102.3 bps`, `92` extreme hours), nearly double the weekday RMS (`22.1 bps`, `min -132.0 bps`, `max +59.1 bps`). That tracking gap drove `3.23%` hourly MDD on `PAXG_XAU` (`2.03%` on `XAUT_XAU`). Even on `XAUT_XAU` `PM_k035` (`+5.19%` Headline APR across 214 days from a single entry that sat out April), removing the top two days dropped APR to `+3.86%`, below `Rf = 4.0%`.

## Candidate N2 quarterly delivery futures cash-and-carry

We tested all seven Dev quarterly delivery expiries (`240329`, `240628`, `240927`, `241227`, `250328`, `250627`, and `250926`) across both COIN-M inverse (`BTCUSD_*`, `ETHUSD_*`) and USD-M linear (`BTCUSDT_*`, `ETHUSDT_*`) contracts from `2024-01-01` to `2025-09-26` (634.3 days).

An initial audit caught a data artifact in Binance Vision delivery archives. Expired contracts emitted zero-volume placeholder bars at frozen prices (for example, `um_BTCUSDT_240628` emitted bars through `2024-06-30 23:00` and `cm_ETHUSD_250926` froze at `-276.7 bps` at `08:00 UTC`), which overstated rolling APR by `+0.9%` to `+2.0%`. Restricting delivery bars strictly to active pre-expiry timestamps (`t < expiry_ts`) and settling at exact index parity (`f_settle = spot[expiry_ts]`) removed that phantom windfall.

### Zero borrow interest under COIN-M

In 1x COIN-M cash-and-carry, buying 1 BTC on spot and shorting 1 BTC worth of `BTCUSD_*` inverse delivery futures in the COIN-M wallet produces an exact USD payoff of `f0` at expiry with infinite upward liquidation price and `$0.0` USDT borrow interest. On the same 2024 to 2025 Dev window:

| Variant (`2024-01-01` to `2025-09-26`, 634d) | Net return | APR | Ex-top-Q APR | Hourly MDD | `SR(Rf=0 / Rf=4%)` | Fees (`$`) | Borrow interest (`$`) | Rolls |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `CM_ALL_HL` (`BTC+ETH`, `22.6 bp` init, `10 bp` roll) | `+21.30%` | `+12.26%` | `+8.19%` | `2.19%` | `+3.1` / `+2.0` | `195.3` | `0.0` | `14` |
| `CM_ALL_STR` (`28.6 bp` init, `20 bp` roll spread) | `+20.49%` | `+11.79%` | `+7.82%` | `2.29%` | `+3.0` / `+1.9` | `346.6` | `0.0` | `14` |
| `CM_GATE8_HL` (enter only if annualized basis `>= 8%`) | `+16.88%` | `+9.72%` | `+5.87%` | `2.38%` | `+2.7` / `+1.5` | `196.6` | `0.0` | `8` |
| `CM_GATE8_STR` (`>= 8%` gate, `20 bp` roll stress) | `+16.60%` | `+9.55%` | `+5.76%` | `2.45%` | `+2.6` / `+1.5` | `248.6` | `0.0` | `8` |
| `CM_BTC_ONLY_HL` (single-asset ablation) | `+21.65%` | `+12.46%` | `+8.34%` | `2.54%` | `+2.8` / `+1.8` | `187.6` | `0.0` | `7` |
| `CM_ETH_ONLY_HL` (single-asset ablation) | `+20.95%` | `+12.06%` | `+8.05%` | `1.88%` | `+3.1` / `+2.0` | `202.9` | `0.0` | `7` |
| `UM_ALL_HL` (USD-M `85%` PM, Auto-Repay) | `+17.73%` | `+10.20%` | `+6.92%` | `2.60%` | `+2.6` / `+1.5` | `162.9` | `0.0` | `14` |
| `UM_ALL_STR` (USD-M Stress, `IncludeUnrealizedUmPnl`) | `+12.38%` | `+7.12%` | `+4.05%` | `2.99%` | `+1.9` / `+0.8` | `284.5` | `902.7` | `14` |

`CM_GATE8_STR` (`+9.55%` APR) beat `PM1_STATIC3_STR` (`+5.97%` APR, `$1,228.7` interest) by `+358 bps` per year on the same period, with balanced returns across BTC (`+12.46%`) and ETH (`+12.06%`).

### Limiters that make N2 conditional rather than unconditional

Three limiters prevent unconditional deployment:

1. **Contango decay across regimes.** Entry annualized basis compressed from `+20.48%` and `+25.49%` (`BTC` Q1 and Q2 2024) to `+13.03%` (Q1 2025) and `+4.61%` to `+4.68%` (Q2 and Q3 2025). Rolling unconditionally earned `+15.54%` APR in 2024 (`CM_2024_Q1Q4_HL`), `+6.63%` in 2025 Q1 to Q3, and only `+3.74%` in 2025 Q2 to Q3 (`SR(Rf=4%) = 0.0`). On `2026-12-17`, live next-quarter contango (`BTCUSD_270326` `+74.7 bps`, `ETHUSD_270326` `+59.8 bps`, 99 days to expiry) is only `+2.75%` and `+2.20%` APR, below `Rf = 4.0%`.
2. **Intra-quarter mark-to-market drawdown.** Contango widened by up to `+269.4 bps` (`BTC_240628`) and `+178.4 bps` (`ETH_240628`) mid-quarter before converging, producing `2.19%` to `2.45%` hourly MDD (`11x` higher than `PM1`'s `0.19%`) and lowering `SR(Rf=4%)` to `+1.5` to `+2.0` (versus `+6.3` for `PM1`).
3. **Thin live liquidity and spread ceiling.** Live `2026-12-17` 24h volume on `BTCUSD_270326` was `140.5 BTC` (`~$6.3M`) at `7.19 bps` spread, and `ETHUSD_270326` was `1,710.3 ETH` (`~$2.4M`) at `5.44 bps` spread (`BTCUSDT_270326` `$6.2M` at `2.50 bps`; `ETHUSDT_270326` `$3.4M` at `3.60 bps`). Altcoin COIN-M delivery spreads (`SOL`, `BNB`, `XRP`) ranged from `28.6` to `57.0 bps` and are untradeable.

**Decision.** Reject unconditional quarterly rolling. Classify `N2-CM-GATE8` (`BTCUSD_*` and `ETHUSD_*` only, 1x COIN-M, enter only when locked annualized basis is at least `8%`) as `CONDITIONAL GO` as a post-`PM1` opportunistic bull-regime sleeve. Do not build `dapi` execution before `PM1` completes freeze and shadow live, because the gate is currently flat (`2.5% < 8%`).

## Candidate N3 top-8 liquid crypto dynamic funding carry rotation

We compared static 3-coin `PM1` (`BTC`, `ETH`, `SOL`) against static 8-coin and dynamic top-3 and top-5 rotation across `BTCUSDT`, `ETHUSDT`, `SOLUSDT`, `BNBUSDT`, `XRPUSDT`, `DOGEUSDT`, `ADAUSDT`, and `AVAXUSDT` over `2024-01-01` to `2025-09-30` (639 scored days after `2023-12` warmup, `k = 0.35`, `p = 6`, `H_min = 72h`, `basis >= 0`).

Individual annualized funding rates across the 639-day Dev window were: `DOGEUSDT +10.09%` (`+527.1%` max rally), `XRPUSDT +9.97%` (`+818.2%` max rally), `ADAUSDT +9.83%` (`+353.1%` max rally), `ETHUSDT +9.62%` (`+247.8%`), `BTCUSDT +9.08%` (`+219.5%`), `SOLUSDT +8.46%` (`+260.7%`), `AVAXUSDT +7.03%` (`+214.4%`), and `BNBUSDT -2.99%` (`+273.4%`, distorted negative by Launchpool borrow demand).

| Variant (639d, `20k USDT`, `85%` deployable) | Net return | APR | Ex-2d APR | Hourly MDD | `SR(Rf=0 / Rf=4%)` | Funding (`$`) | Fees (`$`) | Interest (`$`) | Entries / Swaps | Min `uniMMR` |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `PM1_STATIC3_HL` (`BTC/ETH/SOL`) | `+16.96%` | `+9.69%` | `+9.26%` | `0.19%` | `+11.3` / `+6.3` | `+3,446.4` | `104.8` | `0.0` | `8 / 0` | `12.8x` |
| `PM1_STATIC3_STR` | `+10.44%` | `+5.97%` | `+5.58%` | `0.47%` | `+7.9` / `+2.4` | `+3,396.3` | `127.4` | `1,228.7` | `8 / 0` | `12.8x` |
| `PM1_STATIC8_HL` (8-coin equal slots) | `+16.09%` | `+9.19%` | `+8.81%` | `0.21%` | `+11.0` / `+5.9` | `+3,289.4` | `125.0` | `0.0` | `24 / 0` | `8.8x` |
| `PM1_STATIC8_STR` | `+9.49%` | `+5.42%` | `+5.10%` | `1.54%` | `+7.3` / `+1.7` | `+3,259.3` | `153.1` | `1,259.9` | `24 / 0` | `8.6x` |
| `PM1_ROT3_BUF0_HL` (0 bp swap buffer) | `+3.24%` | `+1.85%` | `+1.55%` | `1.21%` | `+2.4` / `-2.7` | `+2,832.4` | `2,346.0` | `0.0` | `186 / 176` | `15.9x` |
| `PM1_ROT3_BUF15_HL` (15 bp swap buffer) | `+19.04%` | `+10.88%` | `+10.38%` | `0.36%` | `+10.2` / `+6.2` | `+3,923.5` | `173.9` | `0.0` | `10 / 1` | `5.1x` |
| `PM1_ROT3_BUF15_STR` | `+10.72%` | `+6.12%` | `+5.71%` | `2.92%` | `+6.1` / `+2.0` | `+3,871.2` | `212.5` | `1,572.7` | `10 / 1` | `5.1x` |
| `PM1_ROT3_BUF30_HL` (30 bp swap buffer) | `+17.99%` | `+10.28%` | `+9.85%` | `0.32%` | `+10.6` / `+6.1` | `+3,699.4` | `153.2` | `0.0` | `10 / 0` | `7.2x` |
| `PM1_ROT3_BUF30_STR` | `+9.50%` | `+5.43%` | `+5.04%` | `1.68%` | `+6.2` / `+1.5` | `+3,615.2` | `184.5` | `1,581.8` | `10 / 0` | `7.3x` |
| `PM1_ROT5_BUF30_HL` (top-5 slots) | `+17.94%` | `+10.25%` | `+9.84%` | `0.25%` | `+11.1` / `+6.4` | `+3,676.7` | `140.9` | `0.0` | `15 / 0` | `8.3x` |
| `PM1_ROT5_BUF30_STR` | `+9.81%` | `+5.60%` | `+5.24%` | `2.02%` | `+6.6` / `+1.8` | `+3,657.2` | `173.4` | `1,573.1` | `15 / 0` | `7.9x` |

Three empirical results kill `N3`:

1. **Rotation churn destroys carry.** With `0 bps` hysteresis (`PM1_ROT3_BUF0_HL`), 176 swaps spent `$2,346.0` in round-trip fees (82.8% of gross funding), cutting net APR from `+9.69%` to `+1.85%`. Raising the hysteresis buffer to `30` or `50 bps` reduced swaps to zero, proving that trailing 72h funding spreads among liquid coins rarely clear round-trip switch costs.
2. **Stress performance degrades against `PM1`.** `PM1_STATIC8_STR` (`+5.42%`), `PM1_ROT3_BUF30_STR` (`+5.43%`), and `PM1_ROT5_BUF30_STR` (`+5.60%`) all trailed `PM1_STATIC3_STR` (`+5.97%`), because parabolic altcoin rallies (`XRP +818%`, `DOGE +527%`, `ADA +353%`) drove larger UM unrealized short deficits (`$1,572` to `$1,582` borrow interest versus `$1,229` for `PM1`).
3. **Margin safety collapses.** Even the highest-returning rotation row (`PM1_ROT3_BUF15`, `+10.88%` Headline, `+6.12%` Stress) delivered strictly worse `SR(Rf=4%)` than `PM1_STATIC3` (`+6.2` versus `+6.3` Headline; `+2.0` versus `+2.4` Stress), `6.2x` higher Stress MDD (`2.92%` versus `0.47%`), and `min uniMMR` falling from `12.8x` to `5.1x` (`4.0x` when dropping `SOL`).

## Candidate N4 extreme funding settlement microstructure

We tested five liquid perpetuals (`BTCUSDT`, `ETHUSDT`, `SOLUSDT`, `DOGEUSDT`, and `XRPUSDT`) on 5-minute Binance Vision klines across `2024-01-01` to `2025-09-30` (639 days) using strictly causal triggers (`T+5m` open after settlement `calc_time` for post-settlement trades; prior `f(T-8h)` for pre-to-post trades). Perp round-trip taker cost was `10.0 bps` Headline and `14.0 bps` Stress.

- **Post-settlement fade fails with the wrong sign.** Shorting after `f(T) >= +5 bps` or buying after `f(T) <= -5 bps` (`203` trades) averaged `-0.10 bps` gross (`-10.10 bps` net) over `T+5m` to `T+15m`, `-20.14 bps` gross (`-30.14 bps` net, `t = -2.31`) over `T+5m` to `T+30m`, and `-58.16 bps` gross (`-68.16 bps` net, `t = -4.01`) over `T+5m` to `T+60m`. At `3 bps` (`492` trades), `T+5m` to `T+30m` lost `-8.54 bps` gross (`-18.54 bps` net).
- **Pre-to-post causal funding harvest fails top-2-day ablation.** Entering at `T-15m` using strictly prior `f(T-8h)` (`>= 5 bps`, `203` trades) and exiting at `T+15m` earned `+18.69 bps` gross (`+8.69 bps` net of `10 bps` taker), but collapsed to `-5.27 bps` net after removing the top two days. Extending exit to `T+30m` or `T+60m` turned net return negative (`-7.01 bps` and `-26.99 bps`).
- **Adversarial reversal check (post-settlement continuation) fails robustness.** Testing the opposite sign (going long after `f(T) >= +th` from `T+5m` to `T+60m`) with equal-weight timestamp clustering (because all five coins settle simultaneously) exposed severe threshold and regime fragility:
  - `th = 5 bps` (`72` clustered events, `203` trades): `+49.12 bps` net (`CL_T = +3.00`), but `70` of `72` events occurred in the 2024 bull run and only `2` events occurred across all nine months of 2025.
  - `th = 3 bps` (`166` clustered events, `492` trades): `-4.13 bps` net (`-8.13 bps` Stress, `CL_T = +0.54`, `-10.45 bps` ex-2d), with `2024 H2` losing `-36.95 bps` per event.
  - `th = 2 bps` (`268` events) and `th = 1.5 bps` (`342` events): collapsed to `-2.41 bps` (ex-5d) and `-2.39 bps` (ex-2d), respectively.

## Observed, inferred, and unknown summary

### Observed

- All `901/901` Dev Vision archives passed SHA-256 verification with `crypto_holdout_files=0`, `tradfi_holdout_files=0`, and `holdout_files=0`.
- Only `PAXGUSDT` and `XAUTUSDT` have Binance spot pairs matching commodity perpetuals; `XAG`, `XPT`, `XPD`, `COPPER`, `CL`, `BZ`, and `NATGAS` have zero spot hedges on Binance.
- `PAXGUSDT` and `XAUTUSDT` same-asset carry returned `+3.88%` to `+3.93%` Headline APR in 2026 Dev, below `Rf = 4.0%`.
- `XAUUSDT` monthly funding fell from `+52.22%` APR in January 2026 to `+3.36%` raw APR across April through October 2026, while `XAU - PAXG` weekend basis hit `-312.5 bps`.
- Binance Vision delivery kline archives contain post-expiry zero-volume frozen candles (`um_BTCUSDT_240628`, `cm_ETHUSD_250926`) that must be filtered at `t < expiry_ts`.
- After removing post-expiry bars, 1x COIN-M `BTCUSD_*` and `ETHUSD_*` quarterly carry with an `8%` basis gate (`CM_GATE8`) returned `+9.72%` Headline APR and `+9.55%` Stress APR over 634 Dev days with `$0.0` borrow interest, beating `PM1_STATIC3_STR` (`+5.97%` APR) on the same window, while live `2026-12-17` contango sits at `+2.75%` (`BTC`) and `+2.20%` (`ETH`).
- Dynamic Top-8 altcoin rotation (`N3`) delivered worse `SR(Rf=4%)`, up to `6.2x` higher Stress MDD, and `5.1x` `min uniMMR` versus `PM1_STATIC3`'s `12.8x`.
- Extreme funding settlement microstructure (`N4`) failed in both the fade direction (`-68.16 bps` net at `5 bps`) and the reversed continuation direction (`-4.13 bps` net at `3 bps`, only 2 events in 2025 at `5 bps`).

### Inferred

- Under Portfolio Margin, `N1` gold carry does not justify adding new collateral and tracking-error risk when `TS-PM2` (`+4.44%` Headline, `+4.17%` Stress, `0.19%` 1m MDD) already clears `Rf` with tighter drawdown, and `PM1` yields `+9.69%` to `+15.53%` Headline APR.
- `N2-CM-GATE8` is the only explored mechanism that adds a structurally distinct payoff property (zero USDT borrow interest and locked expiry convergence during high-contango bull regimes), but because contango is currently `2.2%` to `2.8%`, engineering priority stays on `PM1` freeze and shadow live.

### Unknown

- Exact real-time Portfolio Margin collateral ratios and VIP 0 tier caps for `PAXG`, `XAUT`, `XRP`, `DOGE`, `ADA`, and `AVAX` (`/sapi/v1/portfolio/collateralRate` requires a signed API key and was not queried).
- Exact Binance COIN-M delivery settlement slippage against the 30-minute `07:30` to `08:00 UTC` spot index TWAP under live order-book conditions.
- Performance of `N1`, `N2`, `N3`, and `N4` inside locked Crypto Holdout (`2025-10-01` to present) and locked TradFi Holdout (`2026-11-01` to present).

## Principles applied

- **Exhaust the Design Space.** Built and compared four distinct strategy structures side by side (`N1` RWA commodity carry, `N2` quarterly delivery cash-and-carry, `N3` Top-8 altcoin carry rotation, and `N4` settlement microstructure) instead of tuning one baseline.
- **Build the Lever.** Encoded all SHA-256 downloads, dual Holdout fences, `PmCarryLedger`-parity simulations, and adversarial checks in `research/tools/new_strategy_scout.sh` so reviewers can rerun every result with one command.
- **Explain the Number.** Audited anomalous figures before reporting, which exposed post-expiry zero-volume delivery bars in `N2` (`-276.7 bps` phantom convergence), an `awk` operator-precedence bug in `N3` rally tracking, Q1 2026 launch concentration in `N1` (`XAUUSDT`), and cross-coin timestamp correlation in `N4`.
- **Attack the Premise.** Falsified headline winners (`PAXG_XAU` `+10.29%` APR, `PM1_ROT3_BUF15` `+10.88%` APR, `N4` continuation `+49.12 bps`) via weekend tracking-error splits, Stress unrealized-PnL interest, `uniMMR` collapse, top-day ablation, and threshold continuity.
- **Technical writing and Unslop.** Kept this report to concrete figures, exact denominators, plain active sentences, and explicit Observed, Inferred, and Unknown boundaries.
