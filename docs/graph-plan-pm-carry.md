# Graph Engineering Plan: parangsae Multi-Symbol PM Funding Carry

## Goal
Bring `parangsae` from an offline single-symbol research prototype to a live, profitable multi-symbol Binance Portfolio Margin (`/papi/v1`) funding carry system (10M to 50M KRW initial capital, 15% to 30% net APR, Sharpe >= 1.5, MDD <= 5% to 10%).

## PR Landing Order
1. **Wave 1 (Parallel, branch from `feat/pm-multisymbol-carry`, disjoint files):** `PR-01`, `PR-02`, `PR-03`, `PR-04`
2. **Wave 2 (Parallel after Wave 1 merge):** `PR-05`, `PR-06`
3. **Wave 3 (Parallel after Wave 2 merge):** `PR-07`, `PR-08`
4. **Wave 4 (Human approval gated per `AGENTS.md` #12):** `PR-09` -> `PR-10`

## Dependency Graph

- `PR-01` (`crates/sim/src/pm_carry.rs`): independent, branches from `feat/pm-multisymbol-carry`
- `PR-02` (`crates/core/src/pm_universe.rs`): independent, branches from `feat/pm-multisymbol-carry`
- `PR-03` (`crates/risk/src/pm_gate.rs`): independent, branches from `feat/pm-multisymbol-carry`
- `PR-04` (`docs/data/multisymbol-vision-probe.md`, `research/prereg/2026-12-16-pm-multisymbol-carry.md`): independent, branches from `feat/pm-multisymbol-carry`
- `PR-05` (`crates/execution/src/pm_carry/`): depends on `PR-01`, `PR-02`, `PR-03`
- `PR-06` (`crates/backtest/src/pm_carry/`): depends on `PR-01`, `PR-02`, `PR-04`
- `PR-07` (`crates/execution` DST + TLC trace validation): depends on `PR-05`
- `PR-08` (`/papi/v1` Shadow Live + watchdog): depends on `PR-05`, `PR-06`
- `PR-09` (`papi-canary`, human-gated): depends on `PR-07`, `PR-08`
- `PR-10` (`prod-ramp`, human-gated): depends on `PR-09`

## Wave 1 PR Checklists

### PR-01: `feat(sim): add fixed-point multi-symbol Portfolio Margin carry ledger`
- [ ] Depends on: base `feat/pm-multisymbol-carry`
- [ ] Files: `crates/sim/src/pm_carry.rs`, `crates/sim/src/lib.rs`, `crates/sim/tests/pm_carry_accounting.rs`
- [ ] Builds: Fixed-point (`SCALE = 10^8`, no `f64`) `PmCarryLedger` with signed `usdt_balance`, `BTreeMap<Symbol, PmPosition>`, collateral ratio haircuts, `uniMMR`, negative-USDT hourly borrow interest, Maker/Taker fills, funding settlement, symbol share, and USDT buffer checks.
- [ ] Verification: `cargo fmt --all -- --check`, `cargo clippy -p parangsae-sim --all-targets -- -D warnings`, `sto-heavy -- cargo test -p parangsae-sim`, `cargo xtask spec enforce`.

### PR-02: `feat(core): add multi-symbol PM carry universe and rule registry`
- [ ] Depends on: base `feat/pm-multisymbol-carry`
- [ ] Files: `crates/core/src/pm_universe.rs`, `crates/core/src/lib.rs`, `crates/core/tests/pm_universe.rs`
- [ ] Builds: Whitelist registry (`BTCUSDT`, `ETHUSDT`, `SOLUSDT`, `BNBUSDT`, `XRPUSDT`) with fixed-point `PmSymbolRule`, `PmAllocationPolicy`, and quantization helpers without altering `BTCUSDT_RULES`.
- [ ] Verification: `cargo fmt --all -- --check`, `cargo clippy -p parangsae-core --all-targets -- -D warnings`, `sto-heavy -- cargo test -p parangsae-core`, `cargo xtask spec enforce`.

### PR-03: `feat(risk): add Portfolio Margin multi-symbol risk gate and affine slice approval`
- [ ] Depends on: base `feat/pm-multisymbol-carry`
- [ ] Files: `crates/risk/src/pm_gate.rs`, `crates/risk/src/lib.rs`, `crates/risk/tests/pm_gate_behavior.rs`
- [ ] Builds: `PmRiskGate` and non-`Clone` `#[must_use]` `PmApprovedSlice` enforcing `uniMMR` 2.5/1.8, drawdown 4%/6%, concentration cap, USDT buffer, and `HaltEpoch` fencing + `OperatorReset`.
- [ ] Verification: `cargo fmt --all -- --check`, `cargo clippy -p parangsae-risk --all-targets -- -D warnings`, `sto-heavy -- cargo test -p parangsae-risk`, `cargo xtask spec enforce`.

### PR-04: `docs(research): probe 5-symbol Vision ingestion and draft PM carry preregistration`
- [ ] Depends on: base `feat/pm-multisymbol-carry`
- [ ] Files: `docs/data/multisymbol-vision-probe.md`, `research/prereg/2026-12-16-pm-multisymbol-carry.md`
- [ ] Builds: Live 5-symbol Vision ingest + verify probe report and draft PM carry preregistration protocol.
- [ ] Verification: Real `parangsae-collect vision` + `verify` exit codes logged, `/tmp` cleaned, `cargo xtask spec enforce`.
