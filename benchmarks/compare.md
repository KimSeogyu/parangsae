# Benchmarks and comparison

## Speed

Run the Go micro-benchmarks yourself:

```bash
go test -bench=. -benchmem ./benchmarks/...
```

The benchmark suite (`benchmarks/`) exercises `internal/runtime.Run`, `internal/ledger.GLControl` O(1) double-entry accounting, L1/L2 book matching, `internal/storage/parquet` streaming, and `internal/court` P1 causality checks.

`./scripts/verify.sh bench` measures the full `parangsae court` CLI wall-clock time on real Parquet datasets (`etf_cta`, `etf_risk_parity`, `tender`) plus the synthetic 5-ETF `bench_p3` workload under `GOMAXPROCS=$(nproc)` and `GOMAXPROCS=2`. Because the real datasets live outside Git (`.parangsae_data/realdata_20261224`), `bench` requires `PARANGSAE_REALDATA_DIR` or a local real-data copy.

## Historical Final Equity Reference vs Backtrader and NautilusTrader

Five monthly KRX ETF strategies, 2013 to 2024, 100,000,000 KRW at the start, 3% on idle cash, benchmark `069500` (recorded on the `legacy (v1)` baseline; in `v2`, [`krx_etf_campaign_test.go`](../internal/court/krx_etf_campaign_test.go) holds the Parquet/v2 reconciliation harness).

**You cannot reproduce this table from a fresh clone alone.** The historical price dataset and the Backtrader/NautilusTrader scripts are not committed in Git. Treat the figures below as historical reference values.

| Strategy | Engine / Mode | Final Equity (KRW) | CAGR | Raw Sharpe | Excess Sharpe (300 bps Rf) | Max Drawdown | Cap Rejections (Total Rej) |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| `etf_equal_weight` | parangsae (`LiquidityETFLP`) | 207,991,781 | 6.30% | 0.8539 | 0.4526 | 18.85% | 0 (10) |
| `etf_equal_weight` | Backtrader (`matched`) | 208,683,103 | 6.33% | 0.8648 | 0.4703 | 18.76% | 0 |
| `etf_equal_weight` | NautilusTrader (`default`) | 208,161,612 | 6.30% | 0.8633 | 0.4682 | 18.70% | 0 |
| `etf_equal_weight` | parangsae (`LiquidityVolumeCap`, 2026-12-22) | 208,043,557 | 6.30% | 0.8648 | 0.4686 | 18.85% | 53 |
| `etf_risk_parity_v2` | parangsae (`LiquidityETFLP`) | 150,282,866 | 3.46% | 1.3648 | 0.1695 | 7.00% | 0 (4) |
| `etf_risk_parity_v2` | Backtrader (`matched`) | 149,989,197 | 3.44% | 1.2846 | 0.1840 | 7.03% | 0 |
| `etf_risk_parity_v2` | NautilusTrader (`default`) | 149,395,964 | 3.40% | 1.3573 | 0.1815 | 7.11% | 0 |
| `etf_risk_parity_v2` | parangsae (`LiquidityVolumeCap`, 2026-12-22) | 150,227,174 | 3.45% | 1.3805 | 0.2007 | 7.00% | 157 |
| `etf_tsmom_12_1` | parangsae (`LiquidityETFLP`) | 162,107,192 | 4.11% | 0.8207 | 0.2281 | 14.69% | 0 (3) |
| `etf_tsmom_12_1` | Backtrader (`matched`) | 159,085,233 | 3.95% | 0.7833 | 0.2109 | 14.68% | 0 |
| `etf_tsmom_12_1` | NautilusTrader (`default`) | 159,019,369 | 3.94% | 0.7941 | 0.2127 | 14.95% | 0 |
| `etf_tsmom_12_1` | parangsae (`LiquidityVolumeCap`, 2026-12-22) | 161,109,781 | 4.06% | 0.8219 | 0.2358 | 14.69% | 229 |
| `etf_trend_10m` | parangsae (`LiquidityETFLP`) | 175,083,991 | 4.78% | 1.0083 | 0.3757 | 7.60% | 0 (6) |
| `etf_trend_10m` | Backtrader (`matched`) | 174,691,568 | 4.76% | 0.9863 | 0.3813 | 7.42% | 0 |
| `etf_trend_10m` | NautilusTrader (`default`) | 173,478,328 | 4.70% | 0.9995 | 0.3780 | 7.47% | 0 |
| `etf_trend_10m` | parangsae (`LiquidityVolumeCap`, 2026-12-22) | 175,653,024 | 4.81% | 1.0279 | 0.4023 | 7.61% | 290 |
| `etf_relative_strength` | parangsae (`LiquidityETFLP`) | 223,152,967 | 6.92% | 0.5849 | 0.3516 | 30.15% | 0 (8) |
| `etf_relative_strength` | Backtrader (`matched`) | 234,929,660 | 7.38% | 0.6169 | 0.3907 | 26.72% | 0 |
| `etf_relative_strength` | NautilusTrader (`default`) | 227,074,281 | 7.08% | 0.6004 | 0.3716 | 27.71% | 0 |
| `etf_relative_strength` | parangsae (`LiquidityVolumeCap`, 2026-12-22) | 207,295,467 | 6.27% | 0.5480 | 0.3152 | 32.91% | 440 |

Difference of final equity, `LiquidityETFLP` row against the other engine:

| Strategy | vs Backtrader | vs NautilusTrader |
| --- | ---: | ---: |
| `etf_equal_weight` | -0.33% | -0.08% |
| `etf_risk_parity_v2` | +0.20% | +0.59% |
| `etf_tsmom_12_1` | +1.90% | +1.94% |
| `etf_trend_10m` | +0.22% | +0.93% |
| `etf_relative_strength` | -5.01% | -1.73% |

- `LiquidityETFLP` has **no fill size limit** (used only by default for KRX ETFs under `TrackBetaAudit`). `TrackAlpha` refuses `etf_lp` and enforces `volume_cap`.
- All five strategies pass the beta audit and are refuted by the alpha court. See the [campaign report](../research/reports/2026-12-22-strategy-campaign.md).

## Differences in design

| | parangsae | NautilusTrader |
| --- | --- | --- |
| Prices and money | Fixed point, `Int128` ticks of `10^-12` | Fixed point, `i64` or `i128` ([source](https://github.com/nautechsystems/nautilus_trader/blob/develop/crates/model/src/types/price.rs)) |
| Ledger | O(1) double-entry `GLControl`, multi-currency & linear Perp | Account/position events |
| HTML report | One offline file (`--report-html`) | One self-contained file (`create_tearsheet`, [docs](https://github.com/nautechsystems/nautilus_trader/blob/develop/docs/concepts/visualization.md)) |

What `parangsae` adds to a backtest is the [court](../docs/court.md): reruns with mutated future data (P1), raw-price & conservation verification (P2), delay/cost/top-1 removal stress (P3), HAC-adjusted DSR & single-shot holdout sealing with Ed25519-signed receipts (P4).
