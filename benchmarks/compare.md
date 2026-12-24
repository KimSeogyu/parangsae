# Benchmarks and comparison

## Speed

Run it yourself:

```bash
go test -bench=. -benchmem ./benchmarks/...
```

Measured on 2026-12-24 with this command at commit `1b02f21`: Apple M3 Pro (11 cores, `darwin/arm64`), Go 1.27.5. The machine was also running other work (load average about 3.5), and this is a single run, so read the times as an order of magnitude.

```text
BenchmarkEngineBars-11                                 2751     447335 ns/op   2253345 bars/sec    206102 B/op    4494 allocs/op
BenchmarkEngineL2Ticks-11                              1576     751991 ns/op    265961 ticks/sec   625940 B/op    8982 allocs/op
BenchmarkEngineL2BookDepth/Levels10-11                  716    1785281 ns/op   1120832 ticks/sec  2364033 B/op   56087 allocs/op
BenchmarkEngineL2BookDepth/Levels1000-11                674    2334766 ns/op    857045 ticks/sec  2526275 B/op   56087 allocs/op
BenchmarkLedgerVerifyConservation/SingleCurrency-11 2615761      466.7 ns/op                            0 B/op       0 allocs/op
BenchmarkLedgerVerifyConservation/MultiCurrency-11   623293       1993 ns/op                         2104 B/op      83 allocs/op
BenchmarkCourtCausalityP1-11                           1412    1045344 ns/op                      1293080 B/op   16094 allocs/op
```

- `EngineBars`: a full backtest of 4 symbols over 252 bars that rebalances, with the ledger check on every step.
- `EngineL2Ticks`: 200 order book updates with orders that walk the book. `EngineL2BookDepth`: 2,000 updates of a book with 10 or 1,000 levels and no orders.
- `SingleCurrency` is the ledger check that the engine runs on every step. `MultiCurrency` checks the ledger for several currencies and perpetuals, which **no engine run uses**; its cost is not part of a backtest.
- `CourtCausalityP1`: a complete beta audit of 2 symbols over 40 steps.

`./scripts/verify.sh bench` measures the whole court on real data. The data is not in the repository, so the command fails in a fresh clone.

## Final equity against Backtrader and NautilusTrader

Five monthly KRX ETF strategies, 2013 to 2024, 100,000,000 KRW at the start, 3% on idle cash, benchmark `069500`.

**You cannot reproduce this section from the repository.** The price data and the programs that ran Backtrader and NautilusTrader are not in it. Their results are constants in [`krx_etf_campaign_test.go`](../internal/court/krx_etf_campaign_test.go), and `go test -v -run TestKRXETFCampaignReconciliation ./internal/court` is skipped without the data. Treat the figures as the author's reference values.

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

- The largest gap is `etf_relative_strength`: final equity is 5.01% below Backtrader, and the drawdown is 3.43 percentage points deeper. The cause of the gaps has not been established.
- The test passes when the result is within 2% of **one** of the two engines, so it does not catch the 5.01% gap.
- `LiquidityETFLP` has **no fill size limit**. It has 0 rejections for size because it never refuses for size, not because the market had the volume. On the `etf_relative_strength` run, 20 fills were larger than the whole volume of their day.
- The `LiquidityVolumeCap` rows are the canonical runs of 2026-12-22, made before 12 missing KRX holidays of 2013 and 2014 were added to the calendar. Current code gives slightly different values: `etf_relative_strength` ends at 206,626,998 KRW with 444 rejections.
- All five strategies pass the beta audit and are refuted by the alpha court. See the [campaign report](../research/reports/2026-12-22-strategy-campaign.md).

## Differences in design

Only points that can be checked in the source of each project:

| | parangsae | NautilusTrader |
| --- | --- | --- |
| Prices and money | Fixed point, `int64` ticks of `10^-8` | Fixed point, `i64` or `i128` ([source](https://github.com/nautechsystems/nautilus_trader/blob/develop/crates/model/src/types/price.rs)) |
| HTML report | One offline file (`--report-html`) | One self-contained file (`create_tearsheet`, [docs](https://github.com/nautechsystems/nautilus_trader/blob/develop/docs/concepts/visualization.md)) |
| Perpetuals in a backtest | No: an order for one ends the run with an error | Not compared here |

What `parangsae` adds to a backtest is the [court](../docs/court.md): reruns with changed future data, delay and doubled costs, and a trial count kept in the repository.
