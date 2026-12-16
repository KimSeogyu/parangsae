# parangsae

A Rust research and execution prototype for systematic trading on Binance. The original path targets **USD-M BTCUSDT** mid-frequency strategies (holds of tens of minutes to days, bars from 1 minute to 4 hours). The repository also includes multi-symbol **Binance Portfolio Margin (`/papi/v1`)** funding carry modules across the core, risk, sim, execution, collector, and backtest crates.

The project explores **specification-guided development with AI agents**. The goal is correct-by-construction boundaries that use formal models, Rust types, and ownership to prevent callers from constructing invalid states or bypassing permitted transitions.

**Research only.** Live order submission is not implemented. `crates/execution` has no network order client and exposes no `POST` order method in non-test builds. Risk-approved offline paper execution, journaled restart replay, multi-symbol PM carry backtesting, and pure `/papi/v1` read-only and cancel-all codecs are implemented. Strategy profitability and live readiness are not claimed.

## Design direction

Prefer removing an invalid operation from an API over adding another checker for it.

- **Model state and transitions explicitly.** TLA+ models describe selected behaviors; private state and narrow transition APIs constrain callers.
- **Make data boundaries carry meaning.** Fixed-point price and quantity types, distinct timestamps, and `Causal<T>` views keep domain assumptions visible. The causal gate admits a value only when its declared availability is no later than the decision time.
- **Keep effects and ownership narrow.** Accounting state belongs to its ledger; external data is parsed at the boundary. Dynamic conditions still require runtime validation.
- **Use verification to test those boundaries.** TLC, Kani, Gherkin, and property tests cover particular models, harnesses, and examples. They do not prove the entire system correct or establish trading edge.

The collector uses [generated partition merge code](spec/sgd/README.md) from checked Fact and control models. Execution lifecycle transitions are still written by hand. Parquet paths, file writes, and conflict logging remain application code.

## What is here

| Component | Current scope |
| --- | --- |
| [`crates/core`](crates/core) | Fixed-point types, timestamps, causal access, bar resampling, BTCUSDT instrument rules, and multi-symbol PM universe (`pm_universe`) |
| [`crates/collector`](crates/collector) | Public Binance Vision archive ingestion (single and multi-symbol, `--monthly-only`), gap and checksum verification, and Parquet storage. REST and WS modules are boundaries, not working clients |
| [`crates/signals`](crates/signals) · [`crates/strategies`](crates/strategies) | Causal signals, features, and strategy families (`S01`, `S02`, `S03`, `S05`, `S06`, `H1` to `H5`, `c1`, `astra`) |
| [`crates/sim`](crates/sim) · [`crates/backtest`](crates/backtest) | Fixed-point accounting (`Ledger`, `CarryLedger`, multi-symbol `PmCarryLedger`), explicit fees, funding, slippage, sub-wallet borrow interest, walk-forward tooling, journaled paper replay (`paper_replay`), and PM carry batch evaluation (`pm_carry_batch`) with machine-checked `PmGateVerdict` |
| [`crates/risk`](crates/risk) | Pure approval authority (`RiskGate` for single-symbol paper, `PmRiskGate` and affine `PmApprovedSlice` for multi-symbol PM carry), conservative reservations, halt epochs, and reconciliation |
| [`crates/execution`](crates/execution) | Risk-approved offline paper orders (`PaperEngine`), isolated carry (`CarryEngine`), two-leg PM carry slice FSM (`PmCarryEngine`), signed USD-M demo codec (`demo`), and pure `/papi/v1` shadow codec, API restriction guard, reconciler, and binary WAL framing (`papi`) |
| [`crates/regime`](crates/regime) | Permission-layer scaffold (`Permission`); no classifier implemented |
| [`specs`](specs) · [`spec/arch`](spec/arch) · [`xtask`](xtask) | Behavioral models (`OrderLifecycle.tla`, `PmCarrySlice.tla`, ingest and manifest models), Gherkin scenarios, architecture policy, and enforcement checks |

Point-in-time correctness also depends on the source data's timestamp semantics. See the [research read-path contract](docs/data/research-read-path.md) for availability rules, coverage, exclusions, and holdout boundaries.

## Collector

```bash
cargo run -p parangsae-collector -- vision \
	--dataset um-kline --symbol BTCUSDT --symbol ETHUSDT \
	--from 2024-09-01 --to 2024-09-02 --data-dir ./data
cargo run -p parangsae-collector -- verify \
	--symbol BTCUSDT --from 2024-09-01 --to 2024-09-02 --data-dir ./data
```

The collector downloads public `data.binance.vision` objects. No API key or order route is used.

- Pass `--dataset all` to run all eight Tier-1 datasets. `--dataset` accepts canonical names (`um-kline`, `mark-price-kline`, `index-price-kline`, `premium-index-kline`, `funding-rate`, `metrics`, `book-depth`, `spot-kline`) and the Vision folder aliases (`klines`, `markPriceKlines`, `indexPriceKlines`, `premiumIndexKlines`, `fundingRate`, `bookDepth`). `spot-kline` has no Vision folder alias.
- Repeat `--symbol` on `vision` to ingest multiple symbols (`vision` defaults to `BTCUSDT`). Omit `--symbol` on `verify` to check every symbol, or repeat `--symbol` to narrow the check.
- Pass `--monthly-only` on closed historical ranges to skip daily archive prefixes while still enforcing kline day grid gaps and recording missing months.
- Filter `verify` with repeatable `--dataset` and `--symbol` flags and optional `--from` and `--to` dates. The default data directory is `./data`, which is gitignored. `verify` reads local files only.

Collection exits with status 1 for checksum mismatches, invalid rows, conflicts, and gaps outside the allowlist. A successful verification covers only the selected local artifacts. It does not establish source completeness or point-in-time correctness. The [collector verification scenarios](specs/features/collector/collector_integrity.feature) cover deleted partitions and partial-month ingests. The same key with the same payload is a no-op. The same key with a different payload is recorded and the stored row stays in place.

`verify` compares normalized metrics and book-depth stored keys and canonical payloads with admitted source archives, ignoring only receipt provenance. Coverage is limited to the admitted archive filenames and partitions.

## Reading guide

- [Agent rules and full check commands](AGENTS.md)
- [Research protocols, PM1 draft preregistration, and amendments](research/README.md)
- [Multi-symbol PM carry blueprint](docs/blueprint-pm-carry.md) and [engineering graph plan](docs/graph-plan-pm-carry.md)
- [PM1 2023-2025 Dev evaluation](docs/data/pm1-dev-2023-2025-evaluation.md) and [2024 empirical pilot](docs/data/pm1-empirical-pilot.md)
- [PM shadow live operations runbook](docs/ops/pm-shadow-live-runbook.md)
- [Order lifecycle model](specs/tla/execution/README.md) and [PM carry slice TLA+ model](specs/tla/execution/README-pm-carry.md)
- [Execution crate reference](crates/execution/README.md) and [risk crate reference](crates/risk/README.md)
- [Ingest model](specs/tla/IngestSegment.tla) · [Fact-write model](specs/tla/ManifestWrite.tla)
- [Kline scenarios](specs/features/kline_integrity.feature) · [Vision scenarios](specs/features/collector/vision_integrity.feature)
- [Research knowledge hub](research/knowledge/README.md)

The previous Python implementation is preserved at the [`python-legacy` tag](https://github.com/KimSeogyu/parangsae/tree/python-legacy). Do not run it or port it.

## Checks

```bash
cargo fmt --all -- --check
cargo clippy --workspace --all-targets -- -D warnings
cargo test --workspace
```

[CI](.github/workflows/ci.yml) also checks architecture policy and the [generated Fact pilot](spec/sgd/README.md), and runs path-gated TLC and Kani jobs. Follow [AGENTS.md](AGENTS.md) for the full validation workflow. A green run means the checks that ran passed; path-skipped proof jobs were not executed. It is not a performance or live-readiness verdict.
