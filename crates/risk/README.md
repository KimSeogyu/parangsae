# Risk authority crate

`parangsae-risk` is a pure approval authority crate whose only normal dependency is `parangsae-core`. `crates/risk/Cargo.toml` sets `unsafe_code = "forbid"`, `float_arithmetic = "deny"`, and `cast_precision_loss = "deny"`. The crate grants no network or storage effects.

## Single-symbol paper risk (`RiskGate`)

`RiskGate` owns approvals, reservations, settled position, and halt epoch for a single `BTCUSDT` paper session. Execution owns the accounting ledger and lifecycle records. A caller snapshot cannot replace the gate's position or reservations.

`check` reserves an immutable `(intent, attempt, symbol, side, quantity, reduce_only)` request in a `Reservation` whose `remaining` and `cumulative` fields use `Qty`. Each approval binds a private issuer instance, issue time, ticket, and halt epoch. Approvals cannot be cloned or deserialized.

An initial risk refusal also retains an immutable order identity. `Limits.capacity` bounds retained order identities (including refusals), unique priced receipts, settlement batch entries, terminal receipt keys, and reconcile cuts. Capacity exhaustion refuses new evidence without evicting old identities or releasing reservations. The gate cannot create a new refusal tombstone when identity storage is full. Exact retained receipts remain no-ops at full capacity when the submitted batch stays within the configured bound.

`prepare_dispatch` consumes an approval and rechecks the current gate and dated instrument rules. An unsafe approval yields a staged unsent refusal that the caller commits alongside its lifecycle change. Dropping a prepared operation changes no economic state and keeps its reservation held.

`prepare_settlement` checks an entire batch of priced receipts and terminal cuts on a private draft. The reported candidate ledger position must equal the position calculated from the bound orders. The gate evaluates candidate equity against the initial paper equity in the frozen run configuration. Only infallible assignments remain at commit. The execution engine must prepare its complete ledger and lifecycle candidates before committing this draft.

Buy and sell reservations use independent low and high position endpoints so opposing orders cannot cancel each other's reserved exposure. Notional upper bounds round up. Partial fills update position and remaining reservation together. Unknown orders retain their reservation, and a cancellation acknowledgment alone does not provide a complete terminal receipt cut. Reconciliation compares a complete paper cut and never adopts or repairs a mismatch. Resume is a separate explicit operation and cannot revive an older epoch's approval.

Every explicit halt increments the halt epoch. Session loss stays latched after recovery with no automatic day reset. A moving causal mark can breach a bound and latch risk. Fresh, instrument-valid, order-size-bounded reduce-only orders remain allowed when they strictly reduce every possible ordering of reserved fills without crossing zero. That exception permits protective closes and does not assert that an already breached moving-price cap holds again. Unknown exposure does not receive this exception. Loss limits are halt triggers, not guaranteed maximum realized losses.

The earlier `origin/risk/v0-spec` model and its bounded BFS record cover a fixed positive price, full fills, finite intents, and no reset. They do not prove this runtime, moving marks, approval age, partial fills, receipt reconciliation, or restart. Runtime Gherkin scenarios, property tests, and authority checks exercise those interfaces. End-to-end execution and durable ingress replay rely on their own integration tests.

## Multi-symbol Portfolio Margin risk (`pm_gate::PmRiskGate`)

`crates/risk/src/pm_gate.rs` enforces multi-symbol Portfolio Margin limits without floating-point arithmetic:

- **Risk modes (`PmRiskMode`).** Supported modes are `Normal`, `DeleverOnly`, and `Halted(PmHaltCause)`. There is no separate `EmergencyUnwind` mode.
- **Thresholds (`PmRiskLimits`).** Limits set `uniMMR` delever and emergency levels (such as `25_000` and `18_000` bps) and drawdown delever and emergency levels (`400` and `600` bps). They also cap per-symbol notional weight, minimum USDT buffer, and maximum slice notional.
- **Affine slice approvals (`PmApprovedSlice`).** `request_slice` issues a `#[must_use]`, non-`Clone`, non-`Copy` approval bound to a private issuer instance, single-use ticket, and current `HaltEpoch`. `consume_for_dispatch` rejects foreign-gate tokens, replayed tickets, and pre-halt epochs.
- **Epoch exhaustion guard.** If `HaltEpoch` exhausts its counter on a halt, `PmRiskGate` sets `exhausted`. All subsequent calls to `request_slice`, `consume_for_dispatch`, and `operator_reset` return `PmRiskError::EpochExhausted`.
- **Fencing and reset (`operator_reset`).** Any halt increments `HaltEpoch` monotonically. `operator_reset` requires positive `snap.equity_ticks` and `uniMMR` outside the emergency band, then rebases `peak_equity_ticks` to `snap.equity_ticks`. It transitions to `DeleverOnly` when `uniMMR` is in the delever band, or to `Normal` otherwise. The incremented `HaltEpoch` stays in place so pre-halt approvals remain invalid.
- **Evidence.** `crates/risk/tests/pm_gate_behavior.rs` tests threshold transitions, peak rebase on reset, foreign-token rejection, and epoch fencing. Unit tests in `crates/risk/src/pm_gate.rs` cover `PmRiskError::EpochExhausted` on `request_slice`, and compile-fail affine doctests live on `PmApprovedSlice`.
