# Signal Aggregation TLA+ Specification (`specs/tla/signals`)

## Overview

Formal TLA+ model (`SignalAggregation.tla`, `SignalAggregation.cfg`) and TLC JSONL trace-validation bridge (`SignalAggregationTrace.tla`, `signal-trace-check.sh`) for the 200-signal hierarchical aggregation and idempotent decision-emission protocol.

## Interface

- `MODULE SignalAggregation` (`[SignalAggregation.tla:SignalAggregation]`):
  - `CONSTANTS`: `Symbols`, `NumFamilies`, `MinActiveFamilies`, `ConflictFloorBps`, `MaxSeq`, `MaxCrashes` (`[SignalAggregation.tla:Symbols]`, `[SignalAggregation.tla:NumFamilies]`, `[SignalAggregation.tla:MinActiveFamilies]`, `[SignalAggregation.tla:ConflictFloorBps]`, `[SignalAggregation.tla:MaxSeq]`, `[SignalAggregation.tla:MaxCrashes]`).
  - `VARIABLES` (`vars`): `phase`, `watermarkSeq`, `decisionTs`, `admittedMaxTs`, `famStatus`, `ruleVeto`, `regimePerm`, `evalActive`, `evalAgreement`, `evalVeto`, `evalPerm`, `pendingTarget`, `pendingReason`, `committed`, `emitCount`, `crashes` (`[SignalAggregation.tla:vars]`).
  - Specification & actions: `Spec` (`Init /\ [][Next]_vars /\ Fairness`), `StartEpoch`, `AdmitCausalVote`, `RejectFutureObservation`, `GeneratorFaultOrStall`, `ApplyRuleVeto`, `SetRegimePermission`, `CloseBarrierAndAggregate`, `EmitDecision`, `AckAndFinishEpoch`, `CrashAndRestart`, `DuplicateIngressReplay`, plus integer weighting operators `FamilyWeight`, `WeightedSum`, `AgreementBps`, and `AgreementClass` (`[SignalAggregation.tla:Spec]`, `[SignalAggregation.tla:Next]`, `[SignalAggregation.tla:AgreementBps]`, `[SignalAggregation.tla:AgreementClass]`).
- `SignalAggregation.cfg`: TLC configuration binding `SPECIFICATION Spec` with `Symbols = {"XAUUSDT"}`, `NumFamilies = 3`, `MinActiveFamilies = 2`, `ConflictFloorBps = 3000`, `MaxSeq = 2`, `MaxCrashes = 1` (`[SignalAggregation.cfg:SPECIFICATION]`, `[SignalAggregation.cfg:CONSTANTS]`).
- `MODULE SignalAggregationTrace` (`[SignalAggregationTrace.tla:SignalAggregationTrace]`):
  - `CONSTANTS`: `TraceSym`, `TraceLog`; `VARIABLE`: `l` (`[SignalAggregationTrace.tla:TraceSym]`, `[SignalAggregationTrace.tla:TraceLog]`, `[SignalAggregationTrace.tla:l]`).
  - Specification & predicates: `TraceSpec` (`TraceInit /\ [][TraceNext]_<<vars, l>>`, whereas `signal-trace-check.sh` binds `INIT TraceInit` and `NEXT TraceNext` directly with `NumFamilies = 3`, `MinActiveFamilies = 2` in TLC while applying `--min-active-families` during `jq` trace projection), `Observed`, `CollectingSubStep`, `TraceNotFullyConsumed` (`[SignalAggregationTrace.tla:TraceSpec]`, `[SignalAggregationTrace.tla:Observed]`, `[SignalAggregationTrace.tla:TraceNotFullyConsumed]`, `[signal-trace-check.sh:MCSignalAggregationTrace.cfg]`).
- `signal-trace-check.sh [options] <trace.jsonl>` (`[signal-trace-check.sh:POSITIONAL]`):
  - Flags: `--symbol <SYM>`, `--min-active-families <N>` (default `2`), `--conflict-floor-bps <BPS>` (default `3000`), `--max-crashes <N>` (default auto from trace, min `1`), `--jar <PATH>`, `--prepend-init`, `--no-prepend-init`, `--quiet`, `-h` / `--help` (`[signal-trace-check.sh:--symbol]`, `[signal-trace-check.sh:--min-active-families]`, `[signal-trace-check.sh:--conflict-floor-bps]`, `[signal-trace-check.sh:--max-crashes]`, `[signal-trace-check.sh:--jar]`, `[signal-trace-check.sh:--prepend-init]`, `[signal-trace-check.sh:--no-prepend-init]`, `[signal-trace-check.sh:--quiet]`).
  - Environment overrides: `SPEC`, `TLA2TOOLS_JAR`, `JAR`, `JAVA` (`[signal-trace-check.sh:SPEC]`, `[signal-trace-check.sh:TLA2TOOLS_JAR]`, `[signal-trace-check.sh:JAR]`, `[signal-trace-check.sh:JAVA]`).
  - Exit codes: `0` (`TRACE ACCEPTED`), `1` (`TRACE REJECTED`), `2` (usage, projection, or TLC error) (`[signal-trace-check.sh:usage]`).

## Invariants

- Constant domain assumptions (`ASSUME`): non-empty `Symbols`, `NumFamilies \in Nat \ {0}`, `MinActiveFamilies \in 1..NumFamilies`, `ConflictFloorBps \in 0..10000`, `MaxSeq \in Nat \ {0}`, `MaxCrashes \in Nat` (`[SignalAggregation.tla:ASSUME]`).
- Safety invariants (`INVARIANTS` in `SignalAggregation.cfg`): `TypeOK`, `CausalAdmissionOnly` (`admittedMaxTs[s] <= decisionTs[s]`), `VetoAndStandDownDominate`, `ConflictResolvesToFlat`, `NoTradeOnQuorumLoss`, and `IdempotentDecisionEmission` (`emitCount[s][q] <= 1` and `(emitCount[s][q] = 1) <=> (committed[s][q] # Uncommitted)`) (`[SignalAggregation.tla:TypeOK]`, `[SignalAggregation.tla:CausalAdmissionOnly]`, `[SignalAggregation.tla:VetoAndStandDownDominate]`, `[SignalAggregation.tla:ConflictResolvesToFlat]`, `[SignalAggregation.tla:NoTradeOnQuorumLoss]`, `[SignalAggregation.tla:IdempotentDecisionEmission]`, `[SignalAggregation.cfg:INVARIANTS]`).
- Temporal action and liveness properties (`PROPERTIES` in `SignalAggregation.cfg`): `CommittedDecisionImmutable`, `WatermarkMonotonic`, and `NoDeadlockUnderPartialFault` under weak fairness (`WF_vars`) on barrier close, emission, and acknowledgement (`[SignalAggregation.tla:CommittedDecisionImmutable]`, `[SignalAggregation.tla:WatermarkMonotonic]`, `[SignalAggregation.tla:NoDeadlockUnderPartialFault]`, `[SignalAggregation.cfg:PROPERTIES]`).
- Trace validation checks: `signal-trace-check.sh` runs under `set -euo pipefail`, validates JSONL structure and single-symbol projection via `jq`, and checks inverted invariant `TraceNotFullyConsumed` (`l < Len(TraceLog)`) with `CHECK_DEADLOCK FALSE` so TLC exit `12` proves trace acceptance (`[signal-trace-check.sh:set -euo pipefail]`, `[SignalAggregationTrace.tla:TraceNotFullyConsumed]`).

## Side Effects

- `SignalAggregation.tla`, `SignalAggregationTrace.tla`, and `SignalAggregation.cfg` are pure declarative TLA+ specifications and configuration files (`[SignalAggregation.tla:SignalAggregation]`).
- `signal-trace-check.sh` allocates a temporary directory via `mktemp -d /tmp/signal-trace.XXXXXX`, copies the `.tla` modules, invokes `jq` to generate `projected.jsonl`, `MCSignalAggregationTrace.tla`, and `MCSignalAggregationTrace.cfg`, invokes `java -XX:+UseParallelGC -Xmx512m ... tlc2.TLC -workers 1` writing `tlc.log`, prints `TRACE ACCEPTED` / `TRACE REJECTED` verdicts to stdout (and diagnostics to stderr), and removes the temporary workspace via `trap 'rm -rf "$W"' EXIT` (`[signal-trace-check.sh:W]`, `[signal-trace-check.sh:jq]`, `[signal-trace-check.sh:JAVA_BIN]`).

## Verification

- Run: `./scripts/verify.sh heavy-tlc`

## Historical Archive Coverage (`rust-archive`)

Originally written for the archived Rust workspace (`git tag rust-archive`, no Go `XAUUSDT` 200-signal counterpart in `internal/`):
- `crates/core/src/signal_contract.rs` (`SignalBundle`, `AlphaVote`, `RuleOutput`, `RuleAction`, `RegimeVerdict`, `RegimePermission`)
- `crates/strategies/src/aggregate.rs` (`aggregate`, 4-stage `i128` fixed-point aggregation and Stage 4 Schmitt trigger)
- `crates/strategies/src/decision.rs` (`StrategyDecision`, `DecisionFlatReason`, `TransitionKind`)

## Model (`SignalAggregation.tla` + `SignalAggregation.cfg`)

Bounds checked by `SignalAggregation.cfg`:
- `Symbols = {"XAUUSDT"}`, `NumFamilies = 3`, `MinActiveFamilies = 2`, `ConflictFloorBps = 3000`, `MaxSeq = 2`, `MaxCrashes = 1`.
- Models monotonic per-symbol watermark progression (`watermarkSeq`, `decisionTs`), strict causal admission (`available_ts <= decision_ts`), future-observation rejection, partial generator faults/stalls, Family 7 `RuleFilter` vetoes, `RegimePermission::StandDown` (including `SessionClosed`), conflict damping (`agreement_bps < ConflictFloorBps`), crash-restart before acknowledgement, and duplicate ingress replay.

Checked invariants and properties:
1. `TypeOK`
2. `CausalAdmissionOnly` — `admittedMaxTs[s] <= decisionTs[s]` in every reachable state.
3. `VetoAndStandDownDominate` — any `RuleFilter` veto or `RegimePermission::StandDown` forces `pendingTarget = "Flat"`.
4. `ConflictResolvesToFlat` — `evalActive >= MinActiveFamilies` with `evalAgreement < ConflictFloorBps` forces `pendingTarget = "Flat"`.
5. `NoTradeOnQuorumLoss` — `evalActive < MinActiveFamilies` forces `pendingTarget = "Flat"`.
6. `IdempotentDecisionEmission` — `emitCount[s][q] <= 1` and `(emitCount[s][q] = 1) <=> (committed[s][q] # "Uncommitted")` across crashes, restarts, and duplicate ingress.
7. `CommittedDecisionImmutable` & `WatermarkMonotonic` — once committed, `committed[s][q]` never changes and `watermarkSeq[s]` never rewinds.
8. `NoDeadlockUnderPartialFault` — under weak fairness on barrier close, commit, and ack, every epoch that enters `Collecting` eventually commits and returns to `Idle` even when any subset (or all) of signal families stall or fault.

### Run TLC Model Check

```bash
./scripts/verify.sh heavy-tlc
```
*(Or invoke TLC directly against `specs/tla/tla2tools.jar` fetched by `./scripts/verify.sh fetch-tlc`.)*

## Trace Validation (`SignalAggregationTrace.tla` + `signal-trace-check.sh`)

Validates JSONL traces (originally formatted for archived `rust-archive` `parangsae-strategies` + `parangsae-risk`) directly against `SignalAggregation!Next` (pass `--jar specs/tla/tla2tools.jar`).

### Raw JSONL Schema (one JSON object per line)

```json
{
  "symbol": "XAUUSDT",
  "watermark_seq": 1,
  "decision_ts": 1767225600000000,
  "bar_close_time": 1767225599000000,
  "active_families": 4,
  "agreement_bps": 7500,
  "rule_veto": false,
  "regime_permission": "Allow",
  "target_ticks": 42000000,
  "flat_reason": "None",
  "event": "Commit"
}
```

Supported `event` values (default `"Commit"`):
- `"Commit"`: normal full epoch (`Collecting -> Evaluated -> Committed -> Idle`).
- `"CommitHoldAck"`: commit durable decision without returning to `Idle` yet (used right before `"CrashReplayAfterCommit"`).
- `"CrashReplayAfterCommit"`: crash before ack, re-evaluate same `watermark_seq`, verify idempotent commit (`committed_target` unchanged, `emit_count == 1`), return to `Idle`.
- `"DuplicateReplay"`: duplicate ingress of an already-committed `watermark_seq` while `Idle`, verifying `committed_target` and `emit_count` stay unchanged.

`flat_reason` maps Rust `DecisionFlatReason` variants directly:
- `"None"` (or `null`) -> `"None"`
- `"RuleVeto*"` -> `"RuleVeto"`
- `"SessionClosed"` / `"StandDown"` / `"RegimeStandDown"` -> `"StandDown"`
- `"InsufficientFamilies"` / `"QuorumLoss"` -> `"QuorumLoss"`
- `"SignalConflict*"` -> `"SignalConflict"`
- `"HoldDeadband"` / `"ExitHysteresis"` / `"RuleDampenedToZero"` / `"ZeroSignal"` / `"DeadbandOrZero"` -> `"DeadbandOrZero"`

### Run Trace Check

```bash
specs/tla/signals/signal-trace-check.sh --quiet --symbol XAUUSDT path/to/trace.jsonl
```

Exit codes: `0` = `TRACE ACCEPTED`, `1` = `TRACE REJECTED`, `2` = usage/projection/TLC error.
