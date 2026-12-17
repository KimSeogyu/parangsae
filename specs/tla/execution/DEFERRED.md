# Deferred items from execution v0

This checklist tracks items deferred from Commit 2 of [impl-spec-v0.md](./impl-spec-v0.md). Since that original Commit 1 handoff, `crates/risk` and `PaperEngine` in `crates/execution/src/paper.rs` landed, resolving the risk-crate prerequisite and the old unguarded paper stub. The scripted `MockVenue` driver and the Commit 2 order-book tests listed below remain open in `crates/execution/tests/`.

## Invariant tests not implemented

- Row 2, `NoDuplicateSubmitPerClientOrderId` (`no_duplicate_submit_per_client_order_id`).
- Row 3, `NoTwoLiveVenueOrdersPerIntent` (`no_two_live_venue_orders_per_intent`).
- Row 4, `FillsAcrossAttemptsWithinApproved` (`fills_across_attempts_within_approved`).
- Row 5, `NoNewOrderAfterHalt` (`no_new_order_after_halt`, `gate_refuses_new_exposure_while_halted`).
- Row 6, `ReduceOnlyFlattenAlwaysApprovable` (`reduce_only_flatten_always_approvable`).
- Row 8, `CancelRemainingConsistent` (`cancel_remaining_consistent`).
- Row 9, `ApprovalsNotUsedAcrossHalt` (`approvals_not_used_across_halt`).
- Row 10, `NoSubmitOfPreKillOrders` (`no_submit_of_pre_kill_orders`).
- Row 12, `FlagImpliesHalted` (`flag_implies_halted`).
- Row 14, `ReduceOnlyNeverCrossesZero` (`reduce_only_never_crosses_zero`).
- Row 15, `UnknownHalts` (`unknown_halts`).

## Property tests not implemented

- P1, `HaltOnlyClearedByOperatorReset` (`halt_only_cleared_by_operator_reset`).
- P2, `KillEventuallyFlatOrFlagged` (`kill_eventually_flat_or_flagged`).
- P3, `UnknownResolvesWhenVenueDone` (`unknown_resolves_when_venue_done`).

## Finding tests not implemented

- F2, `f2_purged_order_not_found_retries_under_fresh_id` (venue submit count, reapproval, dispatch).
- F8, `f8_recon_halt_invalidates_prior_approval_after_reset` (every `HaltCause`, `RiskGate::latch`).
- F9 kill driver, `f9_kill_cancels_unsent_locally_and_never_submits` (zero venue cancels, `vsubs = 0`). The transition-level unsent cancel test (`f9_unsent_cancel_is_local_canceled` in `crates/execution/tests/findings.rs`) passes, while the kill driver remains unimplemented.

## N4 same-step dispatch

`n4_reapproval_dispatched_in_same_step` is not implemented. The startup config check requiring `max_approval_age > max_dispatch_latency` is implemented and tested in `crates/execution/tests/n4_config.rs`.

## MockVenue gap

No `MockVenue` exists in `crates/execution/tests/`. Nothing tracks per-order `vst`, `vcum`, `vsubs`, or `infl` for scripted multi-step tests of the rows, properties, and findings above.

## Resolved and open prerequisites

1. **Paper approval boundary (resolved).** The earlier `PaperVenue::submit` and `PaperOrder::new` stub was replaced by `PaperEngine` in `crates/execution/src/paper.rs`, which owns `RiskGate`, consumes `ApprovedOrder`, and updates `sim::Ledger`.
2. **Duplicate fill ID policy before persistence (open).** `apply_fill` in `crates/execution/src/lifecycle.rs` returns `TransitionError::ReportConflict` when `progress.fill_ids.contains(&fill_id)`, and `OrderBook` latches that conflict as a halt (tested by `duplicate_fill_is_report_conflict` in `crates/execution/tests/invariants.rs`). Decide whether an exact duplicate fill ID should be a no-op or a halt before persisting fill IDs.
