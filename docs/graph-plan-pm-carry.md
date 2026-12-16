# Graph Engineering Plan: parangsae Multi-Symbol PM Funding Carry

## Goal
Bring `parangsae` from an offline single-symbol research prototype to a live, profitable multi-symbol Binance Portfolio Margin (`/papi/v1`) funding carry system (10M to 50M KRW initial capital, 15% to 30% net APR, Sharpe >= 1.5, MDD <= 5% to 10%).

Strategy profitability and live readiness are not claimed. Live order routing, API keys, and mainnet orders remain behind explicit human approval per `AGENTS.md` principle 12.

## PR landing order and current status (2026-12-16)
1. **Wave 1 (`PR-01` to `PR-04`, landed in PR `#46` at `a0c1ce6`).** Disjoint files across `sim`, `core`, `risk`, `docs`, and `research`.
2. **Wave 2 (`PR-05` and `PR-06`, landed in PR `#46` at `a0c1ce6`).** Execution FSM and engine plus multi-symbol PM backtest.
3. **Wave 3 (`PR-07` landed, and `PR-08` pure library and runbook landed in PR `#46` at `a0c1ce6`).** Seeded DST with TLC trace validation, pure `/papi/v1` codec, reconciler, `PmShadowRunner`, binary WAL, and runbook. The host network wrapper binary (`parangsae-pm-shadow`) is not yet built.
4. **Guardrail follow-ups (`a74a615` to `ec48352` on `main`).** Single sub-wallet borrow interest path, removal of dead `EmergencyUnwind`, zero-margin `uniMMR` sentinel normalization, `parse_api_restrictions` guard, `--monthly-only` gap tests, and machine-checked `PmGateVerdict`.
5. **Wave 4 (human approval gated per `AGENTS.md` #12, pending).** `PR-09` (Canary) and `PR-10` (staged capital ramp).

## Dependency graph

- `PR-01` (`crates/sim/src/pm_carry.rs`): landed in `#46`, updated in `a74a615`
- `PR-02` (`crates/core/src/pm_universe.rs`): landed in `#46`
- `PR-03` (`crates/risk/src/pm_gate.rs`): landed in `#46`, updated in `a74a615`
- `PR-04` (`docs/data/multisymbol-vision-probe.md`, `research/prereg/2026-12-16-pm-multisymbol-carry.md`): landed in `#46`
- `PR-05` (`crates/execution/src/pm_carry/`): landed in `#46`, updated in `a74a615`
- `PR-06` (`crates/backtest/src/pm_carry/`): landed in `#46`, updated in `a74a615` and `ec48352`
- `PR-07` (`crates/execution` DST + TLC trace validation): landed in `#46`, updated in `a74a615`
- `PR-08` (`/papi/v1` pure codec, reconciler, `PmShadowRunner`, WAL, runbook): library landed in `#46`, updated in `87c2c74`; host network daemon binary still pending
- `PR-09` (`papi-canary`, human-gated): depends on `PR-07`, `PR-08`, and clean Holdout sign-off
- `PR-10` (`prod-ramp`, human-gated): depends on `PR-09`

## Wave 1 PR checklists (completed in `#46`)

### PR-01. `feat(sim): add fixed-point multi-symbol Portfolio Margin carry ledger`
- [x] Landed in PR `#46` (`a0c1ce6`) and refined in `a74a615`
- [x] Files: `crates/sim/src/pm_carry.rs`, `crates/sim/src/lib.rs`, `crates/sim/tests/pm_carry_accounting.rs`
- [x] Builds: Fixed-point (`SCALE = 10^8`, no `f64`) `PmCarryLedger` with sub-wallet `cm_usdt_balance` and `um_usdt_balance`, `BTreeMap<Symbol, PmPosition>`, collateral ratio haircuts, `uniMMR`, single-path sub-wallet hourly borrow interest (`accrue_subwallet_interest`, replacing deleted `accrue_negative_usdt_interest`), Maker/Taker fills, funding settlement, symbol share, and USDT buffer checks.
- [x] Verification: `cargo fmt --all -- --check`, `cargo clippy -p parangsae-sim --all-targets -- -D warnings`, `cargo test -p parangsae-sim`, `cargo xtask spec enforce`.

### PR-02. `feat(core): add multi-symbol PM carry universe and rule registry`
- [x] Landed in PR `#46` (`a0c1ce6`)
- [x] Files: `crates/core/src/pm_universe.rs`, `crates/core/src/lib.rs`, `crates/core/tests/pm_universe.rs`
- [x] Builds: Whitelist registry (`BTCUSDT`, `ETHUSDT`, `SOLUSDT`, `BNBUSDT`, `XRPUSDT`) with fixed-point `PmSymbolRule`, `PmAllocationPolicy`, and quantization helpers without altering `BTCUSDT_RULES`.
- [x] Verification: `cargo fmt --all -- --check`, `cargo clippy -p parangsae-core --all-targets -- -D warnings`, `cargo test -p parangsae-core`, `cargo xtask spec enforce`.

### PR-03. `feat(risk): add Portfolio Margin multi-symbol risk gate and affine slice approval`
- [x] Landed in PR `#46` (`a0c1ce6`) and refined in `a74a615`
- [x] Files: `crates/risk/src/pm_gate.rs`, `crates/risk/src/lib.rs`, `crates/risk/tests/pm_gate_behavior.rs`
- [x] Builds: `PmRiskGate` (`Normal`, `DeleverOnly`, `Halted(PmHaltCause)`) and non-`Clone` `#[must_use]` `PmApprovedSlice` enforcing `uniMMR` 2.5/1.8, drawdown 4%/6%, concentration cap, USDT buffer, `HaltEpoch` fencing, and `operator_reset`.
- [x] Verification: `cargo fmt --all -- --check`, `cargo clippy -p parangsae-risk --all-targets -- -D warnings`, `cargo test -p parangsae-risk`, `cargo xtask spec enforce`.

### PR-04. `docs(research): probe 5-symbol Vision ingestion and draft PM carry preregistration`
- [x] Landed in PR `#46` (`a0c1ce6`)
- [x] Files: `docs/data/multisymbol-vision-probe.md`, `research/prereg/2026-12-16-pm-multisymbol-carry.md`
- [x] Builds: Live 5-symbol Vision ingest and verify probe report and preserved draft PM carry preregistration protocol.
- [x] Verification: Real `parangsae-collect vision` and `verify` exit codes logged, `/tmp` cleaned, `cargo xtask spec enforce`.
