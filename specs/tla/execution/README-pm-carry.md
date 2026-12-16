# PmCarrySlice: TLA+ model of one 2-leg PM carry slice

`PmCarrySlice.tla` models one sliced Maker-Taker slice from `docs/blueprint-pm-carry.md` (Milestone 2). The perp maker goes first, then the spot IOC hedge with up to 3 retries. If the hedge runs out of retries or time, the slice auto-flattens and latches `HaltEpoch`. `PmCarrySliceTrace.tla` checks a JSONL trace from `crates/execution/src/pm_carry` against the model.

## Files

| File | Role |
| --- | --- |
| `PmCarrySlice.tla` | Protocol model: 16 actions, 6 invariants, 1 action property, 1 liveness property |
| `PmCarrySlice.cfg` | Pinned model-checking run (`MaxEpoch = 3`, `MaxSliceQty = 3`, `MaxRetries = 3`) |
| `PmCarrySliceTrace.tla` | Trace validation wrapper over `Init` / `Next` |
| `pm-trace-check.sh` | Executable jq + TLC trace validator for pre-projected and raw `PmCarryEngine` JSONL traces |
| `crates/backtest/tests/pm_carry_tlc_trace.rs` | End-to-end Rust-to-TLC integration tests (valid scenarios + negative corrupted-trace mutants) |

## Model choices

- **`sliceFilled` is an extra variable.** It counts the lots filled from the current maker order. A fill is bounded by what is left of the order (`MaxSliceQty - sliceFilled`), not by `unhedgedQty`. Without it, `NoUnhedgedBeyondOneSlice` would only restate the fill guard.
- **Sub-cap slice sizes and partial fills.** A slice may have `target_qty < MaxSliceQty`, so a fill with `sliceFilled + q < MaxSliceQty` can either leave the maker resting or complete it (`openMakerExists' \in {TRUE, FALSE}`). A later fill adds to the same unhedged exposure and keeps its retry count. `PerpMakerCancel` can cancel the rest at any time.
- **Partial hedges and partial auto-flattens.** `SpotHedgeFailRetry` allows a partial spot IOC fill (`unhedgedQty' \in 1..unhedgedQty`) while spending one retry; `SpotHedgePartialQueued` models a full IOC fill that leaves a queued perp fill open with a fresh retry budget (`retriesUsed' = 0`); `AutoFlattenPartial` strictly reduces `unhedgedQty` before `AutoFlattenComplete` finishes to `FlattenedAndHalted`.
- **A halt does not take the approval back.** `UniMmrOrDrawdownEmergency` and `WatchdogTimeout` bump `haltEpoch` (even when already `Halted`, matching `PmRiskGate::latch_halt`). The held `approvedEpoch` stays and is now stale. `DispatchPerpMaker` requires `approvedEpoch = haltEpoch`, and `RejectApproval` spends a stale or out-of-mode approval. This is the affine `PmApprovedSlice` shape in `crates/risk/src/pm_gate.rs`. The ghost `staleApprovalUsed` records any dispatch that used an old epoch.
- **The epoch saturates.** `Bump` stops at `MaxEpoch`, and `ApproveOpen` refuses at `MaxEpoch`. No approval can carry the saturated epoch, so a saturated halt cannot revalidate an old one. The Rust gate does the same thing by poisoning itself when the epoch cannot advance.
- **The hedge deadline can fire at any retry count.** `SpotHedgeExhaustedOrTimeout` is enabled throughout `AwaitingSpotHedge`, resets `retriesUsed' = 0` outside a hedge, and allows a final partial IOC fill reduction before entering `AutoFlatteningPerp`. `SpotHedgeFailRetry` stops at `MaxRetries`, so a failure at the last retry has only the exhaust exit.
- **Hedging and flattening ignore risk mode.** Both reduce exposure. `AutoFlattenPartial` and `AutoFlattenComplete` have no `riskMode` guard.
- **`UniMmrDelever` cancels resting makers atomically.** Matches `PmCarryEngine::observe`, which invokes `cancel_all` on any escalation out of `Normal`.
- **`DispatchReduceInDelever` and `OperatorReset`.** `DispatchReduceInDelever` allows a risk-reducing maker slice while in `DeleverOnly` without weakening `NoOpenMakerWhileHalted` (`riskMode = "Halted" => ~openMakerExists`; risk-reducing `ReduceCarry` slices while `Halted` remain outside this single-slice invariant). `OperatorReset` requires `unhedgedQty = 0` and no resting maker, resets `phase' = "Idle"`, never rewinds `haltEpoch`, and de-escalates `Halted` to `Normal` or `DeleverOnly` (and `DeleverOnly` to `Normal`).
- **Fairness.** `WF_vars(SpotHedgeExhaustedOrTimeout)` says the hedge deadline eventually fires. `WF_vars(AutoFlattenComplete)` says a started flatten finishes.

## Properties

| Name | Kind | Statement |
| --- | --- | --- |
| `TypeOK` | invariant | every variable in its domain |
| `NoUnhedgedBeyondOneSlice` | invariant | `unhedgedQty <= MaxSliceQty` |
| `NoOpenMakerWhileHalted` | invariant | `riskMode = "Halted" => ~openMakerExists` |
| `ApprovalsNotUsedAcrossHalt` | invariant | `~staleApprovalUsed` |
| `HedgeExhaustionTriggersFlattenAndHalt` | invariant | `phase = "AutoFlatteningPerp" => riskMode = "Halted"` |
| `IdleMeansZeroUnhedged` | invariant | `phase \in {"Idle", "FlattenedAndHalted"} => unhedgedQty = 0` |
| `EpochNeverRewinds` | action property | `[][haltEpoch' >= haltEpoch]_vars` |
| `UnhedgedEventuallyResolved` | liveness | `(unhedgedQty > 0) ~> (unhedgedQty = 0)` |

## Model-checking result (measured 2026-12-16)

The mise shim `~/.local/share/mise/shims/tla2tools.jar` points at the mise binary. Use the jar under it. Its sha256 matches the CI pin in `run_tlc.sh` (`936a2620...`).

```sh
JAR=~/.local/share/mise/installs/http-tla2tools/1.7.4/tla2tools.jar
java -Xmx512m -cp $JAR tlc2.TLC -workers 1 -metadir /tmp/tlc-pm-slice \
  -config specs/tla/execution/PmCarrySlice.cfg specs/tla/execution/PmCarrySlice.tla
rm -rf /tmp/tlc-pm-slice
```

| Metric | Value |
| --- | --- |
| TLC | 2.19 of 08 August 2024 (rev 5a47802), Temurin 25.0.5.1, 1 worker |
| Result | `Model checking completed. No error has been found.` exit 0 |
| States generated | 6,881 |
| Distinct states | 938 (0 left on queue: the full state space) |
| Search depth | 12 |
| Wall time | 0.98 s (`time`, including JVM start) |
| Deadlock | none (default deadlock check on) |

All 6 invariants, `EpochNeverRewinds`, and `UnhedgedEventuallyResolved` hold.

## Planted-bug mutants

Each mutant is one edit on a `/tmp` copy of `PmCarrySlice.tla`, run with the same cfg. The committed spec was never edited. TLC caught all mutants (re-verified after the PR-07b alignment).

| Mutant | Edit | TLC result |
| --- | --- | --- |
| M1 | `DispatchPerpMaker` guard `approvedEpoch = haltEpoch` becomes `approvedEpoch # NoApproval` | `Invariant ApprovalsNotUsedAcrossHalt is violated`, exit 12 |
| M2 | `HaltAll` keeps the maker (no `CancelMaker`) | `Invariant NoOpenMakerWhileHalted is violated`, exit 12 |
| M2b | `SpotHedgeExhaustedOrTimeout` omits `LatchHalt` | `Invariant HedgeExhaustionTriggersFlattenAndHalt is violated`, exit 12 |
| M3 | `AutoFlattenComplete` disabled (`FALSE /\ ...`) | `Temporal properties were violated` (`UnhedgedEventuallyResolved`), exit 13 |
| M3b | M3 with `-deadlock` | `Temporal properties were violated` (`UnhedgedEventuallyResolved`), exit 13 |
| M4 | `OperatorReset` sets `haltEpoch' = 0` | `Action property EpochNeverRewinds is violated`, exit 13 |
| M5 | drop `WF_vars(SpotHedgeExhaustedOrTimeout)` | `Temporal properties were violated` (`UnhedgedEventuallyResolved`), exit 13 |

## Trace validation

### Trace contract for PR-05

One JSON object per line. Line 1 is the state before the first transition. Every later line is the state after exactly one model action, including `ApproveOpen` and `RejectApproval`, which change no observed field. A line that repeats the previous observation is also accepted as a no-op.

| JSON field | Model variable | Encoding |
| --- | --- | --- |
| `phase` | `phase` | one of the 5 phase strings |
| `risk_mode` | `riskMode` | `"Normal"`, `"DeleverOnly"`, or `"Halted"` (drop the `PmHaltCause`) |
| `halt_epoch` | `haltEpoch` | integer, starting at 0 |
| `unhedged_qty` | `unhedgedQty` | unhedged perp quantity in lots, where one slice is `MaxSliceQty` lots |
| `retries_used` | `retriesUsed` | failed hedge attempts retried for the current exposure; 0 outside a hedge |

`approvedEpoch`, `openMakerExists`, and `sliceFilled` stay hidden. TLC tries every hidden value consistent with the observed lines. The trace must start from a fresh executor (`Init`: `Idle`, `Normal`, epoch 0).

### Running a trace

The pinned `tla2tools.jar` has no JSON module and no `POSTCONDITION`. `specs/tla/execution/pm-trace-check.sh` uses `jq` to project traces into a generated `MCPmCarrySliceTrace.tla`/`.cfg` inside a per-run `/tmp/pm-trace.XXXXXX` directory (cleaned up via `trap`, with `-Djava.io.tmpdir="$W"` isolating TLC's extracted standard `.tla` modules for safe parallel runs). Acceptance is an inverted invariant: TLC reports `Invariant TraceNotFullyConsumed is violated` (exit 12) iff some behavior consumes every line (script exits `0` with `TRACE ACCEPTED`). A clean TLC exit 0 means the trace was rejected at line `d + 1` (script exits `1` with `TRACE REJECTED`). Usage, projection, or TLC errors exit `2`.

```sh
# Pre-projected 5-field trace (Init already on line 1):
./specs/tla/execution/pm-trace-check.sh <trace.jsonl> [max_slice_qty] [max_retries]

# Raw PmCarryEngine::export_trace_jsonl() trace (projects Completed/Canceled -> Idle,
# EmergencyUnwind -> Halted, exact-divides unhedged_qty by --lot-ticks, prepends Init):
./specs/tla/execution/pm-trace-check.sh \
  --symbol BTCUSDT --lot-ticks 1000000 --max-slice-qty 4 --max-retries 3 \
  <raw-engine-trace.jsonl>
```

### Real Rust-to-TLC trace validation (PR-07b, measured 2026-12-16)

`crates/backtest/tests/pm_carry_tlc_trace.rs` drives real `PmCarryEngine` instances, exports raw JSONL via `engine.export_trace_jsonl()`, and runs `specs/tla/execution/pm-trace-check.sh` against the pinned `tla2tools.jar`. Placing this integration harness in `parangsae-backtest` keeps `parangsae-execution` strictly free of `fs_write` and `process` effects under `spec/arch/ArchitecturePolicy.tla`.

```sh
sto-heavy -- cargo test -p parangsae-backtest --test pm_carry_tlc_trace -- --nocapture
```

#### Bugs and spec alignments uncovered by bridging real Rust traces

- **D1 (`engine.rs`, `types.rs`):** Added `PmTraceAction::PrepareSlice` emitted on `prepare_slice`, matching `ApproveOpen` so `prepare_slice` + `dispatch_slice` without a preceding `on_tick` validates cleanly.
- **D2 (production bug fixed in `engine.rs`):** `step()` previously committed `AutoFlatteningPerp` and recorded `SpotHedgeMissed` before `auto_flatten()` latched `Halted`, emitting an unhalted `{phase: "AutoFlatteningPerp", risk_mode: "Normal", halt_epoch: 0}` record that violated `HedgeExhaustionTriggersFlattenAndHalt`. `auto_flatten()` now latches `Halted` before committing `AutoFlatteningPerp` and recording.
- **D4 (production bug fixed in `engine.rs`, `fsm.rs`):** `operator_reset()` previously cleared the risk gate without resetting terminal FSMs from `FlattenedAndHalted` to `Idle` and without refusing resets while a resting maker remained open. It now returns `Err(PmExecError::Risk(PmRiskError::ResetUnsafe))` when any maker rests and resets terminal FSMs to `Idle`.
- **D3, D5–D10 (model alignments in `PmCarrySlice.tla`):** Aligned `retriesUsed' = 0` on `SpotHedgeExhaustedOrTimeout`, atomic maker cancellation on `UniMmrDelever`, sub-cap slice completion on `PerpMakerFill`, partial spot hedges (`SpotHedgeFailRetry` / `SpotHedgePartialQueued`), partial auto-flatten fills (`AutoFlattenPartial`), epoch bumps while already `Halted` (`LatchHalt`), and `DispatchReduceInDelever` / `OperatorReset -> DeleverOnly`, while keeping all 6 invariants, `EpochNeverRewinds`, and `UnhedgedEventuallyResolved` unweakened.

#### Valid real `PmCarryEngine` scenarios (all `TRACE ACCEPTED`, exit 0)

| Scenario | Description | Projected lines | TLC distinct states | `MaxSliceQty` | `MaxEpoch` | Verdict |
| --- | --- | ---: | ---: | ---: | ---: | --- |
| `S1_happy_partial` | Open (no leading tick) -> partial perp fill (1 lot) -> spot IOC -> second fill (3 lots) -> spot IOC -> `Completed` | 7 | 9 | 4 | 1 | `TRACE ACCEPTED` (exit 0) |
| `S2_transient_retry` | Open -> perp fill -> 2 missed spot IOCs -> 3rd attempt fills -> `Completed` | 7 | 8 | 4 | 1 | `TRACE ACCEPTED` (exit 0) |
| `S3_retry_exhaust_reset` | Open -> perp fill -> 3 retries + 4th miss -> `AutoFlatteningPerp` + `HaltEpoch=1` -> `FlattenFill` -> `FlattenedAndHalted` -> `OperatorReset` -> `Idle` | 11 | 12 | 4 | 2 | `TRACE ACCEPTED` (exit 0) |
| `S4_watchdog_reset` | Open -> maker working -> `WatchdogTimeout` (`CancelAll` + `HaltEpoch=1`) -> `OperatorReset` -> `Idle` | 6 | 7 | 4 | 2 | `TRACE ACCEPTED` (exit 0) |
| `S5_dst_seed42` | 80-step seeded DST on `BTCUSDT` (sub-cap slices, partial fills, partial IOCs, retries, exhausts, partial flattens, watchdogs, resets) | 102 | 151 | 4 | 5 | `TRACE ACCEPTED` (exit 0) |
| `S6_delever_and_reduce` | 3 full opens -> resting maker canceled atomically by `DeleverOnly` rally -> `ReduceCarry` in `DeleverOnly` -> `OperatorReset` | 26 | 33 | 4 | 1 | `TRACE ACCEPTED` (exit 0) |
| `S7_window_partial_flatten_double_halt` | 1 retry -> 3 s window expiry -> partial flatten (2+2 lots) -> second watchdog (`HaltEpoch` 1 -> 2) -> `OperatorReset` | 13 | 14 | 4 | 3 | `TRACE ACCEPTED` (exit 0) |
| `S8_multisym_BTCUSDT` | Interleaved `BTCUSDT`+`ETHUSDT` engine filtered via `--symbol BTCUSDT` | 8 | 10 | 4 | 2 | `TRACE ACCEPTED` (exit 0) |
| `S8_multisym_ETHUSDT` | Same multi-symbol trace filtered via `--symbol ETHUSDT` (omitting `--symbol` exits 2) | 6 | 7 | 3 | 2 | `TRACE ACCEPTED` (exit 0) |

#### Negative corrupted real-trace mutants (all `TRACE REJECTED`, exit 1)

| Mutant | Corruption applied to real exported trace | First unmatched line | Verdict |
| --- | --- | --- | --- |
| `N1_halt_epoch_stays_zero` | S3: force `halt_epoch = 0` on `Halted` records | line 8 of 11 | `TRACE REJECTED` (exit 1) |
| `N2_retries_used_4` | S3: inject `retries_used = 4` (exceeds `MaxRetries = 3`) | line 7 of 11 | `TRACE REJECTED` (exit 1) |
| `N3_reset_with_unhedged_qty` | S3: jump `AutoFlatteningPerp` -> `Idle`/`Normal` with `unhedged_qty = 4` | line 10 of 11 | `TRACE REJECTED` (exit 1) |
| `N4_unhalted_auto_flatten_d2` | S3: re-inject D2 (`AutoFlatteningPerp` with `risk_mode = Normal`, `halt_epoch = 0`) | line 8 of 12 | `TRACE REJECTED` (exit 1) |
| `N5_reset_stuck_in_flattened_d4` | S3: re-inject D4 (`OperatorReset` leaving `phase = FlattenedAndHalted`) | line 11 of 11 | `TRACE REJECTED` (exit 1) |
| `N6_epoch_rewind_on_reset` | S4: rewind `halt_epoch` from `1` to `0` on `OperatorReset` | line 6 of 6 | `TRACE REJECTED` (exit 1) |
| `N7_open_maker_while_halted` | S4: insert `PerpMakerWorking` while `risk_mode = Halted` | line 5 of 7 | `TRACE REJECTED` (exit 1) |
