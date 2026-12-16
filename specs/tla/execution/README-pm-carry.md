# PmCarrySlice: TLA+ model of one 2-leg PM carry slice

`PmCarrySlice.tla` models one sliced Maker-Taker slice from `docs/blueprint-pm-carry.md` (Milestone 2). The perp maker goes first, then the spot IOC hedge with up to 3 retries. If the hedge runs out of retries or time, the slice auto-flattens and latches `HaltEpoch`. `PmCarrySliceTrace.tla` checks a JSONL trace from `crates/execution/src/pm_carry` against the model.

## Files

| File | Role |
| --- | --- |
| `PmCarrySlice.tla` | Protocol model: 13 actions, 6 invariants, 1 action property, 1 liveness property |
| `PmCarrySlice.cfg` | Pinned model-checking run (`MaxEpoch = 3`, `MaxSliceQty = 3`, `MaxRetries = 3`) |
| `PmCarrySliceTrace.tla` | Trace validation wrapper over `Init` / `Next` |

## Model choices

- **`sliceFilled` is an extra variable.** It counts the lots filled from the current maker order. A fill is bounded by what is left of the order (`MaxSliceQty - sliceFilled`), not by `unhedgedQty`. Without it, `NoUnhedgedBeyondOneSlice` would only restate the fill guard.
- **Partial fills leave the maker resting.** A later fill adds to the same unhedged exposure and keeps the retry count, so one exposure gets one 2-3 s hedge budget. `PerpMakerCancel` can cancel the rest at any time.
- **A halt does not take the approval back.** `UniMmrOrDrawdownEmergency` and `WatchdogTimeout` bump `haltEpoch`. The held `approvedEpoch` stays and is now stale. `DispatchPerpMaker` requires `approvedEpoch = haltEpoch`, and `RejectApproval` spends a stale or out-of-mode approval. This is the affine `PmApprovedSlice` shape in `crates/risk/src/pm_gate.rs`. The ghost `staleApprovalUsed` records any dispatch that used an old epoch.
- **The epoch saturates.** `Bump` stops at `MaxEpoch`, and `ApproveOpen` refuses at `MaxEpoch`. No approval can carry the saturated epoch, so a saturated halt cannot revalidate an old one. The Rust gate does the same thing by poisoning itself when the epoch cannot advance.
- **The hedge deadline can fire at any retry count.** `SpotHedgeExhaustedOrTimeout` is enabled throughout `AwaitingSpotHedge`. `SpotHedgeFailRetry` stops at `MaxRetries`, so a failure at the last retry has only the exhaust exit.
- **Hedging and flattening ignore risk mode.** Both reduce exposure. `AutoFlattenComplete` has no `riskMode` guard.
- **`OperatorReset` also clears `DeleverOnly`.** `pm_gate.rs` says only `operator_reset` de-escalates. It requires `unhedgedQty = 0` and no resting maker, and it never touches `haltEpoch` or `approvedEpoch`.
- **`UniMmrDelever` leaves a resting maker in place.** The brief only asks for the mode change. Whether `DeleverOnly` should cancel the opening maker is open for PR-05.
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
| States generated | 1,789 |
| Distinct states | 416 (0 left on queue: the full state space) |
| Search depth | 15 |
| Wall time | 0.91 s (`time`, including JVM start) |
| Deadlock | none (default deadlock check on) |

All 6 invariants, `EpochNeverRewinds`, and `UnhedgedEventuallyResolved` hold.

## Planted-bug mutants

Each mutant is one `sed` edit on a `/tmp` copy of `PmCarrySlice.tla`, run with the same cfg. The committed spec was never edited. TLC caught all 6.

| Mutant | Edit | TLC result | Counterexample |
| --- | --- | --- | --- |
| M1 | `DispatchPerpMaker` guard `approvedEpoch = haltEpoch` becomes `approvedEpoch # NoApproval` | `Invariant ApprovalsNotUsedAcrossHalt is violated`, exit 12 | `ApproveOpen` (epoch 0), `HaltAll` (epoch 1), `OperatorReset`, `DispatchPerpMaker` with the epoch-0 approval sets `staleApprovalUsed = TRUE` (5 states) |
| M2 | `HaltAll` keeps the maker (no `CancelMaker`) | `Invariant NoOpenMakerWhileHalted is violated`, exit 12 | `ApproveOpen`, `DispatchPerpMaker`, `HaltAll` (4 states) |
| M3 | `AutoFlattenComplete` also requires `riskMode # "Halted"` | `Deadlock reached`, exit 11 | `ApproveOpen`, `DispatchPerpMaker`, `PerpMakerFill`, `SpotHedgeExhaustedOrTimeout`, then stuck in `AutoFlatteningPerp` (5 states) |
| M3b | M3 with `-deadlock` | `Temporal properties were violated`, exit 13 | ends in `SpotHedgeExhaustedOrTimeout` then stuttering with `unhedgedQty > 0` (12 states) |
| M4 | `OperatorReset` sets `haltEpoch' = 0` | `Action property EpochNeverRewinds is violated`, exit 13 | `HaltAll`, `OperatorReset` (3 states) |
| M5 | drop `WF_vars(SpotHedgeExhaustedOrTimeout)` | `Temporal properties were violated`, exit 13 | 3 `SpotHedgeFailRetry` then stuttering in `AwaitingSpotHedge` (13 states) |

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

The pinned `tla2tools.jar` has no JSON module and no `POSTCONDITION`. So `jq` turns the JSONL into a generated module `MCPmCarrySliceTrace` that binds `TraceLog`, and acceptance is an inverted invariant. TLC reports `Invariant TraceNotFullyConsumed is violated` (exit 12) iff some behavior consumes every line, and it prints that behavior with the hidden variables filled in. A clean exit 0 means the trace was rejected, and the reported search depth `d` means line `d + 1` is the first line no behavior matches.

```sh
#!/usr/bin/env bash
# Usage: pm-trace-check.sh <trace.jsonl> [max_slice_qty] [max_retries]
# Exit 0 = accepted, 1 = rejected, 2 = TLC error.
set -euo pipefail
TRACE=$(realpath "$1") SLICE=${2:-3} RETRIES=${3:-3}
SPEC=${SPEC:-$(git rev-parse --show-toplevel)/specs/tla/execution}
JAR=${JAR:-$HOME/.local/share/mise/installs/http-tla2tools/1.7.4/tla2tools.jar}
W=$(mktemp -d /tmp/pm-trace.XXXXXX); trap 'rm -rf "$W"' EXIT
cp "$SPEC/PmCarrySlice.tla" "$SPEC/PmCarrySliceTrace.tla" "$W/"
jq -rs '
  def rec: "[phase |-> \(.phase|tojson), risk_mode |-> \(.risk_mode|tojson), halt_epoch |-> \(.halt_epoch|tonumber), unhedged_qty |-> \(.unhedged_qty|tonumber), retries_used |-> \(.retries_used|tonumber)]";
  "---- MODULE MCPmCarrySliceTrace ----\nEXTENDS PmCarrySliceTrace\nTraceData == <<\n"
  + (map("  " + rec) | join(",\n")) + "\n>>\n===="' "$TRACE" > "$W/MCPmCarrySliceTrace.tla"
EPOCH=$(jq -s 'map(.halt_epoch) | max + 1' "$TRACE")
cat > "$W/MCPmCarrySliceTrace.cfg" <<EOF
CONSTANTS
  MaxEpoch = $EPOCH
  MaxSliceQty = $SLICE
  MaxRetries = $RETRIES
  TraceLog <- TraceData
INIT TraceInit
NEXT TraceNext
CHECK_DEADLOCK FALSE
INVARIANT TraceNotFullyConsumed
EOF
cd "$W"
set +e
java -Xmx512m -cp "$JAR" tlc2.TLC -workers 1 -metadir "$W/meta" \
  -config MCPmCarrySliceTrace.cfg MCPmCarrySliceTrace.tla > tlc.log 2>&1
rc=$?
set -e
cat tlc.log
if [ "$rc" -eq 12 ] && grep -q "Invariant TraceNotFullyConsumed is violated" tlc.log; then
  echo "TRACE ACCEPTED"; exit 0
fi
if [ "$rc" -eq 0 ]; then
  d=$(sed -n 's/^The depth of the complete state graph search is \([0-9]*\).*/\1/p' tlc.log)
  echo "TRACE REJECTED: first unmatched line $((d + 1))"; exit 1
fi
echo "TLC error (exit $rc)"; exit 2
```

### Hand-written trace results (measured 2026-12-16)

`ok.jsonl` has 13 lines: approve (no-op line), dispatch, partial fill of 1, hedge success, fill of 2, 3 failed retries, exhaust (epoch 1, `Halted`), flatten, a repeated line, operator reset.

| Trace | Edit from `ok.jsonl` | Result |
| --- | --- | --- |
| `ok` | none | `TRACE ACCEPTED`, 14 distinct states, depth 13 |
| `bad-epoch` | halt keeps `halt_epoch` at 0 | `TRACE REJECTED: first unmatched line 10` |
| `bad-retry` | a 4th retry (`retries_used: 4`) | `TRACE REJECTED: first unmatched line 10` |
| `bad-reset` | reset straight from `AutoFlatteningPerp` with lots unhedged | `TRACE REJECTED: first unmatched line 11` |
