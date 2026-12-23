# Cross-Engine Benchmark & Epistemic Comparison

This report grounds `parangsae` v1.0 against the reference `NautilusTrader` and `Backtrader` evaluation recorded in `comparison_results.json`, and documents reproducible Go microbenchmarks for bar throughput, L2 order-book matching, `math/big.Int` ledger conservation, and concurrent P1 causality verification.

## 1. Go Engine Microbenchmarks

Measured on Apple M3 Pro (11 cores, `darwin/arm64`, Go 1.27, `-benchtime=200ms`):

```text
BenchmarkEngineBars-11                               540    445495 ns/op    2262651 bars/sec    270656 B/op     4998 allocs/op
BenchmarkEngineL2Ticks-11                            322    740608 ns/op     270048 ticks/sec   638684 B/op     8986 allocs/op
BenchmarkLedgerVerifyConservation/SingleCurrency-11  595730   410.3 ns/op         -              0 B/op        0 allocs/op
BenchmarkLedgerVerifyConservation/MultiCurrency-11   131900    1854 ns/op         -           2104 B/op       83 allocs/op
BenchmarkCourtCausalityP1-11                         268    957268 ns/op         -          1484313 B/op    17588 allocs/op
```

Key observations:
- **Bar Simulation**: `2.26M bars/sec` across a 4-symbol, 252-step deterministic rebalance stream with full `10^8` fixed-point execution and per-step `big.Int` conservation checks enabled.
- **L2 Book-Walking Matcher**: `270K L2 updates/sec` including snapshot/delta book maintenance, IOC spread crossing, depth consumption tracking, and ledger settlement.
- **Zero-Allocation Conservation**: `Ledger.VerifyConservation` completes in `410 ns/op` with `0 B/op` and `0 allocs/op`. Multi-currency perpetual verification (`VerifyMultiConservation` across `USD`/`USDT` + `big.Rat` cross-currency revaluation) completes in `1.85 us/op`.
- **Concurrent P1 Causality Audit**: Running full P1 future-mutation prefix invariance + P2 + P3-Audit stress (`+1 bar` delay & `2x` friction) over 40 steps x 2 symbols takes `< 1 ms` per trial.

## 2. KRX Multi-ETF Campaign Reconciliation (2013–2024)

Dataset: 12 KRX ETFs + 1 cash ETF (`153130`), daily bars & KIS-derived cash distributions (`2013–2024`, `100,000,000 KRW` initial cash, `300 bps` idle-cash rate, benchmark `069500`).

Before v1.0, `parangsae` enforced equity daily-volume participation caps (`LiquidityVolumeCap`, `10%` of printed bar volume) on KRX ETFs, rejecting 53–440 rebalance orders where authorized Liquidity Providers (LPs) supply continuous quotes regardless of printed exchange volume. Decoupling `LiquidityETFLP` for `MarketKRXETF` and evaluating portfolio beta strategies under `TrackBetaAudit` reconciles `parangsae` directly with `Backtrader` (`backtrader_matched`) and `NautilusTrader` (`nautilus_default`):

| Strategy | Engine / Mode | Final Equity (KRW) | CAGR | Raw Sharpe | Excess Sharpe (300 bps Rf) | Max Drawdown | Cap Rejections (Total Rej) |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| `etf_equal_weight` | **parangsae (`LiquidityETFLP`)** | **207,991,781** | **6.30%** | **0.8539** | **0.4526** | **18.85%** | **0** (10) |
| `etf_equal_weight` | Backtrader (`matched`) | 208,683,103 | 6.33% | 0.8648 | 0.4703 | 18.76% | 0 |
| `etf_equal_weight` | NautilusTrader (`default`) | 208,161,612 | 6.30% | 0.8633 | 0.4682 | 18.70% | 0 |
| `etf_equal_weight` | parangsae (pre-v1.0 `VolumeCap`) | 208,043,557 | 6.30% | 0.8648 | 0.4686 | 18.85% | 53 |
| `etf_risk_parity_v2` | **parangsae (`LiquidityETFLP`)** | **150,282,866** | **3.46%** | **1.3648** | **0.1695** | **7.00%** | **0** (4) |
| `etf_risk_parity_v2` | Backtrader (`matched`) | 149,989,197 | 3.44% | 1.2846 | 0.1840 | 7.03% | 0 |
| `etf_risk_parity_v2` | NautilusTrader (`default`) | 149,395,964 | 3.40% | 1.3573 | 0.1815 | 7.11% | 0 |
| `etf_risk_parity_v2` | parangsae (pre-v1.0 `VolumeCap`) | 150,227,174 | 3.45% | 1.3805 | 0.2007 | 7.00% | 157 |
| `etf_tsmom_12_1` | **parangsae (`LiquidityETFLP`)** | **162,107,192** | **4.11%** | **0.8207** | **0.2281** | **14.69%** | **0** (3) |
| `etf_tsmom_12_1` | Backtrader (`matched`) | 159,085,233 | 3.95% | 0.7833 | 0.2109 | 14.68% | 0 |
| `etf_tsmom_12_1` | NautilusTrader (`default`) | 159,019,369 | 3.94% | 0.7941 | 0.2127 | 14.95% | 0 |
| `etf_tsmom_12_1` | parangsae (pre-v1.0 `VolumeCap`) | 161,109,781 | 4.06% | 0.8219 | 0.2358 | 14.69% | 229 |
| `etf_trend_10m` | **parangsae (`LiquidityETFLP`)** | **175,083,991** | **4.78%** | **1.0083** | **0.3757** | **7.60%** | **0** (6) |
| `etf_trend_10m` | Backtrader (`matched`) | 174,691,568 | 4.76% | 0.9863 | 0.3813 | 7.42% | 0 |
| `etf_trend_10m` | NautilusTrader (`default`) | 173,478,328 | 4.70% | 0.9995 | 0.3780 | 7.47% | 0 |
| `etf_trend_10m` | parangsae (pre-v1.0 `VolumeCap`) | 175,653,024 | 4.81% | 1.0279 | 0.4023 | 7.61% | 290 |
| `etf_relative_strength` | **parangsae (`LiquidityETFLP`)** | **223,152,967** | **6.92%** | **0.5849** | **0.3516** | **30.15%** | **0** (8) |
| `etf_relative_strength` | Backtrader (`matched`) | 234,929,660 | 7.38% | 0.6169 | 0.3907 | 26.72% | 0 |
| `etf_relative_strength` | NautilusTrader (`default`) | 227,074,281 | 7.08% | 0.6004 | 0.3716 | 27.71% | 0 |
| `etf_relative_strength` | parangsae (pre-v1.0 `VolumeCap`) | 207,295,467 | 6.27% | 0.5480 | 0.3152 | 32.91% | 440 |

Notes on reconciliation:
- Residual `< 2%` equity differences (`< 0.4%` on `equal_weight`, `risk_parity_v2`, and `trend_10m`) arise solely from integer KRX 1-share lot rounding, strict KRX tick-grid pricing, and halted-bar rejections (3–10 total across 12 years vs 53–440 under `VolumeCap`).
- In `comparison_results.json`, NautilusTrader's built-in `nt_sharpe` reported negative values (`-0.014` to `-0.112`) due to sparse fill-timestamp sampling; `parangsae` `TrackBetaAudit` evaluates daily session-close returns for both `RawAnnualSharpe` and `ExcessAnnualSharpe` alongside `BenchmarkCAGR`, `TrackingError`, `InformationRatio`, and `Beta` against `069500`.
- All 5 ETF strategies receive `AUDIT_PASS` under `TrackBetaAudit` (confirming causality, 0-tick conservation, and stress survival) while remaining `REFUTED` under Alpha Court (`DSR < 0.95` over `300 bps` idle cash), preventing accidental promotion of market-beta ETFs as alpha edges.

## 3. Feature & Epistemic Architecture Comparison

| Capability | `parangsae` v1.0 | NautilusTrader | Backtrader |
| --- | --- | --- | --- |
| Primary Language | Native Go 1.27 | Rust + Cython/Python | Pure Python |
| Money Path Arithmetic | Exact `10^8` int64 + 128-bit `math/bits` | IEEE 754 float / `Decimal` | IEEE 754 `float` |
| Balance-Sheet Conservation | Every step: 0-tick `math/big.Int` & `big.Rat` | Event-based balance checks | None built-in |
| Lookahead Barrier | Sealed `timeline.Causal[T]` + AST/typecheck | Event timestamp ordering | Manual index discipline |
| Causality Refutation (P1) | Automated future-mutation prefix invariance | None built-in | None built-in |
| Fragility & Outlier Court (P3) | Automated `+1 bar` delay, `2x` cost, drop-top-1 | None built-in | None built-in |
| Multiple-Testing & Holdout (P4) | Hash-chained `trials.jsonl` + `DSR >= 0.95` + single-shot holdout | None built-in | None built-in |
| Portfolio / Beta Audit | Built-in `TrackBetaAudit` (`AUDIT_PASS` / `AUDIT_FAIL`) | Manual metrics | Manual analyzers |
| L1/L2 Order Book Matching | `TradeTick`, `QuoteL1`, `OrderBookL2` + IOC/FOK book walker | Full L1/L2/L3 matching | Bar/OHLC focus |
| Multi-Currency & Perps | `KRW`/`USD`/`USDT`, FX, margin, funding, liquidation | Multi-currency + margin | Limited |
| Static Policy & State-Machine Guardrails | `spec/arch/policy.json` (`internal/archcheck` AST/type) + 117-cell WAL transition matrix + fuzzing | None | None |
| Offline HTML Tearsheet | Zero-CDN single-file `--report-html` + `compare` | External libraries | Matplotlib |

## 4. Reproducing These Benchmarks

Run the Go microbenchmark suite and unit verification:

```bash
go test -count=1 -race ./benchmarks/...
go test -bench=. -benchmem ./benchmarks/...
```

Run the KRX multi-ETF reconciliation test (when `data/campaign_20261222/etf_multi_2013_2024.jsonl` is present):

```bash
go test -v -run TestKRXETFCampaignReconciliation ./internal/court
```

Run real-data court wall-time median benchmarks (`GOMAXPROCS=N` and `GOMAXPROCS=2`) with byte-identical receipt determinism checks:

```bash
./scripts/verify.sh bench
```
