# parangsae

`parangsae` is a Rust research and execution prototype for systematic trading on Binance. The original path targets USD-M `BTCUSDT` mid-frequency strategies with holds of tens of minutes to days and bars from 1 minute to 4 hours. The repository also includes multi-symbol Binance Portfolio Margin (`/papi/v1`) funding carry modules across the core, risk, sim, execution, collector, and backtest crates.

The project uses direct Rust capability/typestate types, `Kani`, `proptest`, `cucumber-rs`, and standalone TLC models so callers cannot construct invalid states or bypass permitted transitions.

This repository is for research only. Live order submission is not implemented. `crates/execution` has no network order client and exposes no `POST` order method in non-test builds. The workspace implements risk-approved offline paper execution, journaled restart replay, and multi-symbol PM carry backtesting. It also includes live public-market paper simulation (`pm_paper_live`) and pure `/papi/v1` read-only and cancel-all codecs. Strategy profitability and live readiness are not claimed.

## Design direction

Remove an invalid operation from an API instead of adding another checker for it.

- **Model state and transitions explicitly.** TLA+ models describe selected behaviors. Private state and narrow transition APIs constrain callers.
- **Make data boundaries carry meaning.** Fixed-point price and quantity types, distinct timestamps, and `Causal<T>` views keep domain assumptions visible. The causal gate admits a value only when its declared availability is at or before the decision time.
- **Keep effects and ownership narrow.** Accounting state belongs to its ledger. Code parses external data at the boundary. Dynamic conditions still require runtime validation.
- **Test those boundaries.** TLC, Kani, Gherkin, and property tests cover particular models, proof checks, and examples. They do not prove the entire system correct or establish trading edge.

The collector uses a native closed partition fold (`crates/collector/src/partition_fold.rs`) aligned with `specs/tla/ManifestWrite.tla`. Execution lifecycle transitions are written in Rust and checked against TLC models. Parquet paths, file writes, and conflict logging remain application code.

## Workspace layout

The workspace organizes code into nine crates plus specification and tooling directories.

| Component | Current scope |
| --- | --- |
| [`crates/core`](crates/core) | Fixed-point types, timestamps, causal access, bar resampling, `BTCUSDT` instrument rules, and multi-symbol PM universe (`pm_universe`) |
| [`crates/collector`](crates/collector) | Public Binance Vision archive ingestion (single and multi-symbol, `--monthly-only`), gap and checksum verification, and Parquet storage. REST and WS modules are boundaries, not working clients |
| [`crates/signals`](crates/signals) and [`crates/strategies`](crates/strategies) | Causal signals, features, and strategy families (`S01`, `S02`, `S03`, `S05`, `S06`, `H1` to `H5`, `c1`, and `astra`) |
| [`crates/sim`](crates/sim) and [`crates/backtest`](crates/backtest) | Fixed-point accounting (`Ledger`, `CarryLedger`, and multi-symbol `PmCarryLedger`), explicit fees, funding, slippage, sub-wallet borrow interest, walk-forward tooling, journaled paper replay (`paper_replay`), PM carry batch evaluation (`pm_carry_batch`) with `PmGateVerdict`, and live public-market PM paper simulation (`pm_paper_live` with `pm_carry/paper/` submodules) |
| [`crates/risk`](crates/risk) | Pure approval authority (`RiskGate` with `Qty`-typed `Reservation`, plus `PmRiskGate` with affine `PmApprovedSlice` and an epoch-exhaustion guard), conservative reservations, halt epochs, and reconciliation |
| [`crates/execution`](crates/execution) | Risk-approved offline paper orders (`PaperEngine` keyed by `ClientOrderId`), isolated carry (`CarryEngine`), two-leg PM carry slice FSM (`PmCarryEngine`), shared HMAC-SHA256 signing (`signing.rs`), signed USD-M demo codec (`demo`), and pure `/papi/v1` shadow codec, API restriction guard, reconciler, and binary WAL framing (`papi`) |
| [`crates/regime`](crates/regime) | Permission-layer placeholder (`Permission`). No classifier is implemented |
| [`specs`](specs), [`spec/arch`](spec/arch), and [`xtask`](xtask) | Behavioral models (`OrderLifecycle.tla`, `PmCarrySlice.tla`, ingest, and manifest models), Gherkin scenarios, architecture policy, and enforcement checks |

Point-in-time correctness also depends on the timestamp semantics of the source data. Read the [research read-path contract](docs/data/research-read-path.md) for availability rules, coverage, exclusions, and holdout boundaries.

## Collector

Run these commands from the repository root to download and verify public `data.binance.vision` objects without an API key or order route:

```bash
cargo run -p parangsae-collector -- vision \
	--dataset um-kline --symbol BTCUSDT --symbol ETHUSDT \
	--from 2024-09-01 --to 2024-09-02 --data-dir ./data
cargo run -p parangsae-collector -- verify \
	--symbol BTCUSDT --from 2024-09-01 --to 2024-09-02 --data-dir ./data
```

The collector supports these flags and behaviors:

- Pass `--dataset all` to run all eight Tier-1 datasets. `--dataset` accepts canonical names (`um-kline`, `mark-price-kline`, `index-price-kline`, `premium-index-kline`, `funding-rate`, `metrics`, `book-depth`, and `spot-kline`) and Vision folder aliases (`klines`, `markPriceKlines`, `indexPriceKlines`, `premiumIndexKlines`, `fundingRate`, and `bookDepth`). `spot-kline` has no Vision folder alias.
- Repeat `--symbol` on `vision` to ingest multiple symbols. `vision` defaults to `BTCUSDT`. Omit `--symbol` on `verify` to check every symbol, or repeat `--symbol` to narrow the check.
- Pass `--monthly-only` on closed historical ranges to skip daily archive prefixes while still enforcing kline day grid gaps and recording missing months.
- Filter `verify` with repeatable `--dataset` and `--symbol` flags and optional `--from` and `--to` dates. The default data directory is `./data`, which is gitignored. `verify` reads local files only.

Collection exits with status 1 for checksum mismatches, invalid rows, conflicts, and gaps outside the allowlist. A successful verification covers only the selected local artifacts. It does not establish source completeness or point-in-time correctness. The [collector verification scenarios](specs/features/collector/collector_integrity.feature) cover deleted partitions and partial-month ingests. Writing the same key with the same payload is a no-op. Writing the same key with a different payload records a conflict and leaves the stored row in place.

`verify` compares normalized metrics and book-depth stored keys and canonical payloads against admitted source archives, ignoring only receipt provenance. Coverage is limited to the admitted archive filenames and partitions.

## Reading guide

Start with these project documents:

- [Agent rules and full check commands](AGENTS.md)
- [Research protocols, PM1 draft preregistration, and amendments](research/README.md)
- [Multi-symbol PM carry blueprint](docs/blueprint-pm-carry.md) and [engineering graph plan](docs/graph-plan-pm-carry.md)
- [PM1 2023-2025 Dev evaluation](docs/data/pm1-dev-2023-2025-evaluation.md) and [2024 empirical pilot](docs/data/pm1-empirical-pilot.md)
- [PM shadow live operations runbook](docs/ops/pm-shadow-live-runbook.md)
- [Order lifecycle model](specs/tla/execution/README.md) and [PM carry slice TLA+ model](specs/tla/execution/README-pm-carry.md)
- [Execution crate reference](crates/execution/README.md) and [risk crate reference](crates/risk/README.md)
- [Ingest model](specs/tla/IngestSegment.tla) and [Fact-write model](specs/tla/ManifestWrite.tla)
- [Kline scenarios](specs/features/kline_integrity.feature) and [Vision scenarios](specs/features/collector/vision_integrity.feature)
- [Research knowledge hub](research/knowledge/README.md)

The previous Python implementation is preserved at the [`python-legacy` tag](https://github.com/KimSeogyu/parangsae/tree/python-legacy). Do not run it or port it.

## Checks

Run the baseline workspace checks from the repository root:

```bash
cargo fmt --all -- --check
cargo clippy --workspace --all-targets -- -D warnings
cargo test --workspace
```

The [CI workflow](.github/workflows/ci.yml) also checks architecture policy via `xtask` and runs path-gated TLC and Kani jobs. Follow [AGENTS.md](AGENTS.md) for the full validation workflow. A green run means only that the executed checks passed. Path-skipped proof jobs did not run. A green run is not a performance or live-readiness verdict.
