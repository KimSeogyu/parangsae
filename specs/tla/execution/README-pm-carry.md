# PmCarrySlice TLA+ model

`PmCarrySlice.tla` models one sliced Maker-Taker Portfolio Margin carry slice from [docs/blueprint-pm-carry.md](../../../docs/blueprint-pm-carry.md) (Milestone 2). The perp maker order rests first, and each perp fill triggers a spot IOC hedge with up to 3 retries. If the hedge exhausts retries or exceeds its time window, the slice auto-flattens the unhedged perp position and latches `HaltEpoch`. `PmCarrySliceTrace.tla` checks JSONL traces emitted by `crates/execution/src/pm_carry/` against the model.

## Files

| File | Role |
| --- | --- |
| `PmCarrySlice.tla` | Protocol model with 16 actions, 6 invariants, 1 action property, and 1 liveness property |
| `PmCarrySlice.cfg` | Pinned model-checking config (`MaxEpoch = 3`, `MaxSliceQty = 3`, `MaxRetries = 3`) |
| `PmCarrySliceTrace.tla` | Trace validation wrapper over `Init` and `Next` |
| `pm-trace-check.sh` | Executable `jq` and TLC trace validator for pre-projected and raw `PmCarryEngine` JSONL traces |
| `crates/backtest/tests/pm_carry_tlc_trace.rs` | End-to-end Rust-to-TLC integration tests covering valid scenarios and corrupted-trace mutants |

## Model design choices

- **Separate `sliceFilled` variable.** `sliceFilled` counts lots filled from the active maker order. Each fill is bounded by `MaxSliceQty - sliceFilled` instead of `unhedgedQty`, so `NoUnhedgedBeyondOneSlice` tests a real property rather than repeating the fill guard.
- **Sub-cap slice sizes and partial fills.** A slice may use `target_qty < MaxSliceQty`, so a fill with `sliceFilled + q < MaxSliceQty` either leaves the maker resting or completes it (`openMakerExists' \in {TRUE, FALSE}`). A later fill adds to the same unhedged exposure and preserves its retry count. `PerpMakerCancel` can cancel the remainder at any step.
- **Partial hedges and partial auto-flattens.** `SpotHedgeFailRetry` allows a partial spot IOC fill (`unhedgedQty' \in 1..unhedgedQty`) while spending one retry. `SpotHedgePartialQueued` models a full IOC fill that leaves a queued perp fill open with a fresh retry budget (`retriesUsed' = 0`). `AutoFlattenPartial` strictly reduces `unhedgedQty` before `AutoFlattenComplete` finishes in `FlattenedAndHalted`.
- **Halts invalidate approvals without revoking them.** `UniMmrOrDrawdownEmergency` and `WatchdogTimeout` bump `haltEpoch` even when already `Halted`, matching `PmRiskGate::latch_halt`. The held `approvedEpoch` stays intact and becomes stale. `DispatchPerpMaker` requires `approvedEpoch = haltEpoch`, and `RejectApproval` discards a stale or out-of-mode approval. This matches the affine `PmApprovedSlice` design in `crates/risk/src/pm_gate.rs`. Ghost variable `staleApprovalUsed` records any dispatch using an old epoch.
- **Saturating epoch.** `Bump` stops at `MaxEpoch`, and `ApproveOpen` refuses at `MaxEpoch`. No approval can hold the saturated epoch, so a saturated halt cannot revalidate an old approval. The Rust gate matches this by poisoning itself when the epoch cannot advance.
- **Hedge deadline at any retry count.** `SpotHedgeExhaustedOrTimeout` is enabled throughout `AwaitingSpotHedge`, sets `retriesUsed' = 0` outside a hedge, and allows one final partial IOC fill reduction before entering `AutoFlatteningPerp`. `SpotHedgeFailRetry` stops at `MaxRetries`, leaving only exhaustion on the final failed retry.
- **Risk-reducing actions ignore `riskMode`.** Both hedging and flattening reduce exposure, so `AutoFlattenPartial` and `AutoFlattenComplete` carry no `riskMode` guard.
- **Atomic maker cancellation on `UniMmrDelever`.** Matches `PmCarryEngine::observe`, which invokes `cancel_all` on any escalation out of `Normal`.
- **`DispatchReduceInDelever` and `OperatorReset`.** `DispatchReduceInDelever` permits a risk-reducing maker slice during `DeleverOnly` without weakening `NoOpenMakerWhileHalted` (`riskMode = "Halted" => ~openMakerExists`). Risk-reducing `ReduceCarry` slices during `Halted` sit outside this single-slice invariant. `OperatorReset` requires `unhedgedQty = 0` and no resting maker, resets `phase' = "Idle"`, never rewinds `haltEpoch`, and moves `Halted` to `Normal` or `DeleverOnly` (or `DeleverOnly` to `Normal`).
- **Fairness.** `WF_vars(SpotHedgeExhaustedOrTimeout)` states that the hedge deadline eventually fires. `WF_vars(AutoFlattenComplete)` states that a started flatten finishes.

## Properties

| Name | Kind | Statement |
| --- | --- | --- |
| `TypeOK` | invariant | Every variable stays in its domain |
| `NoUnhedgedBeyondOneSlice` | invariant | `unhedgedQty <= MaxSliceQty` |
| `NoOpenMakerWhileHalted` | invariant | `riskMode = "Halted" => ~openMakerExists` |
| `ApprovalsNotUsedAcrossHalt` | invariant | `~staleApprovalUsed` |
| `HedgeExhaustionTriggersFlattenAndHalt` | invariant | `phase = "AutoFlatteningPerp" => riskMode = "Halted"` |
| `IdleMeansZeroUnhedged` | invariant | `phase \in {"Idle", "FlattenedAndHalted"} => unhedgedQty = 0` |
| `EpochNeverRewinds` | action property | `[][haltEpoch' >= haltEpoch]_vars` |
| `UnhedgedEventuallyResolved` | liveness | `(unhedgedQty > 0) ~> (unhedgedQty = 0)` |

## Model-checking result

Measured on 2026-12-16 using the pinned `tla2tools.jar` 1.7.4 (`sha256` prefix `936a2620`, matching `run_tlc.sh`). Use the actual JAR file rather than the mise shim binary:

```sh
JAR=~/.local/share/mise/installs/http-tla2tools/1.7.4/tla2tools.jar
java -Xmx512m -cp "$JAR" tlc2.TLC -workers 1 -metadir /tmp/tlc-pm-slice \
	-config specs/tla/execution/PmCarrySlice.cfg specs/tla/execution/PmCarrySlice.tla
rm -rf /tmp/tlc-pm-slice
```

| Metric | Value |
| --- | --- |
| TLC | 2.19 of 08 August 2024 (rev `5a47802`), Temurin 25.0.5.1, 1 worker |
| Result | `Model checking completed. No error has been found.` (exit 0) |
| States generated | 6,881 |
| Distinct states | 938 (0 left on queue, full state space) |
| Search depth | 12 |
| Wall time | 0.98 s (`time`, including JVM startup) |
| Deadlock | None (default deadlock check enabled) |

All 6 invariants, `EpochNeverRewinds`, and `UnhedgedEventuallyResolved` hold.

## Planted-bug mutants

Each mutant applied one edit to a `/tmp` copy of `PmCarrySlice.tla` and ran with `PmCarrySlice.cfg` without modifying the committed spec. TLC caught every mutant after the PR-07b alignment:

| Mutant | Edit | TLC result |
| --- | --- | --- |
| `M1` | Change `DispatchPerpMaker` guard `approvedEpoch = haltEpoch` to `approvedEpoch # NoApproval` | `Invariant ApprovalsNotUsedAcrossHalt is violated` (exit 12) |
| `M2` | Remove `CancelMaker` from `HaltAll` | `Invariant NoOpenMakerWhileHalted is violated` (exit 12) |
| `M2b` | Remove `LatchHalt` from `SpotHedgeExhaustedOrTimeout` | `Invariant HedgeExhaustionTriggersFlattenAndHalt is violated` (exit 12) |
| `M3` | Disable `AutoFlattenComplete` with `FALSE /\ ...` | `Temporal properties were violated` on `UnhedgedEventuallyResolved` (exit 13) |
| `M3b` | Run `M3` with `-deadlock` | `Temporal properties were violated` on `UnhedgedEventuallyResolved` (exit 13) |
| `M4` | Set `haltEpoch' = 0` in `OperatorReset` | `Action property EpochNeverRewinds is violated` (exit 13) |
| `M5` | Drop `WF_vars(SpotHedgeExhaustedOrTimeout)` | `Temporal properties were violated` on `UnhedgedEventuallyResolved` (exit 13) |

## Trace validation

### Trace format

Write one JSON object per line. Line 1 records the state before the first transition. Every following line records the state after one model action, including `ApproveOpen` and `RejectApproval`, which leave observed fields unchanged. Repeating the previous observation is accepted as a no-op.

| JSON field | Model variable | Encoding |
| --- | --- | --- |
| `phase` | `phase` | One of the 5 phase strings |
| `risk_mode` | `riskMode` | `"Normal"`, `"DeleverOnly"`, or `"Halted"` (omit `PmHaltCause`) |
| `halt_epoch` | `haltEpoch` | Integer starting at 0 |
| `unhedged_qty` | `unhedgedQty` | Unhedged perp quantity in lots, where one slice equals `MaxSliceQty` lots |
| `retries_used` | `retriesUsed` | Failed hedge attempts retried for current exposure, 0 outside a hedge |

`approvedEpoch`, `openMakerExists`, and `sliceFilled` remain hidden. TLC searches every hidden assignment consistent with the observed lines. Every trace starts from a fresh executor in `Init` (`Idle`, `Normal`, epoch 0).

### Run trace validation

The pinned `tla2tools.jar` includes no JSON module and no `POSTCONDITION`. `specs/tla/execution/pm-trace-check.sh` uses `jq` to generate `MCPmCarrySliceTrace.tla` and `MCPmCarrySliceTrace.cfg` inside a per-run `/tmp/pm-trace.XXXXXX` directory cleaned up by a shell `trap`. Passing `-Djava.io.tmpdir="$W"` isolates extracted standard `.tla` modules for safe parallel execution.

Acceptance uses an inverted invariant. TLC reports `Invariant TraceNotFullyConsumed is violated` (exit 12) if and only if some behavior consumes every trace line, and the script exits `0` with `TRACE ACCEPTED`. A clean TLC exit `0` means the trace failed at line `d + 1`, and the script exits `1` with `TRACE REJECTED`. Usage, projection, and TLC errors exit `2`.

```sh
# Pre-projected 5-field trace with Init on line 1.
./specs/tla/execution/pm-trace-check.sh <trace.jsonl> [max_slice_qty] [max_retries]

# Raw PmCarryEngine::export_trace_jsonl() trace.
# Projects Completed and Canceled to Idle, divides unhedged_qty by --lot-ticks, and prepends Init.
./specs/tla/execution/pm-trace-check.sh \
	--symbol BTCUSDT --lot-ticks 1000000 --max-slice-qty 4 --max-retries 3 \
	<raw-engine-trace.jsonl>
```

### Real Rust-to-TLC trace validation

Measured on 2026-12-16 (PR-07b). `crates/backtest/tests/pm_carry_tlc_trace.rs` drives real `PmCarryEngine` instances, exports raw JSONL with `engine.export_trace_jsonl()`, and runs `specs/tla/execution/pm-trace-check.sh` against the pinned `tla2tools.jar`. Placing this integration test in `parangsae-backtest` keeps `parangsae-execution` free of `fs_write` and `process` effects under `spec/arch/ArchitecturePolicy.tla`.

```sh
sto-heavy -- cargo test -p parangsae-backtest --test pm_carry_tlc_trace -- --nocapture
```

#### Bugs and spec alignments found by real traces

- **D1 (`crates/execution/src/pm_carry/engine.rs`, `types.rs`).** Added `PmTraceAction::PrepareSlice` emitted by `prepare_slice` to match `ApproveOpen`, so `prepare_slice` followed by `dispatch_slice` without a leading `on_tick` validates cleanly.
- **D2 (production bug fixed in `engine.rs`).** `step()` previously committed `AutoFlatteningPerp` and recorded `SpotHedgeMissed` before `auto_flatten()` latched `Halted`. That sequence emitted `{phase: "AutoFlatteningPerp", risk_mode: "Normal", halt_epoch: 0}` and violated `HedgeExhaustionTriggersFlattenAndHalt`. `auto_flatten()` now latches `Halted` before committing `AutoFlatteningPerp` and recording the event.
- **D4 (production bug fixed in `engine.rs`, `fsm.rs`).** `operator_reset()` previously cleared the risk gate without resetting terminal FSMs from `FlattenedAndHalted` to `Idle` and without refusing resets while a resting maker remained open. It now returns `Err(PmExecError::Risk(PmRiskError::ResetUnsafe))` when any maker rests and resets terminal FSMs to `Idle`.
- **D3 and D5 through D10 (model alignments in `PmCarrySlice.tla`).** Aligned `retriesUsed' = 0` on `SpotHedgeExhaustedOrTimeout`, atomic maker cancellation on `UniMmrDelever`, sub-cap slice completion on `PerpMakerFill`, partial spot hedges (`SpotHedgeFailRetry` and `SpotHedgePartialQueued`), partial auto-flatten fills (`AutoFlattenPartial`), epoch bumps while already `Halted` (`LatchHalt`), `DispatchReduceInDelever`, and `OperatorReset` into `DeleverOnly`. All 6 invariants, `EpochNeverRewinds`, and `UnhedgedEventuallyResolved` stayed unweakened.

#### Valid real-engine scenarios

All 9 scenarios printed `TRACE ACCEPTED` and exited `0`:

| Scenario | Description | Projected lines | TLC distinct states | `MaxSliceQty` | `MaxEpoch` | Verdict |
| --- | --- | ---: | ---: | ---: | ---: | --- |
| `S1_happy_partial` | Open without leading tick, partial perp fill of 1 lot, spot IOC, second fill of 3 lots, spot IOC, `Completed` | 7 | 9 | 4 | 1 | `TRACE ACCEPTED` (exit 0) |
| `S2_transient_retry` | Open, perp fill, 2 missed spot IOCs, third attempt fills, `Completed` | 7 | 8 | 4 | 1 | `TRACE ACCEPTED` (exit 0) |
| `S3_retry_exhaust_reset` | Open, perp fill, 3 retries plus fourth miss, `AutoFlatteningPerp` and `HaltEpoch=1`, `FlattenFill`, `FlattenedAndHalted`, `OperatorReset`, `Idle` | 11 | 12 | 4 | 2 | `TRACE ACCEPTED` (exit 0) |
| `S4_watchdog_reset` | Open, maker working, `WatchdogTimeout` (`CancelAll` and `HaltEpoch=1`), `OperatorReset`, `Idle` | 6 | 7 | 4 | 2 | `TRACE ACCEPTED` (exit 0) |
| `S5_dst_seed42` | 80-step seeded DST on `BTCUSDT` covering sub-cap slices, partial fills, partial IOCs, retries, exhausts, partial flattens, watchdogs, and resets | 102 | 151 | 4 | 5 | `TRACE ACCEPTED` (exit 0) |
| `S6_delever_and_reduce` | 3 full opens, resting maker canceled atomically by `DeleverOnly` rally, `ReduceCarry` in `DeleverOnly`, `OperatorReset` | 26 | 33 | 4 | 1 | `TRACE ACCEPTED` (exit 0) |
| `S7_window_partial_flatten_double_halt` | 1 retry, 3-second window expiry, partial flatten (2 plus 2 lots), second watchdog (`HaltEpoch` 1 to 2), `OperatorReset` | 13 | 14 | 4 | 3 | `TRACE ACCEPTED` (exit 0) |
| `S8_multisym_BTCUSDT` | Interleaved `BTCUSDT` and `ETHUSDT` trace filtered with `--symbol BTCUSDT` | 8 | 10 | 4 | 2 | `TRACE ACCEPTED` (exit 0) |
| `S8_multisym_ETHUSDT` | Same multi-symbol trace filtered with `--symbol ETHUSDT` (omitting `--symbol` exits 2) | 6 | 7 | 3 | 2 | `TRACE ACCEPTED` (exit 0) |

#### Negative corrupted real-trace mutants

All 7 corrupted real-trace mutants printed `TRACE REJECTED` and exited `1`:

| Mutant | Corruption applied to real exported trace | First unmatched line | Verdict |
| --- | --- | --- | --- |
| `N1_halt_epoch_stays_zero` | In `S3`, force `halt_epoch = 0` on `Halted` records | line 8 of 11 | `TRACE REJECTED` (exit 1) |
| `N2_retries_used_4` | In `S3`, inject `retries_used = 4` (exceeds `MaxRetries = 3`) | line 7 of 11 | `TRACE REJECTED` (exit 1) |
| `N3_reset_with_unhedged_qty` | In `S3`, jump `AutoFlatteningPerp` to `Idle` and `Normal` with `unhedged_qty = 4` | line 10 of 11 | `TRACE REJECTED` (exit 1) |
| `N4_unhalted_auto_flatten_d2` | In `S3`, re-inject D2 (`AutoFlatteningPerp` with `risk_mode = Normal`, `halt_epoch = 0`) | line 8 of 12 | `TRACE REJECTED` (exit 1) |
| `N5_reset_stuck_in_flattened_d4` | In `S3`, re-inject D4 (`OperatorReset` leaving `phase = FlattenedAndHalted`) | line 11 of 11 | `TRACE REJECTED` (exit 1) |
| `N6_epoch_rewind_on_reset` | In `S4`, rewind `halt_epoch` from 1 to 0 on `OperatorReset` | line 6 of 6 | `TRACE REJECTED` (exit 1) |
| `N7_open_maker_while_halted` | In `S4`, insert `PerpMakerWorking` while `risk_mode = Halted` | line 5 of 7 | `TRACE REJECTED` (exit 1) |
