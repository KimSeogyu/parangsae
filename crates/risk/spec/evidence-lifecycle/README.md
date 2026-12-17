# Owned execution outcomes and evidence lifetime

This ordinary bounded TLC safety model separates native execution, persistence, and owned evidence. It adds no generated SDK owner, Rust dependency, monetary writer, or shared mutable file. The Rust study and Python wrapper keep separate concrete invocation owners.

## State and contract

Two execution units have distinct run-start witnesses. `TrialOf` maps them to charged trial identities. `EvidenceLifetime.cfg` maps both units to `A`, and `EvidenceLifetime-distinct-trials.cfg` maps them to `A` and `B`. Both durable unit witnesses remain retained. `chargedTrials` is their exact set image, not the unit count and not a claim, PID, or exit count. The native binding retains each `run_id` and its `trial_id`. Partial, corrupt, or unreadable ledger evidence stays uncertain and cannot invent a charge.

All facts share the uniform tuple shape `<<integer, string>>`. Unit 0 is a sentinel for spawn attempt and observed process facts, while units 1 and 2 own entry and outcome facts. Ghost fact, payload, and start histories express retention obligations and are not restored or serialized application owners.

The model enforces nine invariants:

| Invariant | Obligation |
| --- | --- |
| `KnownFactsRetained` | A later failure cannot erase known attempt, process, entry, or outcome facts. |
| `KnownPayloadRetained` | An observed complete or technical payload stays resident or has truthful custody acknowledgment. |
| `DurableUnitStartsRetained` | Every known actual unit-start witness remains retained. |
| `ChargeIsTrialImage` | The charged trial set equals the exact image of actual durable unit starts. |
| `BothUnitStartWitnessesRetained` | Deduplicating a charge never drops either unit witness. |
| `TwoUnitChargeCardinality` | Two starts charge 1 for `A` and `A`, and 2 for `A` and `B`. |
| `KnownEntryCannotBecomePreSpawn` | A known attempt or entry cannot become a pre-spawn refusal. |
| `NoAutomaticRetry` | One invocation has at most one spawn attempt. |
| `OutcomeNotInvented` | A unit cannot become both known `Complete` and `Technical`. |

`ExecutionComplete` means native completion is known, not that reports are durable. Storage failure is an independent axis. A failed stream, result, or terminal append must retain known PID, exit status, outcome, and owned payload. An attempted spawn without a returned PID stays unresolved. Final failure can return the evidence owner, yet it cannot reset truth or retry automatically. Only a truthful acknowledgment permits resident release.

## Checks

Local verification ran `EvidenceLifetime.tla` and its three configurations in isolated directories using TLC 2.19 and TLA+ 1.7.4. Each run used `-Xmx512m`, one worker, seed 0, and fingerprint 0. Both same-trial and distinct-trial baselines completed with all invariants satisfied and no queued state. `EvidenceLifetime-bad-fallback.cfg` failed `KnownEntryCannotBecomePreSpawn` after an attempted spawn, storage failure, and false pre-spawn report. That failure is a deliberate fault control, not a product defect. [`native-binding.json`](native-binding.json) binds raw source, configuration, command, log, and result receipts. A prior heterogeneous representation error is retained separately and is not reported as a pass.

The model denominator is two finite units, two charged identities, fixed outcome tags, one optional process attempt, and bounded sets. Reachable-state counts stay in evidence and are not used as a quality score or unbounded proof. Set-valued variables and parameterized actions make this an ordinary TLC model rather than an SDK v2 scalar IR input. No generated owner is proposed.

`npm --prefix spec/sgd run verify` runs [`verify.py`](verify.py) in a fresh output directory, verifying both baselines and the named fallback fault without workflow, required-check, SDK, generated-source, or branch-protection changes.

To run the checker directly with a fresh output directory, execute:

```bash
python3 crates/risk/spec/evidence-lifecycle/verify.py \
	--jar specs/tla/tla2tools.jar \
	--out /path/to/new/evidence-lifetime-check
```

The runner checks the pinned JAR, rejects JVM override environment variables, and atomically claims a fresh output directory. It then runs three cases sequentially with a 512 MiB Java heap, one worker, and a 120-second timeout per case. It requires full baseline completion or the exact named invariant error, so parser or runtime failures cannot satisfy the fault case. It records source and configuration digests, command lines, observed PID and exit status, and raw logs with no automatic retry or output reuse. Only expected-case TLC state caches are removed, while unexpected cases keep their state directory. The 512 MiB limit caps the Java heap rather than total process memory or offheap usage.

## Concrete binding and limits

Read [`native-binding.json`](native-binding.json) for component bindings. Rust code must keep the unit outcome before terminal logging and retain previous units when a later start write fails. Python wrapper code must keep one monotone `Invocation` across stream, result, and `fsync` errors. Synthetic filesystem and child fault tests are separate evidence and do not follow from TLC alone.

The model assumes truthful entry, outcome, complete ledger-start identity, and custody acknowledgment. It does not prove file bytes, `fsync` behavior, crash durability, eventual output, fairness, or OS supervision. It also does not prove source clocks, actor scheduling, financial arithmetic, or runtime refinement. If all evidence sinks fail, retain the owned payload, error, and uncertainty instead of claiming persistence. This model does not change strategy semantics or establish statistical edge or live readiness.
