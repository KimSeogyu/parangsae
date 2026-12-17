# Execution v0 Rust implementation specification

This document is the historical v0 Rust implementation specification derived from `OrderLifecycle.tla` v3.1 on 2026-10-23 (KST) against `main` `9c34170`. Repository paths are relative to the repository root unless noted as external.

At `main` (`d757742`), Commit 1 (`lifecycle.rs`, `ids.rs`, `authority.rs`, `config.rs`, `book.rs`, `lifecycle_matrix_117.rs`, `invariants.rs`, `findings.rs`, `n4_config.rs`, `source_guards.rs`), `crates/risk`, and `PaperEngine` in `crates/execution/src/paper.rs` are implemented. `crates/strategies`, `crates/execution/src/carry/`, `crates/execution/src/pm_carry/`, `crates/execution/src/papi/`, and `crates/execution/src/demo/` also exist. See [DEFERRED.md](./DEFERRED.md) for the Commit 2 `MockVenue` and property tests that remain open.

Lifecycle source precedence when this specification was written:

1. `specs/tla/execution/OrderLifecycle.tla` and `specs/tla/execution/OrderLifecycle.cfg` (v3.1, originally committed on `spec/execution-tla-v31` at `1d95097c`, `.tla` `sha256` prefix `a6142149` suffix `e981`, `.cfg` `sha256` prefix `f77d907b` suffix `35b8`).
2. `specs/tla/execution/transitions.json` (117 cells, `sha256` `dc39b071806026f93c1c7f50f7211b80e3be6282ecd458091c7b974de82caeae`).
3. External design report `reports/execution-v0-spec.md` (v3, `sha256` prefix `40617775` suffix `9dd7`, not committed in this repository) for non-lifecycle requirements including the risk boundary, typed config, target planning, exchange filters, `ClientOrderId` encoding, reconciliation, rate limits, kill steps, `MockVenue` tests, paper integration, and the v0.1 boundary. Where v3 and v3.1 disagree, the TLA+ model takes precedence (see [Contradictions resolved for TLA+ v3.1](#contradictions-resolved-for-tla-v31)).

Historical repository baseline at `main` `9c34170`:

- Workspace crates were `core`, `collector`, `signals`, `regime`, `execution`, `sim`, and `backtest`.
- `crates/risk` did not yet exist.
- `crates/execution` contained only `PaperBook` and `tests/no_live_client.rs` with zero crate dependencies.
- `parangsae-core` exported `Price`, `Qty`, `Notional` (`i64` ticks, `SCALE = 1e8`), and `UtcMicros`.
- `parangsae-sim` exported `Ledger::apply_fill(MarketOrder, Price, &Costs, UtcMicros)`, `sim::Side`, `PositionQty`, and `Cash`.
- The CI `tla` job ran TLC 2.19 with `-workers 1` and `-Xmx512m` (later raised to `-Xmx2g` for `OrderLifecycle.tla`).

## Outcome and hard lines

Implement the order lifecycle as a pure transition function mirroring `Allowed(s, e)` cell for cell. Build these surrounding components:

- Order book and dispatch path behind `risk::check` and `RiskGate`.
- `NotFound` authority bound and fresh-ID retry.
- Reconciliation, kill (cancel, flatten, then stop), and deterministic backoff.
- `MockVenue` tests for every TLA+ invariant and property.

Hard lines:

- Production exposes offline paper execution only. `MockVenue` is test-only, scripted, and in-process.
- Keep `crates/execution` free of HTTP or WebSocket clients, sockets, signing keys, environment reads, URL routing, and exchange endpoints. Keep `crates/execution/tests/no_live_client.rs` byte-for-byte unchanged and passing. Enforce bans on `f32`, `f64`, `std::env`, and `as f` in `crates/execution/src/` via `crates/execution/tests/source_guards.rs`.
- Every order passes `risk::check` to obtain an `ApprovedOrder`, followed by a `RiskGate` check immediately before dispatch. A risk veto is final with no automatic re-plan, downsizing, or retry without a fresh `risk::check`. Cancels require no approval.
- Keep `#![forbid(unsafe_code)]`, release overflow checks, and `#![deny(clippy::float_arithmetic)]` in `parangsae-execution`.
- Do not edit `signals`, `collector`, `backtest`, `sim` internals, CI workflows, required checks, or `specs/tla/**` as part of v0 lifecycle work.
- Do not edit the TLA+ model to match code. Report any model-versus-code disagreement as a finding.

## Crate layout and dependencies

Planned `crates/execution` layout for v0:

```text
crates/execution/src/
	lib.rs           // re-exports, forbid(unsafe_code), deny(clippy::float_arithmetic)
	lifecycle.rs     // OrderState, Event, OrderProgress, transition(), TransitionError (commit 1)
	ids.rs           // IntentId, Attempt, MaxAttempts, ClientOrderId (commit 1)
	authority.rs     // NotFoundAuthority, Mono, Elapsed (commit 1)
	config.rs        // ExecutionConfig, ApprovalTiming (N4), budgets, backoff (commit 1 types, 2 use)
	book.rs          // OrderBook: apply(report), dispatch, retry, halt plumbing (commit 2)
	gate.rs          // pure GateDecision::evaluate over plain inputs (commit 2)
	reconcile.rs, kill.rs, throttle.rs, venue.rs (sealed Venue), dto.rs (commit 2)
	paper.rs         // stub boundary only in v0 (commit 3)
crates/execution/tests/
	lifecycle_matrix_117.rs, invariants.rs, properties.rs, findings.rs, n4_config.rs,
	source_guards.rs, no_live_client.rs (untouched)
```

Dependencies:

- **Runtime dependencies.** `parangsae-core`, `serde`, `serde_json`, and `parangsae-risk` from Commit 2 onward.
- **Dev dependencies.** `proptest = "1.6"` and `sha2` for fixture pinning.
- `parangsae-sim` is added only for paper ledger integration.

Risk prerequisite for Commit 2 (from v3 risk design plus the v3.1 epoch rule):

```rust
risk::check(&Limits, &PortfolioSnapshot, Permission, OrderIntent, DecisionTime) -> Result<ApprovedOrder, Rejection>;
// ApprovedOrder: private fields, risk-only constructor, no Clone, Copy, Default, or Deserialize.
// Getters: intent_id, symbol, side, qty, order_type, limit_price, time_in_force, reduce_only,
//          approved_at, risk_state_version, halt_epoch.
RiskGate::is_halted(&self) -> bool;
RiskGate::halt_epoch(&self) -> HaltEpoch;
RiskGate::latch(&mut self, cause: HaltCause) -> HaltEpoch; // v3.1: every halt bumps the epoch
RiskGate::operator_reset(&mut self, token: OperatorResetToken) -> Result<(), ResetRefused>;
pub enum HaltCause { ReconMismatch, UnknownOrder, Kill, Ban, RiskTrip, IllegalTransition, PayloadError }
```

If `crates/risk` was absent at Commit 2 start, stop after Commit 1 and report rather than writing a stub risk crate.

## Core types

### OrderState and Event

Define closed enums using the exact TLA+ variant names:

```rust
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum OrderState { PendingNew, Acked, PartiallyFilled, Filled, PendingCancel, Canceled, Rejected, Expired, Unknown }
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum Event {
	Ack, Fill, CancelRequested, CancelDenied, CancelConfirmed, Reject, Expire, Timeout,
	QueryFilled, QueryCanceled, QueryExpired, QueryNotFound, RaceFill,
}
impl OrderState { pub const ALL: [OrderState; 9]; pub const fn name(self) -> &'static str; }
impl Event { pub const ALL: [Event; 13]; pub const fn name(self) -> &'static str; }
```

- `name()` returns exact TLA+ strings (`"PendingNew"` through `"QueryExpired"`).
- Every `match` is exhaustive with no wildcard `_` arm so a new variant fails compilation until handled.
- The drift test verifies `ALL` against `name()`.
- The model `"None"` slot maps to `Option<OrderProgress>` in the book rather than an enum variant.

### Pure transition function

Use private fields with one pure transition function instead of typestate. Order state is runtime data driven by venue reports, restored from checkpoints, and iterated across 117 cells in tests. Typestate would require 9 distinct types and dynamic dispatch on restore.

Visibility enforces integrity. `OrderProgress` fields are private to `lifecycle.rs` with no public setters, no `Default`, and no public constructor other than `OrderProgress::new_pending(...)` (`PendingNew`, `cum = 0`, `attempt = Attempt::FIRST`). `compile_fail` doctests verify external callers cannot mutate fields or build invalid states.

```rust
pub struct OrderProgress {
	state: OrderState,
	qty: Qty, // positive and immutable
	cum: Qty,
	attempt: Attempt,
	sent: bool,
	acked: bool,
	last_sent_at: Option<Mono>,
	// evidence ids and frozen final cum
}
pub struct CellContext<'a> { now: Mono, authority: &'a NotFoundAuthority, max_attempts: MaxAttempts }
pub fn transition(p: &OrderProgress, e: &ValidatedEvent, cx: &CellContext) -> Result<OrderProgress, TransitionError>;
pub enum TransitionError {
	IllegalTransition { from: OrderState, event: Event }, // cell is {} in transitions.json
	Overfill, ReportConflict, MissingEvidence, InvalidQuantity, InconsistentQuery,
}
```

Transition rules:

- `ValidatedEvent` carries fill quantity, fill ID, query cumulative quantity, evidence, and `elapsed_since_last_send`.
- Cell legality is checked separately from payload validation.
- An illegal cell returns `IllegalTransition`, mirroring `IllegalV`. A bad payload in a legal cell returns a payload error, mirroring `PayloadError`.
- `transition` never panics, never clamps, and leaves the input `OrderProgress` unchanged on error.

Result selection inside legal cells must match the TLA+ guards:

| Cell | Result |
| --- | --- |
| `(PendingNew, CancelRequested)` | If `!sent`, return `Canceled` with no venue request (F9). If `sent`, return `PendingCancel`. |
| `(PendingCancel, CancelDenied)` | If `cum > 0`, return `PartiallyFilled`. Else if `acked`, return `Acked`. Else return `Unknown` and halt the book (F5). |
| `(Unknown, QueryExpired)` | Return `Expired` and apply the query cumulative fill once (F1). |
| `(Unknown, QueryNotFound)` | If not authoritative (`elapsed <= bound`), return `Unknown` and keep the halt (F3). If authoritative and `cum == 0` with a remaining attempt, return `PendingNew` with `attempt.next()`, `sent = false`, `acked = false`, and `last_sent_at = None` (F7). If authoritative with no remaining attempt, return `Rejected`. If authoritative and `cum > 0`, return `InconsistentQuery`. |
| `Fill` and `RaceFill` | Require `cum + q <= qty`, else return `Overfill`. Reaching `qty` returns `Filled`. A partial fill in `PendingCancel` stays `PendingCancel`. |
| `Ack` | Set `acked = true`. `PendingNew` moves to `Acked`. `Acked`, `PartiallyFilled`, and `PendingCancel` remain in place. |

### ClientOrderId and Attempt

```rust
pub struct IntentId(u128);
pub struct MaxAttempts(u8); // validated 1..=16 at config, no Default
pub struct Attempt(u8); // private, Attempt::FIRST = 0, next(self, MaxAttempts) -> Option<Attempt>
pub struct ClientOrderId(String); // private, constructed only via ClientOrderId::from_parts(IntentId, Attempt)
```

- Encoding uses `e{26 uppercase base32 of intent}-{8 lowercase hex of attempt}`, which is 36 ASCII bytes in `[.A-Z:/a-z0-9_-]` with no clock, randomness, or hash.
- `from_parts` is injective (`CidInjective`).
- Every retry after an authoritative `NotFound` increments `attempt` for a fresh ID (F7). Never send the same attempt twice.
- `ClientOrderId::parse` round-trips, verified by `client_id_vectors` including an attempt-1 test case.

### NotFoundAuthority

```rust
pub struct Mono(u64); // injected monotonic microseconds, never read from the OS
pub struct NotFoundAuthority { recv_window_ms: u32, margin_ms: u32 } // recv_window_ms in 1..=60_000, margin_ms >= 1
impl NotFoundAuthority {
	pub fn new(recv_window_ms: u32, margin_ms: u32) -> Result<Self, ConfigError>;
	pub fn bound_us(&self) -> u64; // checked (recv_window + margin) * 1000
	pub fn is_authoritative(&self, since_last_send: Elapsed) -> bool { since_last_send.us() > self.bound_us() }
}
```

- Measure `Elapsed` from `last_sent_at` for that `ClientOrderId`, never from the intent first send.
- A backwards clock (`now < last_sent_at`) returns `InconsistentQuery` and halts.
- `recv_window_ms` matches the `recvWindow` a future adapter sends. `margin_ms` covers clock skew, matching the model assumption that no NEW stays in flight once `el > Bound`.

### Fixed-point arithmetic

- Use `Qty`, `Price`, and `Notional` (`i64` ticks, `SCALE = 1e8`) with checked `i128` intermediates.
- Positions and pending exposure sums use `i64` with `checked_*` arithmetic. Overflow returns a typed error and halts without wrapping.
- `crates/execution/tests/source_guards.rs` bans floating-point types in `crates/execution/src/`.

## Fixture replay of all 117 cells

`crates/execution/tests/lifecycle_matrix_117.rs` reads `specs/tla/execution/transitions.json` directly via `concat!(env!("CARGO_MANIFEST_DIR"), "/../../specs/tla/execution/transitions.json")` and verifies its `sha256` against the pinned constant `dc39b071...caeae`. Keeping one source avoids drift across duplicate fixture copies and forces model regeneration to update the pin explicitly.

Checks in `crates/execution/tests/lifecycle_matrix_117.rs`:

1. `fixture_sha_is_pinned` confirms the file `sha256` equals the pinned constant.
2. `fixture_has_117_cells` confirms `cells.len() == 117 == OrderState::ALL.len() * Event::ALL.len()` with unique `(state, event)` pairs.
3. `fixture_and_enums_agree_both_ways` and `all_is_exhaustive` confirm JSON state and event sets equal `OrderState::ALL` and `Event::ALL` names in both directions, and confirm an exhaustive wildcard-free `match` maps every variant to its index in `ALL`.
4. `every_cell_matches_model` evaluates every cell across a fixed `CellContext` grid (`qty = 2`, `cum` in `{0, 1}`, `acked` and `sent` in `{false, true}`, `attempt` in `{FIRST, last}`, `elapsed` in `{bound, bound + 1 us}`, fill quantity in `{1, 2}`, query cumulative quantity in `{0, 1, 2}`). Legal cells must produce the exact `model_allowed` set of `Ok` results (excluding payload errors). Illegal cells must return `Err(IllegalTransition { from, event })` at every grid point.
5. `illegal_cell_halts_book` applies all 87 illegal cells through `OrderBook` and confirms the order stays unchanged, `latch(HaltCause::IllegalTransition)` increments the epoch, a typed `Alert` is emitted, and the book is halted.

## Invariant and property mirror

`tests/invariants.rs` and `tests/properties.rs` drive `OrderBook` and `MockVenue` with `proptest`-generated scripts (512 default cases, honoring `PROPTEST_CASES`, regression seeds in `proptest-regressions/`). Scripts model dispatch ack, reject, and timeout (landed, in-flight, or dropped), venue fill, expire, cancel, purge, report reordering, `Tick`, ban, risk trip, kill, reconcile, and operator reset. `MockVenue` tracks `vst`, `vcum`, `vsubs`, and `infl` per `ClientOrderId`. Property tests use a bounded fair scheduler delivering every pending report and query within `K = 8` steps.

Follow the fail-first rule for each row. Apply the named mutation in `src`, run the test and record the failure (test name, assertion, and seed), revert the mutation, and rerun green. Report any mutation that fails to trigger a failure as a finding. M-numbers correspond to `specs/tla/execution/mutants/`.

| # | TLA+ name | Rust test | Mutation that must fail |
| --- | --- | --- | --- |
| 1 | `TypeOK` | `type_ok` (`0 <= cum <= qty`, `attempt < max`, `rem` in `{None, 0..=qty}`) | `Attempt::next` drops the `< max` check |
| 2 | `NoDuplicateSubmitPerClientOrderId` | `no_duplicate_submit_per_client_order_id` (`vsubs[cid] <= 1`) | M1, `from_parts` ignores attempt |
| 3 | `NoTwoLiveVenueOrdersPerIntent` | `no_two_live_venue_orders_per_intent` (at most 1 open, in-flight, or active `Unknown` attempt per intent) | M7, drop `is_authoritative` in `QueryNotFound` |
| 4 | `FillsAcrossAttemptsWithinApproved` | `fills_across_attempts_within_approved` (sum of venue fills across attempts at most approved quantity) | M8, `Unknown` plus `QueryExpired` with `cum > 0` retries full quantity under fresh ID |
| 5 | `NoNewOrderAfterHalt` | `no_new_order_after_halt` plus unit test `gate_refuses_new_exposure_while_halted` on `GateDecision::evaluate` | M2, gate ignores halted and epoch check. A gate-only mutation must fail the unit test (masked end-to-end per S1 and N5). |
| 6 | `ReduceOnlyFlattenAlwaysApprovable` | `reduce_only_flatten_always_approvable` | M3, disable risk reduce-only branch temporarily and revert |
| 7 | `FilledQtyNeverExceedsOrderQty` | `filled_qty_never_exceeds_order_qty` | M4, skip `Overfill` check |
| 8 | `CancelRemainingConsistent` | `cancel_remaining_consistent` (`Cancelled.remaining = qty - cum` after drain) | M5, emit `Cancelled` without `cum == venue cum` |
| 9 | `ApprovalsNotUsedAcrossHalt` | `approvals_not_used_across_halt` (no dispatch when `approval.halt_epoch() != gate.halt_epoch()`) | M9, `HaltCause::ReconMismatch` latches without bumping epoch |
| 10 | `NoSubmitOfPreKillOrders` | `no_submit_of_pre_kill_orders` | M10, kill latches without bumping epoch |
| 11 | `NoGhostAcked` | `no_ghost_acked` (`Acked` implies `acked`) | M11, deny with no ack and no fill returns `Acked` |
| 12 | `FlagImpliesHalted` | `flag_implies_halted` (any `Alert` implies halted) | `IllegalTransition` path emits `Alert` without calling `latch` |
| 13 | `CellsFollowMatrix` | `cells_follow_matrix` (every applied `(from, event, to)` in JSON allowed set) | Let `(Filled, Ack)` return `Ok(Filled)` |
| 14 | `ReduceOnlyNeverCrossesZero` | `reduce_only_never_crosses_zero` | `StrictReduce` uses `<=` instead of `<` |
| 15 | `UnknownHalts` | `unknown_halts` (any `Unknown` implies halted) | `Timeout` to `Unknown` skips `latch(UnknownOrder)` |
| 16 | `CidInjective` | `cid_injective` (distinct `(intent, attempt)` maps to distinct IDs, parse round-trip) | Encode only the low 4 bits of attempt |
| P1 | `HaltOnlyClearedByOperatorReset` | `halt_only_cleared_by_operator_reset` (only `operator_reset` clears halted, alert, or risk halt) | M6, matching reconcile clears latch |
| P2 | `KillEventuallyFlatOrFlagged` | `kill_eventually_flat_or_flagged` (fair script reaches `KillDone` or halted plus `Alert` within `N = 64` steps) | Drop N4 immediate dispatch after reapproval |
| P3 | `UnknownResolvesWhenVenueDone` | `unknown_resolves_when_venue_done` (venue expired, canceled, or filled leaves `Unknown` within `K` steps) | R1, map query `EXPIRED` to `InconsistentQuery` |

Finding regressions in `crates/execution/tests/findings.rs`:

| Finding | Test | Mutation that must fail |
| --- | --- | --- |
| F1 | `f1_timeout_then_venue_expired_resolves_via_query_expired` | R1 (same as P3) |
| F2 | `f2_purged_order_not_found_retries_under_fresh_id` (`vsubs = 1` per ID, `attempt = 1`) | R2, retry keeps same attempt |
| F3 | `f3_not_found_before_bound_stays_unknown_and_halted` (`elapsed = bound`, then `bound + 1 us`) | M7 |
| F5 | `f5_cancel_denied_without_ack_goes_unknown_and_queries` | M11 |
| F7 | `f7_retry_bumps_attempt_then_rejects_when_exhausted` (`MaxAttempts = 2`) | `Attempt::next` unbounded |
| F8 | `f8_recon_halt_invalidates_prior_approval_after_reset` (table-driven across all `HaltCause` variants) | M9 |
| F9 | `f9_kill_cancels_unsent_locally_and_never_submits` (`Cancelled{remaining = qty}`, `vsubs = 0`) | `KillCancel` sends venue cancel or leaves order dispatchable |

## Dispatch, retry, and halt epoch

- **Dispatch gate.** `GateDecision::evaluate` is a pure function of approval epoch, gate epoch, `approved_at`, `now`, `max_approval_age`, `halted`, `risk_halted`, `reduce_only`, `strict_reduce`, and `exposure_known`. It runs immediately before every dispatch including retries (`GateOK`).
- **Single-use approvals.** `submit` consumes `ApprovedOrder` and returns a `SpentApproval` containing binding evidence that cannot be dispatched again. Any retry requires a fresh `risk::check` (`Reapprove`) at the current epoch for the same intent, side, and remaining quantity while carrying over the existing reservation without duplicating it.
- **Every halt bumps the epoch (F8).** `Unknown` entry, reconciliation mismatch, kill, ban (`418` or `-1003`), risk trip, `IllegalTransition`, and `PayloadError` all call `RiskGate::latch(cause)`. No code path sets `halted` without bumping the epoch.
- **Unknown resolution.** Timeout or deny-without-ack moves the order to `Unknown`, latches a halt, keeps the reservation without speculative risk events, and queries by the current `ClientOrderId`. `QueryFilled`, `QueryCanceled`, and `QueryExpired` require complete consistent receipts and process missing receipts once. `QueryNotFound` follows the rules in [Pure transition function](#pure-transition-function). Working or ambiguous answers keep the order `Unknown` (N1). None of these queries clears the halt latch.
- **Definite refusal.** An unsent `PendingNew` with a stale approval and no reapproval moves to `Rejected` (`DispatchRefuse`). Never emit `Rejected` for an ambiguously sent order.

## Reconciliation, kill, and MockVenue

Reconciliation starts halted, takes one coherent cut, drains in-flight reports first, compares every order and position, and never repairs or adopts venue orders. A match keeps the latch until `operator_reset`. In v3.1, a mismatch latches `HaltCause::ReconMismatch` (bumping the epoch), and a match also requires that no earlier attempt of any intent stays open at the venue (`Matches`).

Kill steps:

1. Latch with `HaltCause::Kill`, bumping the epoch and invalidating pre-kill approvals.
2. Cancel orders. Unsent `PendingNew` becomes local `Canceled` via `(PendingNew, CancelRequested)` with `Cancelled{remaining = qty}` and a released reservation (F9). Sent orders become `PendingCancel`. `Unknown` orders stay `Unknown` while attempting cancel by ID. Foreign orders trigger cancel-all.
3. Drain and reconcile.
4. Flatten with a fresh risk-approved strictly reduce-only order dispatched immediately after approval (N4).
5. Any veto, ban, timeout, or residual exposure stays halted with an `Alert` (`KillStuck`).

Test-only `MockVenue` requirements behind a sealed `Venue` trait:

- Scriptable land, drop, and in-flight NEW outcomes.
- Fills, `EXPIRED` and `EXPIRED_IN_MATCH`, cancel, and purge (unfilled canceled or expired order returns `-2013`).
- HTTP `429` with `retry_after` and HTTP `418`.
- Arbitrary report reordering.

The carried-over v3 mock tests (renamed where v3.1 changed behavior) are `timeout_then_filled`, `failed_query_stays_unknown`, `duplicate_submit`, `timeout_existing_order_no_double`, `id_payload_conflict`, `not_found_retry_fresh_id` (formerly `not_found_retry_same_id`), `restart_mid_order_match_requires_reset`, `restart_mid_order_mismatch_alert`, `periodic_reconcile_due`, `target_grid_before_delta`, `negative_target_boundaries`, `price_rounding_less_aggressive`, `filter_min_max`, `mock_429_backoff_and_budgets`, `ban_418_halts`, `isolated_leverage_bounds`, `mode_leverage_reconcile_halts`, `close_is_reduce_only`, `reversal_two_distinct_approvals`, `kill_mid_partial_fill`, `flatten_risk_veto_stays_halted`, `approval_private_compile_fail`, `risk_gate_epoch_age`, `risk_event_replay_conflict`, `cancel_remaining_conflict`, `cancellation_race_once`, `client_id_vectors`, `json_doc_examples`, and `capacity_no_eviction`.

## Approval lifetime against dispatch latency (N4)

TLC showed that approve, age, and reapprove can livelock forever without dispatching under weak fairness. The model assumes strong fairness on flatten dispatch, so the implementation enforces that assumption structurally:

```rust
pub struct ApprovalTiming { max_approval_age: PositiveMicros, max_dispatch_latency: PositiveMicros }
impl ApprovalTiming {
	pub fn new(max_approval_age: PositiveMicros, max_dispatch_latency: PositiveMicros) -> Result<Self, ConfigError>;
	// Returns Err(ConfigError::ApprovalTtlNotAboveDispatchLatency) unless max_approval_age > max_dispatch_latency.
}
```

- `ExecutionConfig::new` requires `ApprovalTiming`, and `Limits::max_approval_age()` must equal `ApprovalTiming::max_approval_age()`. Mismatch returns `ConfigError::ApprovalAgeMismatch` at startup.
- A reapproval is dispatched in the same `submit` call that receives it, with no intervening queue, timer, or async wait. Internal latency stays zero and `max_dispatch_latency` bounds only the venue round-trip.
- `crates/execution/tests/n4_config.rs` tests `n4_config_rejects_ttl_not_above_dispatch_latency` (both equal and less-than cases) and plans `n4_reapproval_dispatched_in_same_step` (tracked in [DEFERRED.md](./DEFERRED.md)).

## Commit plan

1. **Types, transition, and 117-cell replay.** Adds `lifecycle.rs`, `ids.rs`, `authority.rs`, config types (`NotFoundAuthority`, `MaxAttempts`, `ApprovalTiming`), `lifecycle_matrix_117.rs`, `source_guards.rs`, `n4_config.rs`, and pure-lifecycle tests (rows 1, 7, 11, 13, 16) with no risk dependency.
2. **Reconciliation, kill, and `MockVenue` tests.** Adds `book.rs`, `gate.rs`, sealed `venue.rs`, `reconcile.rs`, `kill.rs`, `throttle.rs`, `dto.rs`, `fixtures/execution/` examples, and the remaining invariant, property, finding, and mock tests once `crates/risk` exists.
3. **Paper simulation boundary.** Originally planned as a definitive refusal stub (`VenueError::PaperNotWired`) until paper-driver types were pinned, later superseded by `PaperEngine` in `crates/execution/src/paper.rs` wired to `parangsae_risk::RiskGate` and `parangsae_sim::Ledger`.

## Acceptance checks

Run from the repository root:

```sh
cargo fmt --all -- --check
cargo clippy --workspace --all-targets -- -D warnings
cargo test --workspace
```

Additional acceptance requirements:

- Keep the CI `tla` job for `specs/tla/execution/OrderLifecycle.cfg` green (TLC 2.19, `-workers 1`, 139,379 distinct states, 910,304 generated states, depth 29, no error).
- Keep `crates/execution/tests/no_live_client.rs` unchanged (`git diff --exit-code crates/execution/tests/no_live_client.rs`).
- Attach 117-cell matrix output (30 legal, 87 illegal), fail-first and restored logs per invariant row, `proptest` case counts and seeds, and any surviving mutation as a finding.
- Kani proofs in `crates/execution/src/lifecycle.rs` (`#[cfg(kani)] mod proofs`) are optional for v0 and require separate CI approval. Candidate proofs verify that `transition` never yields `cum > qty`, `Attempt::next` never exceeds `MaxAttempts`, and `NotFoundAuthority::bound_us` never overflows.

## Contradictions resolved for TLA+ v3.1

| # | v3 rule | v3.1 specification rule |
| --- | --- | --- |
| C1 | v0 dispatch used attempt zero and retried with the same ID | Retry after authoritative `NotFound` uses `attempt + 1` and a fresh ID. Exhausted attempts return `Rejected` (F2, F7). |
| C2 | Retry moved the same approval token back through dispatch | Approvals are single-use. Retry requires fresh `risk::check` (`Reapprove`) at the current epoch while spent tokens hold binding evidence only. |
| C3 | Authoritative absence was undefined | Elapsed time since last send of that `ClientOrderId` must exceed `recvWindow + margin`. Earlier queries stay `Unknown` and halted (F3). |
| C4 | `QueryNotFound` after known acceptance was a conflict | Model allows retry when `cum == 0` even after `Ack` (unfilled cancel or expire followed by purge). Only `cum > 0` returns `InconsistentQuery`. |
| C5 | `(PendingCancel, CancelDenied)` mapped only to `Acked` or `PartiallyFilled` | Zero ack and zero fill maps to `Unknown` with halt and query (F5). |
| C6 | Only kill bumped the halt epoch | Every halt cause bumps the halt epoch (F8). |
| C7 | Kill canceled venue open orders and refused unsent intents as `Rejected` | Kill cancels unsent orders locally to `Canceled` (`Cancelled{remaining = qty}`, F9). Stale-approval refusal outside kill remains `Rejected`. |
| C8 | No `QueryExpired`, and matrix test checked 108 cells | Adds `QueryExpired` (F1). Matrix test checks 117 cells (`lifecycle_matrix_117`). |
| C9 | Deferred TLA+, Kani, and Cucumber | TLA+ is committed and checked in CI. v0 keeps Kani optional. |

## Known limits carried forward

- **F4.** Valid out-of-order reports still hit `IllegalTransition` (13 cells reached in TLC), halting with an `Alert`.
- **F6.** `PendingNew` carries both sent awaiting ack and unsent awaiting dispatch. The `sent` flag disambiguates in Rust.
- **F10.** `(PendingCancel, CancelRequested)` is legal and unreachable.
- **N1.** No `QueryOpen` event exists, so an open `Unknown` order stays `Unknown` and halted until it fills, expires, cancels, or is killed.
- **N2.** F5 increases F4 noise because a late `Ack` or `Fill` after deny to `Unknown` hits `IllegalTransition`.
- **N3.** A halt during kill invalidates the flatten approval and requires reapproval, causing a delay without deadlock.
- **Two-intent interleaving.** Pinned CI TLC runs with 1 intent. The partial two-intent safety run stopped at 12,075,999 distinct states (depth 26) with no violation, giving bounded evidence only. Two-intent Rust proptests supplement coverage without replacing exhaustive model checking.

## Later scope for v0.1

- **Demo adapter requirements.** Include a closed base-URL enum (demo host only), read-only signed queries first, submit and cancel gated behind a default-off flag, and HTTP mock-server tests only.
- **Submission approval.** Any real network order submission (including demo) requires explicit owner approval for that specific action.
- **Follow-up items.** Include TWAP and slicing, maker policy, a `QueryOpen` cell (N1), a dedicated two-intent TLC configuration, and Kani checks in CI.
