# parangsae

[![Go 1.27](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![License: Apache-2.0](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](./LICENSE)
[![CI](https://github.com/KimSeogyu/parangsae/actions/workflows/ci.yml/badge.svg)](https://github.com/KimSeogyu/parangsae/actions/workflows/ci.yml)
[![TLA+ TLC](https://github.com/KimSeogyu/parangsae/actions/workflows/tla.yml/badge.svg)](https://github.com/KimSeogyu/parangsae/actions/workflows/tla.yml)

**Go quantitative backtesting, epistemic verification, and live execution engine.**

`parangsae` unifies a bitemporal `Causal[T]` event kernel, exact `10^8` integer fixed-point accounting with per-step `math/big.Int` balance-sheet conservation, L1/L2 order-book matching, multi-currency perpetual futures, TLA+-verified architecture and order-lifecycle invariants, and an adversarial **2-Track Epistemic Court** designed to refute false edges before capital is risked.

```bash
go get github.com/KimSeogyu/parangsae
```

## Key Capabilities

- **Zero-Lookahead Bitemporal Kernel**: Market bars, L1/L2 order books, corporate actions, and amendment-linked disclosures flow as immutable `timeline.Fact(EventTs, AvailableTs, ReceivedTs, Seq)` values sealed behind `timeline.Causal[T]` and enforced at compile-test time by `internal/archcheck`.
- **Exact `10^8` Integer Money Path**: Core accounting, engine matching, execution, and broker adapters forbid `float32`/`float64` and `unsafe`. Every simulation step checks 0-tick `math/big.Int` / `math/big.Rat` conservation (`VerifyConservation`, `VerifyMultiConservation`) and rolls back atomically on errors.
- **2-Track Epistemic Court**:
  - **Alpha Court (`TrackAlpha`)**: 4-proposition refutation over Causality (P1), Real Fills & Conservation (P2), Fragility & Top-1 Outlier Survival (P3), and Hash-Chained Multiple-Testing `DSR >= 0.95` + Single-Shot Sealed Holdout (P4) yielding `PROVEN_VALID` | `DEV_PASS` | `UNCOUNTED_PASS` | `REFUTED`.
  - **Portfolio / Beta Audit (`TrackBetaAudit`)**: Evaluates causality (P1), conservation (P2), delay/cost survival (P3-Audit), and Raw/Excess Sharpe, CAGR, Tracking Error, Information Ratio, and Beta (P4-Audit) yielding `AUDIT_PASS` | `AUDIT_FAIL` without burning single-shot holdouts or masquerading as alpha.
- **L1/L2 Order Book & Multi-Currency Perps**: Deterministic `TradeTick`, `QuoteL1`, and `OrderBookL2` (snapshot + delta) book-walking matcher (`TIFIOC`, `TIFFOK`, `TIFDay`, `TIFGTC`) alongside `KRW`/`USD`/`USDT` FX balances, initial/maintenance margin, periodic funding, and mark-price liquidation.
- **Zero-API-Key Data Loaders & Offline Tearsheets**: Import plain CSV, Yahoo Finance, Binance Vision klines/funding, or L1/L2 feeds directly into canonical bitemporal JSONL streams and render single-file zero-CDN HTML tearsheets (`--report-html`) or side-by-side multi-strategy comparisons (`parangsae compare`).
- **Flag-Gated Global Broker Execution**: Shared engine/WAL architecture (`OrderLifecycle.tla`, startup reconciliation, `paper`/`live`/`sim` mode gating, isolated `secrets.env`) across KIS OpenAPI (KRX), Alpaca, Interactive Brokers (IBKR), and Binance Spot/Perps.

## Architecture & Package Map

```text
  CSV / Yahoo / Binance / L2 / OpenDART / KIS
                       │
                       ▼
          data  ──▶  timeline.Stream (sealed Causal[T])
                       │
                       ▼
       strategy ──▶  engine.Run (10^8 fixed-point + big.Int conservation)
                       │
         ┌─────────────┴─────────────┐
         ▼                           ▼
       court                       report
  (Alpha P1-P4 / Beta Audit)   (Offline HTML Tearsheet & Compare)
         │
         ▼ (PROVEN_VALID receipt + WAL + startup reconciliation)
       broker (KIS / Alpaca / IBKR / Binance — paper | live | sim)
```

| Public Package | Role | Floating-Point Policy |
| --- | --- | --- |
| [`fixed`](./fixed) | `10^8` fixed-point types (`Price`, `Qty`, `Cash`, `Notional`, `Bps`) & checked 128-bit math | Forbidden (`no_float`) |
| [`timeline`](./timeline) | Bitemporal timestamps, calendar dates, `Fact`, `Stream`, sealed `Causal[T]` | Forbidden (`no_float`) |
| [`instrument`](./instrument) | Market presets (`KRX_*`, `US`, `Crypto*`), `CostSchedule`, `LiquidityPolicy` | Forbidden (`no_float`) |
| [`strategy`](./strategy) | Idiomatic `Strategy` interface, bar/L2 accessors, float-to-fixed order builders | Allowed (converts to `fixed`) |
| [`data`](./data) | Zero-API-key CSV, Yahoo Finance, Binance Vision, and L1/L2 JSONL/CSV importers | Forbidden (`no_float`) |
| [`engine`](./engine) | Causal deterministic backtest runner, `Config`, `Result`, fills, trade PnLs | Forbidden (`no_float`) |
| [`court`](./court) | `TrackAlpha` (P1–P4) & `TrackBetaAudit` (`Judge`, `Verdict`, `BetaAuditMetrics`) | Allowed |
| [`report`](./report) | Single-file offline HTML tearsheets & `UNCOUNTED` multi-strategy `Compare` | Allowed |
| [`broker`](./broker) | Public broker facade (KIS, Alpaca, IBKR, Binance) over `GuardedExecutor` | Forbidden (`no_float`) |

## 2-Track Epistemic Court Summary

| Verdict | Track | Meaning | Eligible for `--mode=live`? |
| --- | --- | --- | --- |
| `PROVEN_VALID` | `TrackAlpha` | Passed P1–P3, canonical `trials.jsonl` `DSR >= 0.95`, and single-shot Holdout | **Yes** |
| `DEV_PASS` | `TrackAlpha` | Passed P1–P3 and counted dev P4 (`DSR >= 0.95`) with Holdout still sealed | No |
| `UNCOUNTED_PASS` | `TrackAlpha` | Passed dev gates in a scratch/uncounted run (`--scratch-trial-log`) | No |
| `REFUTED` | `TrackAlpha` | Failed at least one proposition in P1–P4 | No |
| `AUDIT_PASS` | `TrackBetaAudit` | Passed P1 causality, P2 conservation, P3-Audit survival, and P4-Audit metrics | No |
| `AUDIT_FAIL` | `TrackBetaAudit` | Failed at least one audit proposition | No |

## 5-Minute Quickstart

Run the bundled KRX ETF rebalance example (zero API keys required):

```bash
go run ./examples/etf_rebalance
```

Or import any OHLCV CSV, judge/compare strategies, and generate an offline HTML tearsheet via the CLI:

```bash
go build -o ./parangsae ./cmd/parangsae

# 1. Convert an OHLCV CSV into a canonical bitemporal JSONL stream
grep -E '^(date|.*,069500,)' examples/etf_rebalance/sample.csv > /tmp/prices.csv
./parangsae import --format csv --input /tmp/prices.csv --output /tmp/stream.jsonl --symbol 069500 --market KRX_ETF

# 2. Evaluate under TrackBetaAudit and render a standalone offline HTML tearsheet
printf "# Quickstart Demo Prereg\n" > /tmp/demo_prereg.md
./parangsae court \
  --strategy etf_cta \
  --market KRX_ETF \
  --track beta_audit \
  --liquidity-policy etf_lp \
  --benchmark 069500 \
  --hypothesis quickstart_demo \
  --prereg /tmp/demo_prereg.md \
  --scratch-trial-log /tmp/scratch_trials.jsonl \
  --stream /tmp/stream.jsonl \
  --report-html /tmp/tearsheet.html

# 3. Compare multiple strategies side-by-side (strictly UNCOUNTED)
./parangsae compare \
  --strategies etf_cta,etf_risk_parity \
  --market KRX_ETF \
  --track beta_audit \
  --liquidity-policy etf_lp \
  --benchmark 069500 \
  --stream /tmp/stream.jsonl \
  --report-html /tmp/compare.html
```

See [docs/quickstart.md](./docs/quickstart.md) for the full Go SDK quickstart (`examples/etf_rebalance` in 36 lines and `examples/sma_crossover` in 39 lines, both `< 40` lines of Go).

## Performance & Cross-Engine Reconciliation

Benchmarked on Apple M3 Pro (11 cores, Go 1.27, `-benchtime=200ms`):

- **Bar Throughput**: `2,262,651 bars/sec` (`445 us/op` over 4 symbols x 252 bars with per-step `big.Int` conservation)
- **L2 Book-Walking Matcher**: `270,048 ticks/sec` (`741 us/op` over 200 snapshot+delta L2 updates)
- **Ledger Conservation Check**: `410.3 ns/op`, **`0 B/op`, `0 allocs/op`** (`1,854 ns/op` multi-currency perp + FX)
- **KRX Multi-ETF Campaign (2013–2024)**: With `LiquidityETFLP`, all 5 benchmark strategies reconcile to within `0.08%–1.94%` final equity and `0.01–0.04` Raw Sharpe of Backtrader and NautilusTrader with **0 participation-cap rejections** (vs 53–440 rejections pre-v1.0).

See [benchmarks/compare.md](./benchmarks/compare.md) for full tables and `go test -bench=. -benchmem ./benchmarks/...` reproduction commands.

## Documentation

- [5-Minute Quickstart](./docs/quickstart.md) — Zero-API-key CSV/Yahoo/Binance import, custom Go strategy, HTML tearsheets, and `compare`
- [System Architecture](./docs/architecture.md) — Bitemporal `Causal[T]`, `10^8` fixed-point `big.Int` conservation, L1/L2 matcher, multi-currency perps, and TLA+ specs
- [Epistemic Court & Beta Audit](./docs/court.md) — P1–P4 Alpha Court, `TrackBetaAudit`, preregistration, and DSR gating
- [Brokers & Live Safety](./docs/brokers.md) — KIS, Alpaca, IBKR, Binance setup, `GuardedExecutor` WAL, startup reconciliation, and `secrets.env`
- [Benchmarks & Comparison](./benchmarks/compare.md) — Throughput microbenchmarks and NautilusTrader/Backtrader reconciliation
- [Contributing](./CONTRIBUTING.md) — Guardrails, dual-scope comments, `no_float` rules, and PR checklist

## Verification

Run the single-source-of-truth verification suite (formatting, `go vet`, file-size limits, `golangci-lint`, `deadcode`, `-race` tests, append-only `trials.jsonl` check, and TLC model checking of `ArchitecturePolicy.tla`, `ManifestWrite.tla`, `OrderLifecycle.tla`, and `MultiCurrencyPerp.tla`):

```bash
./scripts/verify.sh
```

## License

Licensed under the [Apache License, Version 2.0](./LICENSE).
