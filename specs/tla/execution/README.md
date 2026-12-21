# OrderLifecycle v3.1 TLA+ model

## Overview

`OrderLifecycle.tla` and `OrderLifecycle.cfg` specify the execution v0 order lifecycle at v3.1. v3.1 applies fixes F1, F2, F3, F5, F7, F8, and F9 to the earlier v3 design. The original v3 model lived in a separate external directory outside this repository. In this repository, `specs/tla/execution/OrderLifecycle.tla` is checked by `./scripts/verify.sh tla` (path-gated in `.github/workflows/tla.yml`, `-Xmx2g`, `-workers 1`), and `OrderLifecycleTwoIntentSafety.cfg` is checked by `./scripts/verify.sh heavy-tlc` (`.github/workflows/verify-heavy.yml`).

Historical model-checking counts below reflect the original v3.1 development runs alongside the committed `VIEW NoLastView` log (`tlc.log`). Those runs used TLC2 Version 2.19 (08 August 2024, rev `5a47802`) and `tla2tools.jar` 1.7.4 (`sha256` `936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88`). All timestamps use KST (UTC+9).

The historical v3 reference appears in [v3 reference](#v3-reference) below. Some v3 files (`states.dot.gz`) are not part of v3.1. See [Regenerable artifacts](#regenerable-artifacts).

## Interface

- `MODULE OrderLifecycle` (`[OrderLifecycle.tla:OrderLifecycle]`):
  - `CONSTANTS`: `Intents`, `MaxQty`, `MaxAge`, `MaxEpoch`, `InitPos`, `InitForeign`, `MaxAttempts`, `RecvWindow`, `Margin` (`[OrderLifecycle.tla:Intents]`, `[OrderLifecycle.tla:MaxQty]`, `[OrderLifecycle.tla:MaxAge]`, `[OrderLifecycle.tla:MaxEpoch]`, `[OrderLifecycle.tla:InitPos]`, `[OrderLifecycle.tla:InitForeign]`, `[OrderLifecycle.tla:MaxAttempts]`, `[OrderLifecycle.tla:RecvWindow]`, `[OrderLifecycle.tla:Margin]`).
  - Domain & transition matrix: 9 `States` (`PendingNew`, `Acked`, `PartiallyFilled`, `Filled`, `PendingCancel`, `Canceled`, `Rejected`, `Expired`, `Unknown`), 13 `Events` (`Ack`, `Fill`, `CancelRequested`, `CancelDenied`, `CancelConfirmed`, `Reject`, `Expire`, `Timeout`, `QueryFilled`, `QueryCanceled`, `QueryExpired`, `QueryNotFound`, `RaceFill`), and 117-cell `Allowed(s, e)` matrix (`[OrderLifecycle.tla:States]`, `[OrderLifecycle.tla:Events]`, `[OrderLifecycle.tla:Allowed]`).
  - `VARIABLES` (`vars`): `o`, `v`, `ap`, `gh`, `halted`, `flag`, `riskHalted`, `kills`, `killed`, `lpos`, `pos`, `foreign`, `fresh`, `last` (`[OrderLifecycle.tla:vars]`).
  - Specification & quotients: `Spec` (`Init /\ [][Next]_vars /\ Fairness`), `NoLastView` (13-variable TLC `VIEW` omitting `last`), and `IntentSymmetry` (`Permutations(Intents)` TLC `SYMMETRY`) (`[OrderLifecycle.tla:Spec]`, `[OrderLifecycle.tla:Init]`, `[OrderLifecycle.tla:Next]`, `[OrderLifecycle.tla:Fairness]`, `[OrderLifecycle.tla:NoLastView]`, `[OrderLifecycle.tla:IntentSymmetry]`).
- TLC configuration profiles:
  - `OrderLifecycle.cfg`: Primary 1-intent safety + liveness + reachability profile (`VIEW NoLastView`, `Intents = {i1}`, 17 `INVARIANT`s, 3 `PROPERTY` entries) (`[OrderLifecycle.cfg:SPECIFICATION]`).
  - `OrderLifecycleTwoIntentSafety.cfg`: 2-intent exhaustive safety-only profile (`VIEW NoLastView`, `SYMMETRY IntentSymmetry`, `Intents = {i1, i2}`, 16 safety `INVARIANT`s) (`[OrderLifecycleTwoIntentSafety.cfg:SPECIFICATION]`).
  - `OrderLifecycleSmall.cfg`: Reduced-constant DOT graph dump profile (`Intents = {i1}`, `MaxQty = 1`, `InitPos = {1}`, `InitForeign = {FALSE}`, `RecvWindow = 0`, `Margin = 0`, omitting `VIEW NoLastView`, 16 safety `INVARIANT`s) (`[OrderLifecycleSmall.cfg:SPECIFICATION]`).
  - `OrderLifecycleDump.cfg`: Historical v3 2-intent dump config (`Intents = {i1, i2}`, 11 `INVARIANT`s) (`[OrderLifecycleDump.cfg:SPECIFICATION]`).
- `run_tlc.sh`: Legacy rebuild script accepting `JAR` and `SMALL_GRAPH` (note: downstream Python generator scripts `gen_transitions.py`, `gen_lifecycle_dot.py`, and `make_mutants.py` are not checked into this repository; use `./scripts/verify.sh tla` and `./scripts/verify.sh heavy-tlc` for repository TLC verification) (`[run_tlc.sh:JAR]`, `[run_tlc.sh:SMALL_GRAPH]`).
- Supporting specification documents: [transitions-v3-to-v3.1.md](./transitions-v3-to-v3.1.md), [impl-spec-v0.md](./impl-spec-v0.md).

## Invariants

- Constant domain assumptions (`ASSUME`): `MaxQty \in Nat /\ MaxQty >= 1`, `MaxAge \in Nat`, `MaxEpoch \in Nat`, `InitPos \subseteq -MaxQty..MaxQty`, `InitForeign \subseteq BOOLEAN`, `MaxAttempts \in Nat /\ MaxAttempts >= 1`, `RecvWindow \in Nat`, `Margin \in Nat` (`[OrderLifecycle.tla:ASSUME]`).
- 16 safety invariants (`OrderLifecycle.cfg`, `OrderLifecycleTwoIntentSafety.cfg`, `OrderLifecycleSmall.cfg`): `TypeOK`, `NoDuplicateSubmitPerClientOrderId`, `NoTwoLiveVenueOrdersPerIntent`, `FillsAcrossAttemptsWithinApproved`, `NoNewOrderAfterHalt`, `ReduceOnlyFlattenAlwaysApprovable`, `FilledQtyNeverExceedsOrderQty`, `CancelRemainingConsistent`, `ApprovalsNotUsedAcrossHalt`, `NoSubmitOfPreKillOrders`, `NoGhostAcked`, `FlagImpliesHalted`, `CellsFollowMatrix` (also asserted pre-fingerprint inside `RecordCell`), `ReduceOnlyNeverCrossesZero`, `UnknownHalts`, and `CidInjective` (`[OrderLifecycle.tla:TypeOK]`, `[OrderLifecycle.tla:NoDuplicateSubmitPerClientOrderId]`, `[OrderLifecycle.tla:NoTwoLiveVenueOrdersPerIntent]`, `[OrderLifecycle.tla:FillsAcrossAttemptsWithinApproved]`, `[OrderLifecycle.tla:NoNewOrderAfterHalt]`, `[OrderLifecycle.tla:ReduceOnlyFlattenAlwaysApprovable]`, `[OrderLifecycle.tla:FilledQtyNeverExceedsOrderQty]`, `[OrderLifecycle.tla:CancelRemainingConsistent]`, `[OrderLifecycle.tla:ApprovalsNotUsedAcrossHalt]`, `[OrderLifecycle.tla:NoSubmitOfPreKillOrders]`, `[OrderLifecycle.tla:NoGhostAcked]`, `[OrderLifecycle.tla:FlagImpliesHalted]`, `[OrderLifecycle.tla:CellsFollowMatrix]`, `[OrderLifecycle.tla:RecordCell]`, `[OrderLifecycle.tla:ReduceOnlyNeverCrossesZero]`, `[OrderLifecycle.tla:UnknownHalts]`, `[OrderLifecycle.tla:CidInjective]`).
- Action and temporal liveness properties (`OrderLifecycle.cfg`): `HaltOnlyClearedByOperatorReset`, `KillEventuallyFlatOrFlagged` (using `SF_vars` on flatten dispatch), and `UnknownResolvesWhenVenueDone` (`[OrderLifecycle.tla:HaltOnlyClearedByOperatorReset]`, `[OrderLifecycle.tla:KillEventuallyFlatOrFlagged]`, `[OrderLifecycle.tla:UnknownResolvesWhenVenueDone]`).
- `run_tlc.sh` enforces `set -e`, verifies `$JAR` against SHA-256 `936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88`, and runs TLC with `-workers 1` required by `RecordReachedCells` (`[run_tlc.sh:JAR]`, `[run_tlc.sh:CMD]`, `[OrderLifecycle.tla:RecordReachedCells]`).

## Side Effects

- During TLC evaluation, `OrderLifecycle.tla` prints 117 `CELL` tuples via `ASSUME PrintMatrix` and mutates TLC register `1` (`TLCGet(1)` / `TLCSet(1, ...)`) in `RecordCell` and `RecordReachedCells` to print `REACHED` tuples to stdout (`[OrderLifecycle.tla:PrintMatrix]`, `[OrderLifecycle.tla:RecordCell]`, `[OrderLifecycle.tla:RecordReachedCells]`).
- `run_tlc.sh` verifies `$JAR` with `sha256sum -c -`, creates `.tlc.XXXXXX` via `mktemp -d` (cleaned up on `EXIT`), runs `java ... tlc2.TLC` (`-Xmx512m`, `-workers 1`), and expects external helper scripts (`gen_transitions.py`, `gen_lifecycle_dot.py`, `make_mutants.py`) plus Graphviz `dot -Tsvg` if regenerating auxiliary tables/diagrams (`[run_tlc.sh:TMP]`, `[run_tlc.sh:CMD]`, `[run_tlc.sh:SMALL_GRAPH]`).

## Verification

- Run: `./scripts/verify.sh tla`
- Run (2-intent safety): `./scripts/verify.sh heavy-tlc`

## Changes in v3.1

| Fix | TLA+ change |
| --- | --- |
| F1 | Adds event `QueryExpired` where `(Unknown, QueryExpired) = {Expired}` via action `QExpired` under weak fairness (`WF`). `QueryCanceled` already existed. Adds liveness property `UnknownResolvesWhenVenueDone` stating `(Unknown /\ venue order expired, canceled, or filled) ~> ~Unknown`, which holds. |
| F2, F3 | Makes `NotFound` authoritative only after a time bound. Abstract clock `o[i].el` counts ticks in `Unknown` since the last send of the current `ClientOrderId` and saturates at `Bound + 1`, where `Bound == RecvWindow + Margin`. `QNotFound` requires `el > Bound`. `QNotFoundEarly` fires before the bound, leaves the order `Unknown` and halted, and records `(Unknown, QueryNotFound, Unknown)`. `TickClock` encodes the physical assumption that an in-flight NEW lands or drops before `el` passes `Bound`. `VPurge` models the venue 3-day purge so an `Unknown` order that is canceled or expired with no fill and `el > Bound` disappears (`vst = "none"`), making the F2 scenario reachable (witness `findings/W1_F2_PurgeScenarioReachable`). |
| F7 | Every retry uses a fresh `ClientOrderId` `CID(i, a) == <<i, a>>` with `a = att + 1` and `Att == 0..MaxAttempts-1`. Exhausting attempts turns `NotFound` into `Rejected`. The venue tracks state per `(intent, attempt)`. Keeps `NoDuplicateSubmitPerClientOrderId` and adds `NoTwoLiveVenueOrdersPerIntent` (at most one attempt per intent is open, in flight, or the active `Unknown` or local-open attempt) and `FillsAcrossAttemptsWithinApproved` (sum of venue fills across attempts is at most approved quantity). |
| F5 | `(PendingCancel, CancelDenied)` adds `Unknown`. A deny on an order with no processed `Ack` (`~acked`) and no fill moves to `Unknown`, halts, and queries instead of creating a ghost `Acked`. Adds invariant `NoGhostAcked` (`st = Acked => acked`). |
| F8 | Every halt bumps `halt_epoch`, including recon mismatch, `Unknown` entry, kill, ban, `RiskHalt`, `IllegalTransition`, and `PayloadError`. `Bump == ap' = [j |-> FALSE]` invalidates pre-halt approvals across `OperatorReset`. `Reapprove` re-runs `risk::check` at the current epoch. Adds invariant `ApprovalsNotUsedAcrossHalt` via a ghost flag set if any submit uses a pre-halt approval. |
| F9 | `(PendingNew, CancelRequested)` adds `Canceled`. Kill cancels an unsent order locally and never submits it. Adds invariant `NoSubmitOfPreKillOrders` via a ghost flag set if an order existing at kill is later submitted. |

v3.1 also adds `Ban` (venue ban halts with `HaltG`) and `RecordReachedCells`. `RecordReachedCells` is a recorder, not an invariant check. It uses TLC register 1 to print `<<"REACHED", from, event, result>>` the first time each cell result occurs, which requires `-workers 1`. The v3 `-dump dot` method does not scale to the v3.1 state space.

Four sound normalizations plus two exact state-space quotients keep the finite state space small without weakening any checked property:

- Approvals are single-use. Dispatch consumes an approval, and a retry requires `Reapprove`.
- Dispatch clears the ghost `ph` flag.
- Resolving `Unknown` through a query resets `el`.
- `pk` is set only for `PendingNew` and `Unknown` orders.
- `VIEW NoLastView` omits the write-only diagnostic tuple `last` from TLC fingerprinting while `RecordCell` asserts `CellValid` and records reached cells on 100% of transitions before fingerprinting (`139,379` → `53,907` distinct states on 1-intent, `-61.3%`).
- `SYMMETRY IntentSymmetry` (`Permutations(Intents)`) collapses symmetric intent-slot permutations in safety-only `OrderLifecycleTwoIntentSafety.cfg` (`42,345,676` → `8,098,037` distinct states, `-80.9%`).

## Constants and state-space reduction

`OrderLifecycle.cfg` pins the v3.1 model constants below:

| Constant | v3 | v3.1 pinned | Note |
| --- | --- | --- | --- |
| `Intents` | `{i1, i2}` | `{i1}` | Reduced to 1 intent for tractable exhaustive checking |
| `MaxQty` | `2` | `2` | Unchanged |
| `MaxAge` | `0` | `0` | Unchanged |
| `MaxEpoch` | `1` | `1` | Bounds the number of kills |
| `InitPos` | `{0, 1}` | `{0, 1}` | Unchanged |
| `InitForeign` | `{FALSE, TRUE}` | `{FALSE, TRUE}` | Unchanged |
| `MaxAttempts` | not applicable | `2` | Added in v3.1 |
| `RecvWindow` | not applicable | `1` | Added in v3.1, abstract ticks |
| `Margin` | not applicable | `1` | Added in v3.1, abstract ticks (`Bound = 2`) |

The v3 two-intent constant set `{i1, i2}` exceeded memory and time bounds in v3.1, so `Intents` was reduced to `{i1}`. All other shared constants remained unchanged. Diagnostic safety-only runs (no `PROPERTY`, `-Xmx2g -workers 1`) were stopped while their queues were still growing:

| Run | Constants relative to pinned | Stopped at (KST) | Distinct, generated, depth, queue |
| --- | --- | --- | --- |
| 2 intents, `Margin 1` | `Intents {i1, i2}` | 10:27:31 | 4,558,872 distinct, 24,240,608 generated, depth 22, queue 919,359 |
| 2 intents, `Margin 0` | `Intents {i1, i2}`, `Margin 0` | 10:28:12 | 2,232,729 distinct, 10,596,422 generated, depth 19, queue 630,166 |
| A | `Intents {i1, i2}`, `Margin 0`, `MaxQty 1` | 10:33:39 | 3,367,302 distinct, 17,613,022 generated, depth 25, queue 602,218 |
| B | `Intents {i1, i2}`, `Margin 0`, `InitPos {1}`, `InitForeign {FALSE}` | 10:33:39 | 3,400,849 distinct, 17,681,769 generated, depth 24, queue 677,129 |
| D (pinned) | `Intents {i1}` | completed 10:31:56 | 139,379 distinct, 910,304 generated, depth 29, queue 0 |

Reducing scalar constants did not bound the two-intent state space because the cross-product of per-attempt venue records, clocks, and ghost variables dominates. One intent checks every per-intent invariant (`NoTwoLiveVenueOrdersPerIntent`, `FillsAcrossAttemptsWithinApproved`, `CidInjective`, epoch invalidation, and kill cancellation). Cross-intent interleaving is not checked in the pinned run. See [Two-intent safety run](#two-intent-safety-run).

## Pinned run results

`run_tlc.sh` executes the pinned run with `-Xmx512m` (`.github/workflows/tla.yml` executes `./scripts/verify.sh tla` with `-Xmx2g`):

```sh
java -XX:+UseParallelGC -Xmx512m -cp tla2tools.jar tlc2.TLC \
	-workers 1 -metadir <tmp> \
	-config OrderLifecycle.cfg OrderLifecycle.tla
```

Committed `tlc.log` (with `VIEW NoLastView` enabled in `OrderLifecycle.cfg`) records:

```text
Model checking completed. No error has been found.
323001 states generated, 53907 distinct states found, 0 states left on queue.
The depth of the complete state graph search is 29.
Finished in 25s at (2026-12-20 08:08:22)
```
*(Prior to adding `VIEW NoLastView`, the unquotiented 1-intent run generated `910,304` states and `139,379` distinct states in `50s`.)*

| Check | Kind | Result |
| --- | --- | --- |
| `TypeOK` | invariant | holds |
| `NoDuplicateSubmitPerClientOrderId` | invariant | holds |
| `NoTwoLiveVenueOrdersPerIntent` (F7) | invariant | holds |
| `FillsAcrossAttemptsWithinApproved` (F7) | invariant | holds |
| `NoNewOrderAfterHalt` | invariant | holds |
| `ReduceOnlyFlattenAlwaysApprovable` | invariant | holds |
| `FilledQtyNeverExceedsOrderQty` | invariant | holds |
| `CancelRemainingConsistent` | invariant | holds |
| `ApprovalsNotUsedAcrossHalt` (F8) | invariant | holds |
| `NoSubmitOfPreKillOrders` (F9) | invariant | holds |
| `NoGhostAcked` (F5) | invariant | holds |
| `FlagImpliesHalted`, `CellsFollowMatrix`, `ReduceOnlyNeverCrossesZero`, `UnknownHalts`, `CidInjective` | supporting invariants | hold |
| `RecordReachedCells` | recorder | always `TRUE` (prints `REACHED` lines) |
| `HaltOnlyClearedByOperatorReset` | action property | holds |
| `KillEventuallyFlatOrFlagged` | liveness | holds |
| `UnknownResolvesWhenVenueDone` (F1) | liveness | holds (fails in v3, see `R1`) |

The first pinned attempt failed `KillEventuallyFlatOrFlagged` with exit code 13 after 13,881 distinct states. TLC found a lasso (`KillFlatten`, `Tick`, `Reapprove`, `Tick`, repeating) where flatten dispatch never ran. Weak fairness on flatten dispatch is insufficient once `Reapprove` exists because dispatch is only intermittently enabled. v3.1 uses `SF_vars` on flatten dispatch instead (see finding N4).

`OrderLifecycleSmall.cfg` checks invariants only with reduced constants (`Intents {i1}`, `MaxQty 1`, `InitPos {1}`, `InitForeign {FALSE}`, `MaxAttempts 2`, `RecvWindow 0`, `Margin 0`) and `-dump dot`. `tlc-small.log` completed in 3 seconds with 185,783 generated states, 31,339 distinct states, depth 25, and no error.

## Transition table and diff

Running `python3 gen_transitions.py tlc.log transitions.json transitions-v3-to-v3.1.md` builds `transitions.json` and [transitions-v3-to-v3.1.md](./transitions-v3-to-v3.1.md) from the 117 `CELL` lines and `REACHED` lines in `tlc.log`. The script compares the table against a v3 transcription and expected v3.1 changes, exiting non-zero on any mismatch.

| Check | Value |
| --- | --- |
| Matrix dimensions | 9 states by 13 events (`QueryExpired` added) equals 117 cells (v3 had 108) |
| `CELL` lines and duplicates | 117 lines, 0 duplicates |
| Matches expected v3.1 | `true` (0 mismatched) |
| Legal and illegal cells | 30 legal, 87 illegal (v3 had 29 legal, 79 illegal) |
| Changes from v3 | 9 added, 3 changed, 0 removed |
| `(cell, result)` triples | 126, all unique |
| Reached cells | 41 cells (53 reached `(cell, result)` pairs) |
| Unreached legal cells | `(Acked, Ack)`, `(PendingCancel, CancelRequested)` |
| Unreached legal result | `(PartiallyFilled, Fill)` to `PartiallyFilled` (requires `MaxQty >= 3`, same as v3) |
| Illegal cells hit in venue-consistent runs | 13 (v3 had 16) |

Summary of cell changes from v3 (full table in [transitions-v3-to-v3.1.md](./transitions-v3-to-v3.1.md)):

- Added 9 `QueryExpired` cells for F1. Only `(Unknown, QueryExpired) = {Expired}` is legal, and the other 8 cells are `{}`.
- Changed `(PendingNew, CancelRequested)` from `{PendingCancel}` to `{Canceled, PendingCancel}` for F9.
- Changed `(PendingCancel, CancelDenied)` from `{Acked, PartiallyFilled}` to `{Acked, PartiallyFilled, Unknown}` for F5.
- Changed `(Unknown, QueryNotFound)` from `{PendingNew}` to `{PendingNew, Rejected, Unknown}` for F2, F3, and F7.
- Removed 0 cells.

Rerunning v3 with 1-intent constants still reaches every cell listed below, which confirms these reachability changes come from the v3.1 fixes rather than intent reduction:

- `(Acked, Ack)` is no longer reached because F5 removes the ghost-`Acked` path where a deny entered `Acked` before a late `Ack` arrived.
- `(PendingNew, CancelDenied)`, `(Acked, Reject)`, and `(Rejected, CancelDenied)` are no longer hit as `IllegalTransition` under F5, F7, and F9.

## Mutants and regression variants

Each variant directory under `mutants/` or `findings/` contains its mutated `.tla` file, a `.cfg` file (same pinned constants, `TypeOK`, and target check), `mutation.diff`, and `tlc.log`. All runs used the pinned CI command shape.

| Variant | Mutation | Target | TLC result | Generated, distinct, depth |
| --- | --- | --- | --- | --- |
| `M1_NoDuplicateSubmitPerClientOrderId` | `CID` ignores attempt (`<<i, 0>>`) so retry reuses ID | `NoDuplicateSubmitPerClientOrderId` | exit 12, violated | 165,386 generated, 31,740 distinct, depth 13 |
| `M2_NoNewOrderAfterHalt` | Gate ignores halt latch and halts do not bump epoch | `NoNewOrderAfterHalt` | exit 12, violated | 364 generated, 186 distinct, depth 6 |
| `M3_ReduceOnlyFlattenAlwaysApprovable` | `RiskApproves` skips reduce-only branch | `ReduceOnlyFlattenAlwaysApprovable` | exit 12, violated | 59 generated, 35 distinct, depth 3 |
| `M4_FilledQtyNeverExceedsOrderQty` | Applies overfill instead of `PayloadError` | `FilledQtyNeverExceedsOrderQty` | exit 12, violated | 185 generated, 69 distinct, depth 5 |
| `M5_CancelRemainingConsistent` | `EmitCancelled` omits `cum = vcum` | `CancelRemainingConsistent` | exit 12, violated | 92,114 generated, 20,223 distinct, depth 12 |
| `M6_HaltOnlyClearedByOperatorReset` | Matching `Reconcile` clears halt latch | `HaltOnlyClearedByOperatorReset` | exit 13, action property violated | 7 generated, 7 distinct, depth 2 |
| `M7_NoTwoLiveVenueOrdersPerIntent` | `QNotFound` omits `el > Bound` (F3 regression) | `NoTwoLiveVenueOrdersPerIntent` | exit 12, violated | 9,868 generated, 3,494 distinct, depth 8 |
| `M8_FillsAcrossAttemptsWithinApproved` | `Unknown` found `EXPIRED` retries full quantity under fresh ID | `FillsAcrossAttemptsWithinApproved` | exit 12, violated | 325,302 generated, 59,046 distinct, depth 16 |
| `M9_ApprovalsNotUsedAcrossHalt` | `Bump == UNCHANGED ap` (F8 regression) | `ApprovalsNotUsedAcrossHalt` | exit 12, violated | 702 generated, 407 distinct, depth 6 |
| `M10_NoSubmitOfPreKillOrders` | Kill does not bump epoch (F9 regression) | `NoSubmitOfPreKillOrders` | exit 12, violated | 739 generated, 427 distinct, depth 6 |
| `M11_NoGhostAcked` | Deny without `Ack` enters `Acked` (F5 regression) | `NoGhostAcked` | exit 12, violated | 12,486 generated, 4,146 distinct, depth 9 |
| `R1_F1_NoQueryExpired` | `QExpired` disabled (v3 behavior) | `UnknownResolvesWhenVenueDone` | exit 13, temporal property violated | 125,664 generated, 25,597 distinct, depth not reported |
| `R2_F2_SameIdRetryAfterPurge` | Definitive `NotFound` retry keeps same `CID` (v3 F2) | `NoDuplicateSubmitPerClientOrderId` | exit 12, violated | 164,516 generated, 31,259 distinct, depth 13 |
| `findings/W1_F2_PurgeScenarioReachable` | Witness invariant `PurgedOrderNeverRetried` | F2 scenario reachability | exit 12, violated as intended | 56,174 generated, 13,623 distinct, depth 11 |
| `findings/S1_GateOnlyMaskedByEpoch` | Gate ignores halt latch while epoch bump stays intact (old M2) | `NoNewOrderAfterHalt` | exit 0, survives (expected, see N5) | 910,874 generated, 139,379 distinct, depth 29 |

Representative counterexample traces:

- `R1_F1_NoQueryExpired` runs `Plan`, `DispatchTimeout`, `VExpire`, three `TickClock` steps, `DExpire` (`(Unknown, Expire) = IllegalV`), and `TimeoutEnv` in a loop. The order stays `Unknown` while expired at the venue.
- `R2_F2_SameIdRetryAfterPurge` runs `DispatchTimeout`, three `TickClock` steps, `VExpire`, `VPurge`, `QNotFound`, `Reapprove`, and `DispatchAck`, sending a second NEW under the same `CID` after purge.
- `findings/W1_F2_PurgeScenarioReachable` follows the same prefix through `VPurge` and `QNotFound`.

In v3, M1 tested `QNotFound` without `~infl`. That role moved to `M7_NoTwoLiveVenueOrdersPerIntent` against `NoTwoLiveVenueOrdersPerIntent`. The old gate-only M2 survives as `S1_GateOnlyMaskedByEpoch` (see finding N5).

## Two-intent safety run

`OrderLifecycleTwoIntentSafety.cfg` uses the v3 constants (`Intents {i1, i2}`, `MaxQty 2`, `MaxAge 0`, `MaxEpoch 1`, `InitPos {0, 1}`, `InitForeign {FALSE, TRUE}`) plus `MaxAttempts 2`, `RecvWindow 1`, and `Margin 1`, combined with `VIEW NoLastView` and `SYMMETRY IntentSymmetry`. It checks all 16 safety invariants exhaustively with no temporal properties under `-workers 1`:

```text
Model checking completed. No error has been found.
48679256 states generated, 8098037 distinct states found, 0 states left on queue.
The depth of the complete state graph search is 50.
Finished in 17min 42s
```

Compared to the unreduced run (`275,433,849` generated / `42,345,676` distinct states in `01h 05min`), `VIEW NoLastView` + `SYMMETRY IntentSymmetry` reduces distinct states by `80.9%` (`5.23x`) and generated states by `82.3%` (`5.66x`) with zero errors across the complete state graph.

## Findings in v3.1

- **N1. Open `Unknown` orders lack a resolving event.** The model has no `QueryOpen` event. A timed-out GTC order resting unfilled stays `Unknown` and halted until it fills, expires, cancels, or is killed. `UnknownResolvesWhenVenueDone` covers only expired, canceled, and filled orders. A future revision can add `(Unknown, QueryOpen) = {Acked}` or `{PartiallyFilled}` when `cum > 0`.
- **N2. F5 increases F4 alerts.** After a deny moves to `Unknown`, a late `Ack` or `Fill` hits `(Unknown, Ack)` or `(Unknown, Fill)`, triggering `IllegalTransition` and a halt. That behavior is safe and noisy.
- **N3. A halt during kill invalidates the flatten approval.** Under F8 and single-use approvals, the flatten requires `Reapprove` before dispatch. Because risk always approves a strictly reducing reduce-only order, this causes a delay instead of a deadlock.
- **N4. Approval TTL against dispatch latency livelock.** With `Reapprove`, an approval can age and reapprove forever without dispatching under weak fairness. The model assumes strong fairness (`SF_vars`) on flatten dispatch. The archived `rust-archive` implementation enforced `max_approval_age > max_dispatch_latency` and dispatched immediately after reapproval; Go `internal/execution` implements full 117-cell v3.1 lifecycle parity (`AllowedTransitions` + `StepOrder` verified against `transitions.json`) with synchronous dispatch and `ApprovalEpoch` validation across halts.
- **N5. `NoNewOrderAfterHalt` has two independent defenses.** Removing only the halt check from the dispatch gate (`S1_GateOnlyMaskedByEpoch`) is not observable because the epoch bump kills prior approvals and `risk::check` refuses non-reducing reapproval while halted. Only removing both defenses (`M2_NoNewOrderAfterHalt`) violates the invariant. Keep both checks for defense in depth.
- **N6. Two-intent scale.** Per-attempt venue records put two intents outside `-Xmx512m`. Exhaustive CI checking of cross-intent interleaving requires a dedicated two-intent config with `MaxAttempts 1` and no kill, or symmetry reduction.

## Known limits not fixed in v3.1

- **F4. Out-of-order reports still trigger `IllegalTransition`.** TLC reached 13 illegal cells in venue-consistent runs (recorded in `transitions.json`). Each halts with an alert, which is safe and noisy.
- **F6. `PendingNew` remains overloaded.** It represents both sent awaiting ack and unsent awaiting dispatch under a fresh `CID` (disambiguated in Go `internal/execution` via `OrderEntry.Sent`).
- **F10. `(PendingCancel, CancelRequested)` remains unreachable.** No second cancel is sent while a cancel is already pending.

## Model abstractions in v3.1

- **`halt_epoch`.** Modeled as boolean `ap[i]` meaning the approval epoch equals the current epoch. `Bump` sets every `ap` to `FALSE`. This abstraction is exact because epochs increase monotonically and are only compared for equality. `kills <= MaxEpoch` bounds kills, and the halted latch bounds other halts.
- **Abstract clock.** Counts ticks saturating at `Bound + 1` while `Unknown`. The physical assumption is that `recvWindow` plus clock skew is at most `Margin`, so no in-flight NEW remains once `el > Bound`.
- **Venue purge.** Modeled as one atomic step `VPurge` when canceled or expired with `vcum = 0` past `Bound`. Real 3-day wall time is omitted.
- **Venue ban.** Modeled only as a halt cause with an epoch bump, without rate-limit windows.
- **Attempt budget.** Fixed at 2 attempts per intent. Exhausting attempts yields `Rejected` in the model.
- **Single intent.** Pinned with `{i1}` as described in [Constants and state-space reduction](#constants-and-state-space-reduction).

## Regenerable artifacts

- `states-small.dot` (46,423,432 bytes, 31,339 states), `states-small.svg`, `tlc-small.log`, `lifecycle.svg`, `mutants/`, and `findings/` are gitignored (`.gitignore`).
- A full-constant `-dump dot` graph is not committed for v3.1. Add `-dump dot,colorize,actionlabels states.dot` to the pinned TLC command if you need it.
- Committed artifacts in this directory are `tlc.log`, `transitions.json`, `transitions-v3-to-v3.1.md`, and `lifecycle.dot` (note: external generator scripts `gen_transitions.py`, `gen_lifecycle_dot.py`, and `make_mutants.py` referenced by `run_tlc.sh` are not checked into this repo).

## Rerun v3.1 checks

Run from the repository root via `scripts/verify.sh` (which auto-fetches and verifies `specs/tla/tla2tools.jar` v1.7.4):

```sh
./scripts/verify.sh tla
./scripts/verify.sh heavy-tlc
```

## v3 reference

This section preserves the historical v3 baseline for comparison with v3.1. The v3 model represented the external `reports/execution-v0-spec.md` v3 document (`sha256` `406177757097b590a8607cd9a71d0ccd2dcef06fdf2c444cc17c1bca4b549dd7`) with 9 states and 12 events. All counts below come from the historical v3 TLC logs using TLC2 Version 2.19 and `tla2tools.jar` 1.7.4.

### v3 files

| File | Description |
| --- | --- |
| `OrderLifecycle.tla`, `OrderLifecycle.cfg` | v3 module and pinned config with all invariants and properties |
| `tlc.log` | Pinned run (`-workers 1 -Xmx512m`) including 108 printed `CELL` lines |
| `OrderLifecycleDump.cfg`, `tlc-dump.log`, `states.dot.gz` | Invariant-only `-dump dot,colorize,actionlabels` run (1,145,759,027 bytes raw, 708,408 nodes, 3,247,866 edges) |
| `OrderLifecycleSmall.cfg`, `tlc-small.log`, `states-small.dot`, `states-small.svg` | Reduced constants (1 intent, `MaxQty 1`, `InitPos {1}`, no foreign order) rendered by Graphviz |
| `lifecycle.dot`, `lifecycle.svg` | Abstracted 9-state graph built from `transitions.json` |
| `transitions.json`, `gen_transitions.py` | 108 cells generated from TLC output |
| `gen_lifecycle_dot.py` | Converts `transitions.json` into `lifecycle.dot` |
| `mutants/` | Six safety mutants plus one action-property mutant with `.tla`, `.cfg`, `mutation.diff`, and `tlc.log` |
| `findings/` | Counterexample variants demonstrating v3 issues F1 and F2 |
| `run_tlc.sh`, `make_mutants.py` | Rerun scripts |

### v3 constants

| Constant | Value | Meaning |
| --- | --- | --- |
| `Intents` | `{i1, i2}` | Intent slots with `ClientOrderId = <<intent, attempt=0>>` |
| `MaxQty` | `2` | Maximum absolute position and order quantity in abstract units |
| `MaxAge` | `0` | `max_approval_age` in ticks where `Tick` ages approvals |
| `MaxEpoch` | `1` | Bound on `halt_epoch` advances (one kill) |
| `InitPos` | `{0, 1}` | Restored settled position |
| `InitForeign` | `{FALSE, TRUE}` | Whether the venue holds an open order unknown to the book |

### v3 pinned results

```text
Model checking completed. No error has been found.
3247870 states generated, 708408 distinct states found, 0 states left on queue.
The depth of the complete state graph search is 26.
Finished in 01min 51s
fingerprint collision probability: optimistic 9.8E-8, actual 4.0E-8
```

| Check | Kind | Result |
| --- | --- | --- |
| `TypeOK` | invariant | holds |
| `NoDuplicateSubmitPerClientOrderId` | invariant | holds |
| `NoNewOrderAfterHalt` | invariant | holds |
| `ReduceOnlyFlattenAlwaysApprovable` | invariant | holds |
| `FilledQtyNeverExceedsOrderQty` | invariant | holds |
| `CancelRemainingConsistent` | invariant | holds |
| `FlagImpliesHalted`, `CellsFollowMatrix`, `ReduceOnlyNeverCrossesZero`, `UnknownHalts`, `CidInjective` | supporting invariants | hold |
| `HaltOnlyClearedByOperatorReset` | action property `[][...]_vars` | holds |
| `KillEventuallyFlatOrFlagged` (`killed ~> (KillDone \/ (halted /\ flag))`) | liveness under `WF` | holds |

The v3 dump run generated 3,247,870 states and 708,408 distinct states at depth 26 in 2 minutes 25 seconds. The v3 small config generated 21,026 states and 4,634 distinct states at depth 17 in 1 second with no error.

### v3 model semantics

- **Lifecycle matrix.** `Allowed(s, e)` encoded the 29 legal cells and 79 illegal cells (`{}` for `IllegalTransition`). An `ASSUME` printed all 108 cells into `tlc.log`. Every lifecycle step recorded `last = <<state, event, result>>`, checked by `CellsFollowMatrix`. Illegal venue-consistent reports left the order unchanged and halted with `result = "IllegalV"`. Impossible payloads such as overfills halted with `PayloadError`.
- **`ClientOrderId`.** Deterministic `CID(i) = <<i, 0>>`. Retries reused the same ID after `QueryNotFound` from `Unknown` only when `~infl`, no venue record, and zero fills. The venue counted NEW submits per CID in `vsubs`.
- **Timeout to `Unknown`.** A timed-out dispatch landed, stayed in flight, or dropped. `Unknown` halted new submits (`UnknownHalts`) and resolved via `QueryFilled`, `QueryCanceled`, or `QueryNotFound` without clearing the latch.
- **Reconciliation halt latch.** Initial state started halted. `Reconcile` ran only when quiet. A mismatch kept the halt and raised the alert flag without adopting venue orders. A match did not clear the latch. Only `OperatorReset` cleared `halted`, `flag`, and `riskHalted` after a fresh reconcile, zero `Unknown` orders, and `KillDone` if killed.
- **Zero-crossing split.** A plan crossing zero created only the reduce-only close leg first. The open leg was a separate `Plan` with its own approval and `GateOK` check.
- **Kill.** Set the halt latch, bumped `halt_epoch`, canceled known and foreign orders, and dispatched a strictly reducing reduce-only flatten. If no intent slot remained, `KillStuck` raised the alert flag.
- **RiskGate.** `GateOK(i)` required `ApprovalFresh(i)` (`aEp = epoch /\ aAge <= MaxAge`) and either unhalted normal mode or a strictly reducing reduce-only order with known exposure. `RiskHalt` modeled independent risk trips.
- **Venue.** Tracked `vst`, `vcum`, `vsubs`, and `infl` independently of the book. Reports (`DAck`, `DRej`, `DFill`, `DCresp`, `DExpire`) arrived in arbitrary order.
- **Cancel remaining.** `EmitCancelled` recorded `rem = qty - cum` only when `cum = vcum` (`CancelRemainingConsistent`).
- **`Parked`.** Explicit stutter action for halted-with-alert and exhausted-intent-bound end states so TLC did not flag benign deadlocks.

### v3 transition table and mutants

In v3, `gen_transitions.py` parsed the 108 `CELL` lines from `PrintMatrix` and computed reachability from `states.dot` (44 cells reached, 113 unique `(cell, result)` triples, `(PendingCancel, CancelRequested)` unreached, `(PartiallyFilled, Fill)` to `PartiallyFilled` unreached under `MaxQty 2`, and 16 illegal cells hit by venue-consistent runs).

| v3 mutant | Mutation | TLC result | Distinct, generated, depth |
| --- | --- | --- | --- |
| `M1 NoDuplicateSubmitPerClientOrderId` | `QNotFound` omits `~infl` | exit 12, invariant violated | 4,496 distinct, 10,242 generated, depth 8 |
| `M2 NoNewOrderAfterHalt` | Gate ignores `halted` and `riskHalted` | exit 12, invariant violated | 239 distinct, 336 generated, depth 6 |
| `M3 ReduceOnlyFlattenAlwaysApprovable` | `RiskApproves` skips reduce-only branch | exit 12, invariant violated | 27 distinct, 37 generated, depth 3 |
| `M4 FilledQtyNeverExceedsOrderQty` | Applies overfill (`cum = qty + 1`) instead of `PayloadError` | exit 12, invariant violated | 62 distinct, 108 generated, depth 5 |
| `M5 CancelRemainingConsistent` | `EmitCancelled` omits `cum = vcum` | exit 12, invariant violated | 37,924 distinct, 108,742 generated, depth 12 |
| `M6 HaltOnlyClearedByOperatorReset` | Matching `Reconcile` clears `halted` and `flag` | exit 13, action property violated | 6 distinct, 6 generated, depth 2 |

### v3 findings

- **F1. `Unknown` plus venue `EXPIRED` never resolves.** v3 lacked `QueryExpired`. `findings/F1_UnknownExpiredNeverResolves` failed `UnknownExpiredResolves` (exit 13, 20,959 distinct, 60,401 generated). Fixed in v3.1.
- **F2. Same-ID retry after archival causes duplicate submit.** Binance stops returning unfilled `CANCELED` or `EXPIRED` orders after 3 days (`-2013`), and `clientOrderId` is unique only among open orders. `findings/F2_ArchivedOrderNotFound_DuplicateSubmit` added `VForget` and violated `NoDuplicateSubmitPerClientOrderId` (exit 12, 9,268 distinct, depth 9). Fixed in v3.1.
- **F3. Authoritative `NotFound` was undefined.** A `NotFound` while NEW is in flight produces a duplicate (v3 M1). Fixed in v3.1 with `el > Bound`.
- **F4. Out-of-order reports hit 16 illegal cells.** The cells hit in v3 were `(PendingNew, CancelDenied)`, `(Acked, Reject)`, `(Filled, Ack)`, `(Filled, CancelDenied)`, `(PendingCancel, Reject)`, `(Canceled, Ack)`, `(Canceled, CancelConfirmed)`, `(Rejected, CancelDenied)`, `(Expired, Ack)`, `(Expired, CancelDenied)`, and `Unknown` with `Ack`, `Fill`, `CancelDenied`, `CancelConfirmed`, `Reject`, and `Expire`.
- **F5. Ghost `Acked`.** `(PendingCancel, CancelDenied)` without prior `Ack` produced `Acked`. Fixed in v3.1.
- **F6. `PendingNew` overloaded.** Carries both sent awaiting ack and unsent awaiting dispatch.
- **F7. Dead `attempt` field.** v3 never incremented `attempt` beyond 0. Fixed in v3.1.
- **F8. Recon halt did not bump `halt_epoch`.** Only kill bumped the epoch in v3. Fixed in v3.1.
- **F9. Unspecified kill on unsent `PendingNew`.** Fixed in v3.1.
- **F10. Unreachable `(PendingCancel, CancelRequested)`.** Legal and unused because no second cancel is sent while one is pending.
- **Slot-bound artifact.** With 2 intent slots, kill can run out of slots for flatten and end in `KillStuck` (`halted /\ flag`), which `KillEventuallyFlatOrFlagged` permits.

### v3 abstractions and Binance API notes

The model omits prices, exchange filters, rate limits, backoff timing, risk-event replay sequence numbers, payload bytes, multiple symbols, and hedge mode (`reduceOnly` is invalid in hedge mode or with `closePosition`). Quantities are abstract integers in `0..MaxQty` with one fill unit per step. Spurious arbitrary reports were omitted after exceeding 7.7 million states, while overfill (`SpurFill`) and out-of-order real reports remain. Liveness holds under the `WF` assumptions in `Fairness`. Operator actions and `Plan` have no fairness.

Supporting Binance USD-M futures API facts recorded during v3 modeling (from official API documentation search excerpts, connector javadoc, and binance-us documentation mirrors):

- **`POST /fapi/v1/order`.** `newClientOrderId` is unique among open orders and matches `^[\.A-Z\:/a-z0-9_-]{1,36}$`. `reduceOnly` is invalid in Hedge Mode or with `closePosition`. See <https://developers.binance.com/docs/derivatives/usds-margined-futures/trade/rest-api>.
- **`GET /fapi/v1/order`.** Requires `orderId` or `origClientOrderId`. Orders are not found if `CANCELED` or `EXPIRED` with zero fills and older than 3 days, or older than 90 days (F2). See <https://developers.binance.com/docs/derivatives/usds-margined-futures/trade/rest-api/Query-Order>.
- **Error codes.** `-1007 TIMEOUT` maps to `Unknown`, `-2013 NO_SUCH_ORDER` maps to `NotFound`, and `-1021` timestamp outside `recvWindow` maps to `VDrop`. See <https://developers.binance.com/docs/derivatives/usds-margined-futures/error-code>.
- **Order statuses.** `NEW`, `PARTIALLY_FILLED`, `FILLED`, `CANCELED`, `REJECTED`, `EXPIRED`, and `EXPIRED_IN_MATCH` (F1).
