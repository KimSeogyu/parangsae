# Tokenized stock strategy arena and adversarial interrogation (Dev 2026-08-01 to 2026-10-31)

We evaluated four distinct tokenized-stock strategy mechanisms on Binance (`TRADIFI_PERPETUAL` `*USDT` and `bStocks` `*BUSDT`) over the same 92-day Dev window (`2026-08-01` to `2026-10-31`). Holdout (`2026-11-01` to present) was never downloaded or read (`holdout_files=0`).

Three mechanisms were rejected on Dev before Holdout, and one mechanism (`TS-PM2`, single-stock spot-perp positive-funding carry with a strictly negative funding exit) survived with an explicit Portfolio Margin capital-efficiency condition:

- **Rejected: spot-perp basis mean reversion (`TS-BASIS-MR`).** Market makers keep spot-perp basis within 9 to 28 bps (`p95`) across liquid stocks. Causal episodes fail round-trip costs (`22.6 bps` Headline).
- **Rejected: cross-sectional funding carry and flow (`TS-XSEC-FUND`).** Shorting high-funding single stocks lost `-22.79%` on 9 stocks (`SR -5.07`). Reversing the sign to long high-funding collapsed out of sample on 10 unseen single stocks (`-12.21%` at 168h, `-4.70%` on 19 combined at 24h).
- **Rejected by adversarial interrogation: 19-stock cross-sectional short-term reversal (`TS-XSEC-REV`).** Although the 19-stock portfolio earned `+13.05%` Headline (`SR +2.65`, exact 1m MTM MDD `8.99%`) at `20:00 UTC` Monday through Friday, four crypto-proxy equities (`COIN`, `CRCL`, `HOOD`, `MSTR`) generated `109.3%` of total return (`+14.27%`). Re-simulating the remaining 15 traditional equities yielded `-1.39%` Headline and `-3.18%` Stress. Shifting lookback from 72 hours to 96 hours destroyed 92% of return (`+13.05%` to `+1.02%`).
- **Conditional survivor: single-stock tokenized equity carry (`TS-PM2`, 9 single stocks, strictly negative exit `last_f < 0`).** All 9 single stocks earned positive net return (`+1.12%` in 92 days, `+4.44%` APR at `1.0x` PM capital, `+4.17%` Stress, exact 1m MTM MDD `0.19%`, `SR(Rf=0) +7.18`, `SR(Rf=4%) +1.40`, `Calmar 19.3`). At `0.5x` uncollateralized capital (`+2.22%` APR, `SR(Rf=4%) -4.39`), it does not clear risk-free cash yield. It earns its place only under Binance Portfolio Margin collateral or as an idle-USDT sleeve alongside `PM1`.

This report is a Dev diagnostic and design-space record. It does not certify profitability, Holdout performance, or live readiness.

## Reproducible lever and data integrity

Every Dev archive (`168/168` monthly zips across 12 spot+perp pairs and 10 additional single-stock perpetuals) was verified against official Binance Vision `.CHECKSUM` files by the deterministic lever script `research/tools/tradfi_arena_probe.sh`. The script refuses any month after `2026-10`.

Run the lever from the repository root to reproduce the core arena numbers:

```bash
./research/tools/tradfi_arena_probe.sh
```

| Verification item | Observed value |
| --- | --- |
| Dev window | `2026-08-01T00:00:00Z` to `2026-10-31T23:59:59Z` (92 calendar days, 132,480 1m bars per symbol) |
| Locked Holdout window | `2026-11-01` to present (`holdout_files=0`) |
| Archives verified | `168/168` zips passed SHA-256 checksum verification |
| Special-dividend non-8h funding rows | `NVDAUSDT` (6), `GOOGLUSDT` (6), `MUUSDT` (6) inside Dev; `QQQUSDT` (6) in prior probe |
| Zero-funding settlement share | `47.5%` (`INTCUSDT`) to `71.4%` (`TSLAUSDT`) across the 12 core pairs |

Live public order-book snapshots on `2026-12-17` confirmed `117` matched `*BUSDT` spot and `*USDT` perpetual pairs with `isMarginTradingAllowed = true`. Spot top-of-book spreads on liquid single stocks were `0.3` to `2.4 bps` (`NVDABUSDT` 0.8 bps, `GOOGLBUSDT` 0.7 bps, `TSLABUSDT` 0.5 bps, `MSTRBUSDT` 1.8 bps, `CRCLBUSDT` 2.4 bps), while thin leveraged spot tokens were wide (`KORUBUSDT` 16.4 bps). Spot 92-day average daily volume on the 9 single stocks ranged from `2.89M USDT` (`TSLABUSDT`) to `26.38M USDT` (`SNDKBUSDT`), equal to `1.39%` to `7.99%` of perpetual ADV.

## Arena comparison summary (Dev 92 days)

| Candidate | Universe | Gross return | Headline net | Stress net | 1m or hourly MDD | Verdict | Primary failure or limiter |
| --- | --- | ---: | ---: | ---: | ---: | --- | --- |
| `TS-BASIS-MR` (`>= 50 bps`) | 12 spot+perp pairs | `+11.8` to `+22.0 bps` per episode | Negative | Negative | n/a | `REJECT` | `p99` basis is `11` to `21 bps` on 10 of 12 pairs, below `22.6 bps` round-trip fee |
| `TS-XSEC-FUND` (Short high-funding) | 9 single-stock perps | `-20.0%` | `-22.86%` | `-24.25%` | `25.3%` | `REJECT` | Wrong sign; high-funding stocks outperformed low-funding stocks |
| `TS-XSEC-FUND` (Long high-funding) | 19 single-stock perps (`K=5`, 24h) | `-1.06%` | `-4.70%` | `-6.60%` | `8.6%` | `REJECT` | Collapsed out of sample on 10 unseen stocks and combined 19 |
| `TS-XSEC-REV` (Raw rank, `20:00Z` Mon to Fri) | 19 single-stock perps | `+16.7%` | `+13.05%` | `+10.93%` | `8.99%` (1m) | `REJECT` | 109.3% from 4 crypto proxies; non-crypto 15 stocks lost `-1.39%` (`-3.18%` Stress); 92% cliff at `LB=96h` |
| `TS-PM2` (Buggy `last_f <= 0` exit) | 9 single-stock pairs | n/a | `-1.05%` | n/a | `1.05%` | `BUG` | Churned 56 entries on normal `0.00%` equity funding settlements |
| `TS-PM2` (Fixed `last_f < 0` exit, `k=0.5`) | 9 single-stock pairs | `+1.35%` | `+1.12%` (`+4.44%` APR) | `+1.05%` (`+4.17%` APR) | `0.19%` (1m) | `SURVIVE (PM ONLY)` | Requires `>= 0.85x` PM capital efficiency; `0.5x` uncollateralized (`+2.22%` APR) trails cash yield |

## Adversarial interrogation findings (`interrogate`)

An independent adversarial review subagent ran directly on `./data/ts_arena/raw` (zero Holdout access) and established five verified findings.

### 1. Why `TS-XSEC-REV` failed interrogation

- **Crypto-proxy concentration.** Across the 19 single stocks (`LB=72h`, `20:00Z` Mon to Fri, `db=2%`, `6.5 bps` per side), only 9 of 19 stocks were positive. Four crypto-adjacent stocks (`COIN +5.43%`, `CRCL +3.59%`, `HOOD +2.63%`, `MSTR +2.62%`) produced `+14.27%`, equal to `109.3%` of the `+13.05%` portfolio total. Re-simulating the remaining 15 traditional equities yielded `-1.39%` Headline (`SR -0.28`) and `-3.18%` Stress (`SR -0.72`).
- **Volatility scaling destroys half the return.** Inverse 10-day volatility weighting dropped `TS-XSEC-REV` from `+13.05%` (`SR +2.65`) to `+6.48%` (`SR +1.65`, Stress `+4.51%`), and the 4 crypto proxies still supplied `138.6%` of that total (`+8.98%`, with the other 15 stocks at `-2.50%`).
- **Lookback cliff and tail-day fragility.** Extending lookback by one day from `72h` (`+13.05%`) to `96h` dropped net return by 92% to `+1.02%` (`SR +0.30`, MDD `12.05%`). Removing the top 3 days cut raw return from `+13.05%` to `+4.12%` (`SR +1.07`) and cut inverse-volatility return to `+0.10%`.
- **Friday-skip artifact and DST boundary.** Skipping Friday `20:00Z` inflated return by `+4.10%` (`+17.15%` versus `+13.05%`). Shifting execution 1 hour post-close to `21:00Z` cut return by 46% to `+7.03%`, while US morning (`14Z` and `15Z`) lost money (`-0.67%` and `-0.40%`). US DST ends on `2026-11-01`, so hardcoded `20:00 UTC` shifts from `16:00 EDT` to `15:00 EST` at the Holdout boundary.
- **What did survive on `TS-XSEC-REV`.** Execution delay (`+1m` to `+30m` past `20:00Z` on real 1m bars kept `+11.56%` to `+14.00%`), market-beta neutrality (`beta +0.008`, `corr +0.015`), and exact 1m MTM MDD (`8.99%` versus `8.68%` hourly). Those strengths do not rescue the concentration and cliff failures.

### 2. Why fixed `TS-PM2` survived and what bounds it

Fixing two bugs caught by interrogation (switching exit from `last_f <= 0` to strictly negative `last_f < 0`, and enforcing strict next-hour causal fill at `i + 1` open) turned `TS-PM2` across the 9 non-leveraged single stocks (`NVDA`, `SPCX`, `SNDK`, `MSTR`, `CRCL`, `GOOGL`, `MU`, `INTC`, `TSLA`) from `-1.05%` (56 entries) to `+1.12%` Headline (10 entries, `9/9` symbols positive):

| Metric (9 single stocks, Dev 92d, strictly causal) | `1.0x` PM collateral (`2.0x` gross) | `0.5x` uncollateralized (`1.0x` gross) |
| --- | ---: | ---: |
| 92d Net return (Headline `22.6 bps` RT) | `+1.12%` (`+4.44%` APR) | `+0.56%` (`+2.22%` APR) |
| 92d Net return (Stress `28.6 bps` RT) | `+1.05%` (`+4.17%` APR) | `+0.52%` (`+2.09%` APR) |
| Exact 1m MTM MDD (`132,480` bars) | `0.19%` | `0.10%` |
| Worst 1m return | `-0.10%` | `-0.05%` |
| Annualized Sharpe (`Rf = 0%`, 1m MTM) | `+7.18` | `+7.18` |
| Annualized Sharpe (`Rf = 4%`, 1m MTM) | `+1.40` | `-4.39` |
| Positive symbols | `9/9` (`+0.41%` to `+1.84%`) | `9/9` |

Per-symbol 92d Headline net return and 1m MTM MDD (`1.0x` PM capital): `CRCL` `+1.84%` (`0.50%`), `MSTR` `+1.82%` (`1.20%`), `INTC` `+1.56%` (`0.84%`), `GOOGL` `+1.38%` (`0.42%`), `SNDK` `+0.87%` (`0.41%`), `NVDA` `+0.83%` (`0.25%`), `MU` `+0.70%` (`0.47%`), `TSLA` `+0.67%` (`0.45%`), and `SPCX` `+0.41%` (`0.37%`). Excluding 3x leveraged ETFs (`SOXL`, `SOXS`, `KORU`) removed the only two losing carry pairs (`SOXS -0.73%`, `KORU -0.63%`).

## Observed, inferred, and unknown summary

### Observed

- Only `TS-PM2` (fixed strictly negative funding exit, 9 single stocks) cleared both Headline and Stress costs broadly (`9/9` symbols positive, `0.19%` 1m MTM MDD).
- Binance `bStocks` (`*BUSDT`) are eligible as Portfolio Margin collateral (public Binance documentation indicates ~50% baseline collateral ratio for major equity tokens, with no direct spot borrowing of `*B` tokens).
- `NVDAUSDT`, `GOOGLUSDT`, and `MUUSDT` all emitted 6 non-8h (`interval=1`) funding rows on ex-dividend dates inside Dev.

### Inferred

- Under Binance Portfolio Margin (`15%` USDT buffer plus `85%` deployed into `*BUSDT` at a conservative `45%` haircutted collateral ratio), unified collateral (`53.25%` of equity) comfortably covers maintenance margin (`~4.25%`) on an `0.85x` USD-M perpetual short (`uniMMR ~ 12.5x`).
- Because `TS-PM2` yields `+4.44%` APR (`+3.77%` at `0.85x` deployment) while crypto `PM1` yields `+15.53%` APR when active, `TS-PM2` is strongest as a low-correlation idle-USDT sleeve deployed when crypto `PM1` is flat, or restricted to higher-funding single stocks (`CRCL`, `MSTR`, `INTC`, `GOOGL`) once verified against a pinned collateral-ratio snapshot.

### Unknown

- Exact real-time Portfolio Margin collateral ratios, VIP 0 to 2 liquidity-tier caps, and sub-wallet Auto-Repay behavior for each `*B` asset (`NVDAB`, `CRCLB`, `MSTRB`, `GOOGLB`, `INTCB`).
- Exact dividend cash credit timing and tax withholding on `*BUSDT` spot versus `-SpecialDividend` perp funding on ex-dividend dates.
- Holdout (`2026-11-01` to present) performance of `TS-PM2`.
