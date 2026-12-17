# Delivery plan for multi-symbol Portfolio Margin funding carry

This reference tracks the PR waves, crate file ownership, dependency order, and verification commands for `parangsae` multi-symbol Binance Portfolio Margin (`/papi/v1`) funding carry.

Target scope covers 10M to 50M KRW initial capital, 15% to 30% net APR, Sharpe at least 1.5, and MDD at most 5% to 10%. Strategy profitability and live readiness are not claimed. Live order routing, API keys, and mainnet orders require explicit human approval per [AGENTS.md](../AGENTS.md) principle 12.

## Landing order and current status (2026-12-17)

The repository is synced through PR `#53` (`d757742`).

1. **Wave 1 (`PR-01` to `PR-04`, PR `#46` at `a0c1ce6`).** Disjoint modules across `crates/sim`, `crates/core`, `crates/risk`, `docs`, and `research`.
2. **Wave 2 (`PR-05` and `PR-06`, PR `#46` at `a0c1ce6`).** Two-leg slice execution engine and multi-symbol PM backtest engine.
3. **Wave 3 (`PR-07` and `PR-08` library, PR `#46` at `a0c1ce6`).** Landed seeded DST, TLC trace validation, pure `/papi/v1` codec, reconciler, `PmShadowRunner`, WAL framing, and the [PM shadow live operations runbook](ops/pm-shadow-live-runbook.md). The signed host daemon (`parangsae-pm-shadow`) is not yet built.
4. **Guardrail follow-ups (`a74a615` to `ec48352`).** Added `accrue_subwallet_interest`, removed dead `EmergencyUnwind`, normalized zero-margin `uniMMR`, and added `parse_api_restrictions`. Also added `--monthly-only` gap tests and machine-checked `PmGateVerdict`.
5. **Docs sync and paper runner (PRs `#48`, `#50`, `#49`, and `37c9265` to `226d962`).** Landed `pm_paper_live`, `verify_passing_report_json`, `EntryBlockReason`, `PmCarryLedger::auto_repay_subwallets`, `PmInterestBasis`, and `min_entry_basis_bps >= 0` parity. Recorded the Dev Headline `PASS` in [the 2023 to 2025 Dev evaluation](data/pm1-dev-2023-2025-evaluation.md).
6. **Cleanup refactor (PR `#53` at `d757742`).** Split the paper module into `crates/backtest/src/pm_carry/paper/` (`mod.rs`, `format.rs`, `verify.rs`, `wire.rs`). Extracted `crates/backtest/src/pm_carry/math.rs`, `crates/backtest/src/bin/common/pm_args.rs`, and `crates/execution/src/signing.rs`, and tightened `PmRiskGate` and `PmCarryLedger`.
7. **Wave 4 (human-gated per `AGENTS.md` principle 12, pending).** `PR-09` (live Canary) and `PR-10` (staged capital ramp).

## Dependency table

Each row lists the unit, primary paths, upstream dependencies, and status at `d757742`.

| Unit | Primary paths | Depends on | Status |
| --- | --- | --- | --- |
| `PR-01` | `crates/sim/src/pm_carry.rs` | None | Landed in `#46`, updated in `a74a615`, `f49de29`, and `#53` |
| `PR-02` | `crates/core/src/pm_universe.rs` | None | Landed in `#46` |
| `PR-03` | `crates/risk/src/pm_gate.rs` | None | Landed in `#46`, updated in `a74a615` and `#53` |
| `PR-04` | `docs/data/multisymbol-vision-probe.md`, `research/prereg/2026-12-16-pm-multisymbol-carry.md` | None | Landed in `#46` |
| `PR-05` | `crates/execution/src/pm_carry/` | `PR-01`, `PR-02`, `PR-03` | Landed in `#46`, updated in `a74a615` and `#53` |
| `PR-06` | `crates/backtest/src/pm_carry/`, `crates/backtest/src/bin/pm_carry_batch.rs`, `crates/backtest/src/bin/pm_paper_live.rs` | `PR-01`, `PR-02`, `PR-03`, `PR-05` | Landed in `#46`, updated in `a74a615`, `ec48352`, `#49`, `f49de29`, and `#53` |
| `PR-07` | `crates/execution/tests/pm_carry_dst.rs`, `specs/tla/execution/PmCarrySlice.tla`, `specs/tla/execution/PmCarrySliceTrace.tla`, `specs/tla/execution/pm-trace-check.sh` | `PR-05` | Landed in `#46`, updated in `a74a615` |
| `PR-08` | `crates/execution/src/papi/`, `crates/execution/src/signing.rs`, `docs/ops/pm-shadow-live-runbook.md` | `PR-05`, `PR-07` | Pure library and runbook landed in `#46`, updated in `87c2c74` and `#53`. Signed host daemon pending. |
| `PR-09` | Live Canary (`papi-canary`, human-gated) | `PR-07`, `PR-08`, Holdout sign-off | Pending human approval per `AGENTS.md` principle 12 |
| `PR-10` | Staged capital ramp (`prod-ramp`, human-gated) | `PR-09` | Pending human approval per `AGENTS.md` principle 12 |

## Wave 1 checklists (completed in `#46`)

The four Wave 1 units established the accounting ledger, symbol universe, risk gate, and initial Vision data probe.

### PR-01. Fixed-point multi-symbol Portfolio Margin carry ledger

- [x] Landed in PR `#46` (`a0c1ce6`) and updated in `a74a615`, `f49de29`, and PR `#53` (`d757742`).
- [x] Files are `crates/sim/src/pm_carry.rs`, `crates/sim/src/lib.rs`, and `crates/sim/tests/pm_carry_accounting.rs`.
- [x] Implements fixed-point (`SCALE = 10^8`, no `f64`) `PmCarryLedger` with sub-wallet `cm_usdt_balance` and `um_usdt_balance`, `BTreeMap<Symbol, PmPosition>`, collateral ratio haircuts, and `uniMMR`.
- [x] Includes `accrue_subwallet_interest`, `auto_repay_subwallets`, `PmInterestBasis`, maker and taker fills, funding settlement, symbol share checks, and USDT buffer checks.
- [x] Verified with `cargo fmt --all -- --check`, `cargo clippy -p parangsae-sim --all-targets -- -D warnings`, `cargo test -p parangsae-sim`, and `cargo xtask spec enforce`.

### PR-02. Multi-symbol PM carry universe and rule registry

- [x] Landed in PR `#46` (`a0c1ce6`).
- [x] Files are `crates/core/src/pm_universe.rs`, `crates/core/src/lib.rs`, and `crates/core/tests/pm_universe.rs`.
- [x] Implements the whitelist registry (`BTCUSDT`, `ETHUSDT`, `SOLUSDT`, `BNBUSDT`, `XRPUSDT`) with fixed-point `PmSymbolRule`, `PmAllocationPolicy`, and quantization helpers without altering `BTCUSDT_RULES`.
- [x] Verified with `cargo fmt --all -- --check`, `cargo clippy -p parangsae-core --all-targets -- -D warnings`, `cargo test -p parangsae-core`, and `cargo xtask spec enforce`.

### PR-03. Portfolio Margin multi-symbol risk gate and affine slice approval

- [x] Landed in PR `#46` (`a0c1ce6`) and updated in `a74a615` and PR `#53` (`d757742`).
- [x] Files are `crates/risk/src/pm_gate.rs`, `crates/risk/src/lib.rs`, and `crates/risk/tests/pm_gate_behavior.rs`.
- [x] Implements `PmRiskGate` (`Normal`, `DeleverOnly`, `Halted(PmHaltCause)`) and non-`Clone` `#[must_use]` `PmApprovedSlice`.
- [x] Enforces `uniMMR` limits (2.5 and 1.8), drawdown limits (4% and 6%), concentration cap, USDT buffer, `HaltEpoch` fencing, and `operator_reset`.
- [x] Verified with `cargo fmt --all -- --check`, `cargo clippy -p parangsae-risk --all-targets -- -D warnings`, `cargo test -p parangsae-risk`, and `cargo xtask spec enforce`.

### PR-04. Five-symbol Vision ingestion probe and draft preregistration

- [x] Landed in PR `#46` (`a0c1ce6`).
- [x] Files are [multisymbol-vision-probe.md](data/multisymbol-vision-probe.md) and [2026-12-16-pm-multisymbol-carry.md](../research/prereg/2026-12-16-pm-multisymbol-carry.md).
- [x] Records the live 5-symbol Vision ingest and verify probe report and the preserved draft PM carry preregistration protocol.
- [x] Verification recorded real `parangsae-collect vision` and `verify` exit codes, cleaned `/tmp`, and ran `cargo xtask spec enforce`.

## Wave 2 and Wave 3 status (landed through `#53`)

The remaining landed code units cover two-leg execution, backtest and paper simulation, formal verification, and the pure `/papi/v1` library.

### PR-05. Two-leg slice execution engine

- [x] Landed in PR `#46` (`a0c1ce6`) and updated in `a74a615` and PR `#53` (`d757742`).
- [x] Files are `crates/execution/src/pm_carry/` (`mod.rs`, `engine.rs`, `fsm.rs`, `types.rs`) and `crates/execution/tests/pm_carry_fsm.rs`.
- [x] Implements `PmCarryEngine`, `PmSliceFsm`, bounded spot hedge retry, auto-flatten, `HaltEpoch` fencing, and `export_trace_jsonl`.

### PR-06. Multi-symbol PM backtest and public-feed paper runner

- [x] Landed in PR `#46` (`a0c1ce6`) and extended in `ec48352`, PR `#49` (`6954e8f`), `37c9265` to `f49de29`, and PR `#53` (`d757742`).
- [x] Library files are `crates/backtest/src/pm_carry/` (`mod.rs`, `allocator.rs`, `math.rs`, `metrics.rs`, `sim.rs`, and `paper/` with `mod.rs`, `format.rs`, `verify.rs`, `wire.rs`).
- [x] Binary and test files are `crates/backtest/src/bin/common/pm_args.rs`, `crates/backtest/src/bin/pm_carry_batch.rs`, `crates/backtest/src/bin/pm_paper_live.rs`, `crates/backtest/tests/pm_carry_backtest.rs`, `crates/backtest/tests/pm_carry_tlc_trace.rs`, and `crates/backtest/tests/pm_paper_live.rs`.
- [x] Implements multi-symbol backtesting, `PmGateVerdict`, `pm_paper_live` with `--from-passing-report` or `--allow-unverified`, `min_entry_basis_bps >= 0` parity, and `EntryBlockReason` diagnostics.

### PR-07. Seeded DST and TLC trace validation

- [x] Landed in PR `#46` (`a0c1ce6`) and updated in `a74a615`.
- [x] Files are `crates/execution/tests/pm_carry_dst.rs`, `specs/tla/execution/PmCarrySlice.tla`, `specs/tla/execution/PmCarrySlice.cfg`, `specs/tla/execution/PmCarrySliceTrace.tla`, `specs/tla/execution/README-pm-carry.md`, and `specs/tla/execution/pm-trace-check.sh`.

### PR-08. Binance `/papi/v1` pure library and Shadow Live runbook

- [x] Pure library and runbook landed in PR `#46` (`a0c1ce6`) and updated in `87c2c74` and PR `#53` (`d757742`).
- [ ] Signed `/papi/v1` host daemon (`parangsae-pm-shadow`) remains pending until Holdout sign-off.
- [x] Files are `crates/execution/src/papi/` (`mod.rs`, `codec.rs`, `reconcile.rs`, `shadow.rs`), `crates/execution/src/signing.rs`, `crates/execution/tests/papi_shadow.rs`, and [pm-shadow-live-runbook.md](ops/pm-shadow-live-runbook.md).
