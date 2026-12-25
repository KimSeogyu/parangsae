# parangsae

[![Go 1.27](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![License: Apache-2.0](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](./LICENSE)
[![CI](https://github.com/KimSeogyu/parangsae/actions/workflows/ci.yml/badge.svg)](https://github.com/KimSeogyu/parangsae/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/KimSeogyu/parangsae.svg)](https://pkg.go.dev/github.com/KimSeogyu/parangsae)

**A Go backtester that tries to prove your trading strategy wrong.**

You write a strategy in Go using the unified `parangsae` facade. `parangsae` replays bitemporal market data through it, keeps the books in `Int128` (`10^12`) double-entry integer arithmetic (`GLControl`), and then attacks the result: it mutates future prices, books, corporate actions, and filings to see whether the strategy peeked (P1), checks raw fills and O(1) ledger conservation (P2), delays every order by one bar, doubles transaction costs, and drops the top-1 underlying contributor (P3), and adjusts for multiple testing with HAC-DSR and a single-shot sealed holdout (P4).

It supports KRX equities/ETFs, US equities (dev/audit), and crypto spot & linear perpetual futures (`MarginCross` / `MarginIsolated`) over pure-Go Parquet streaming datasets.

## Quickstart

You need Go 1.27 or later. You do not need an API key or external market data; the bundled examples run on embedded synthetic data.

```bash
git clone https://github.com/KimSeogyu/parangsae.git
cd parangsae
go run ./examples/etf_rebalance
```

This holds two KRX ETFs at equal weight over 20 synthetic sessions and prints:

```text
FinalEquity=106720359.375070590235
VERDICT: AUDIT_PASS | Strategy=etf_equal_weight | Hypothesis=etf_rebalance_demo | M=1 | Prereg=
  [TRUE ] P1: 0-ULP prefix hash invariance across future market, book, disclosure, corp_action, series, funding & fx mutations
  [TRUE ] P2: 0-ULP conservation & fresh marks across 32 fills (0 rejected)
  [TRUE ] P3: final=106720359.375070590235 > 0; survives +1bar(106394206.237036004654), 2x_cost(106590386.127946996192)
  [TRUE ] P4: raw_sr=157.732888 ex_sr=152.403167 cagr=1.410588 vol=0.005588 mdd=0 rejected=0
```

Other bundled examples:

- `go run ./examples/sma_crossover`: moving-average crossover (`NewSMAOperator`) on two synthetic US stocks.
- `go run ./examples/split_and_dividend`: buy-and-hold across a 4:1 stock split and cash dividend (`NewSplitFact`, `NewDividendFact`).
- `go run ./examples/crypto_funding_carry`: BTC/ETH spot + linear perpetual carry using `NewFundingCarryOperator`.

See the [quickstart guide](./docs/quickstart.md) to write your own strategy, import CSV/Binance/Yahoo datasets into Parquet manifests, render offline HTML tearsheets, and run the command-line tool.

## Concepts

**Facts carry explicit timing.** Every bar, trade tick, L1/L2 book update, filing, corporate action, FX rate, funding rate, mark/index print, and series observation is a `144 B` `Fact` with `SourceEvent`, `SourceAvailable`, `LocalReceived`, and `IngestSeq`, gated by `Causal[T]`. See [architecture](./docs/architecture.md).

**Money is `Int128` (`10^12`).** Prices, quantities, cash, margin, and fees use `128`-bit integer arithmetic at `10^-12` scale with O(1) double-entry `GLControl` conservation (`ΣDebit == ΣCredit`, `|RoundingDust| <= 1 ULP`).

**Two kinds of verdict.** See [the court](./docs/court.md).

| Track | Question | Verdicts |
| --- | --- | --- |
| `TrackBetaAudit` | Is this portfolio computed correctly, and does it survive delay and doubled costs? | `AUDIT_PASS`, `AUDIT_FAIL` |
| `TrackAlpha` | Does it beat idle cash by more than luck, given asset-class trial count `M`? | `PROVEN_VALID`, `DEV_PASS`, `UNCOUNTED_PASS`, `REFUTED` |

## Limits

- **Live execution & safety gates (Phase 2a).** `internal/execution` drives `parangsae live` (`--mode=paper|live`, single-`Realm` and KIS multi-sleeve `--sleeves-config`) and `parangsae emergency-flatten` (`--reduce-only`) over `internal/venue/kis`, `internal/venue/binance` (Spot and USD-M Perp), and OpenDART live polling (`opendart/live_feed.go`), enforcing `0700` `Realm` isolation, `WAL-First` persistence, startup reconciliation, MTM/feed kill-switches, and Ed25519 `PROVEN_VALID` receipt verification (`--allow-unverified` is permanently removed). In Phase 2b–3b, `--hedge-group-config` adds multi-`Realm` Cross-Realm Risk Coordinator execution, and `internal/venue/hyperliquid` adds Hyperliquid L1 / HIP-3 Perpetual execution under `OnChainCLOBProtocol` (`tx_sign`). See [brokers](./docs/brokers.md).
- **Multi-currency & perpetuals.** `GLControl` and `internal/runtime` support multi-currency cash, FX conversion, funding rates, and linear perpetual futures (`MarginCross` and `MarginIsolated`) across `RunBacktest`, `RunCourt`, and `parangsae court`.
- **Short selling.** Short orders require a locate ID (`Intent.LocateID`) or `AllowShort` on the listing; unlocated short orders are rejected (`ErrLocateRequired`).
- **Counted alpha verdicts (`DEV_PASS`, `PROVEN_VALID`)** are possible only inside a clone or fork whose root `go.mod` declares `module github.com/KimSeogyu/parangsae`, with preregistration in `research/prereg/` and canonical `research/prereg/trials.jsonl` (`PROVEN_VALID` additionally requires a `0600` local Ed25519 signing key). External Go modules reach at most `UNCOUNTED_PASS`. `US_EQUITY` holdout unlocks are forbidden on `TrackAlpha`.
- **KRX ETF fills in beta audits.** Under `TrackBetaAudit` for KRX ETF-only universes, `auto` liquidity policy resolves to `etf_lp` (no bar-volume fill cap). `TrackAlpha` refuses `etf_lp` and enforces `volume_cap` (`--max-participation-bps`).
- **Timestamps without a time zone** are parsed in the local calendar of the listing's `ExecutionCalendar` (`KRX` = KST, `NYSE` = US/Eastern, `24x7` = UTC).
- **Intraday bars** (`1m`, `5m`, `15m`, `1h`, `1d`) fill on the next bar opening after order submission (`FillDelayBars >= 1`).
- **No release tag yet.** `go get github.com/KimSeogyu/parangsae` resolves to a commit until a version tag is published.

## Use it as a library

```bash
go get github.com/KimSeogyu/parangsae
```

The root package `github.com/KimSeogyu/parangsae` exposes the public Go research facade:

- Market & portfolio primitives: `Realm`, `InstrumentID`, `Fact`, `Intent`, `PortfolioView`, `Causal[T]`, `CausalFact`, `Strategy`
- Causal signal operators (`internal/signal` wrappers): `SignalOperator`, `NewSMAOperator`, `NewEMAOperator`, `NewVolOperator`, `NewFundingCarryOperator`, `NewCSRankOperator`, `NewCSZScoreOperator`, `NewWinsorizeOperator`, `NewVolTargetWeightsOperator`, `NewRegime4AxisOperator`
- Fact builders & loaders: `LoadOHLCVCSV`, `NewBarFact`, `NewDividendFact`, `NewSplitFact`, `NewFundingRateFact`, `NewMarkIndexFact`, `NewFXRateFact`, `NewUniverseStatusFact`, `NewSeriesFact`
- Order helpers & runners: `MarketBuy`, `MarketSell`, `CancelOrder`, `RebalanceWeights`, `RunBacktest`, `RunCourt`, `FormatVerdict`

## Command-line tool (`cmd/parangsae`)

`parangsae` provides seven subcommands: `collect` (KRX daily collection & `--check-creds`), `import` (Parquet dataset ingestion), `export-jsonl` (canonical dev Parquet-to-JSONL export), `court` (adversarial P1–P4 refutation & Ed25519 receipt issuance), `compare` (uncounted side-by-side ranking & HTML report), `live` (`Realm`-isolated live/paper execution over KIS, Binance Spot/USD-M Perp, Hyperliquid L1/HIP-3 Perp, OpenDART live feed, and `--hedge-group-config`), and `emergency-flatten` (online/offline `--reduce-only` position liquidation). See the [command-line reference](./cmd/parangsae/README.md).

## Documentation

- [Quickstart guide](./docs/quickstart.md)
- [Architecture](./docs/architecture.md)
- [Court and beta audit](./docs/court.md)
- [Brokers and live safety](./docs/brokers.md)
- [Command-line reference](./cmd/parangsae/README.md)
- [Benchmarks and comparison with other engines](./benchmarks/compare.md)
- [Research records](./research/README.md)
- [Contributing](./CONTRIBUTING.md)

## License

[Apache License 2.0](./LICENSE)
