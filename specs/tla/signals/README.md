# Signal Aggregation TLA+ Specification (`specs/tla/signals`)

Formal model and trace-validation bridge for the 200-signal hierarchical aggregation and idempotent decision-emission protocol.

## Covered Code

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
cd specs/tla/signals
mise exec java -- java -XX:+UseParallelGC \
  -cp "$HOME/.local/share/mise/installs/http-tla2tools/1.7.4/tla2tools.jar" \
  tlc2.TLC -workers 1 -metadir /tmp/tlc-sig-meta \
  -config SignalAggregation.cfg SignalAggregation.tla
```

## Trace Validation (`SignalAggregationTrace.tla` + `signal-trace-check.sh`)

Validates real Rust JSONL traces emitted by `parangsae-strategies` + `parangsae-risk` directly against `SignalAggregation!Next`.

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
