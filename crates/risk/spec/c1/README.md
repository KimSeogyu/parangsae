# C1 opportunity control

This SGD v2 finite-owned model protects one control object held privately by the continuous backtest actor. It owns arming, pending evaluation, reservation, busy, temporary disabled, stopped, and deferred-epoch state. Signal code owns causal payload, window, and key classification only, and has no second `Armed` flag.

The model has no money, price, timestamp, pair-count, or trade-count variable. Repeated cycles are graph loops. A two-cycle integration example does not cap the actor at two pairs.

## Checked contract

The eight scalar variables are `mode`, `armed`, `evaluation`, `settledIdle`, `fundingPending`, `healthy`, `epochPending`, and `stoppedEver`. Every variable stays inside the exact finite owner.

An eligible evaluation reserves one intent only after a known-false evaluation arms the idle control. That transition consumes the evaluation and disarms the control. An ordinary pretrade size refusal does not fabricate a false financing signal.

A prospective policy or source epoch can disarm only healthy, fully settled idle state with no unpaid funding. It preserves native keys, money, and loss history. It does not enable temporary `Disabled` state and cannot reset `Stopped` state. `Busy` or `Reserved` work defers the epoch.

`fundingPending` represents any unpaid retained boundary. The actor sends `RecordFundingSettled` only when the entire funding map is settled. One receipt clearing one of several boundaries is not sufficient. Zero quantities alone do not establish settled idle state.

Not-yet-available input preserves arming. An idle `Gap` or `Quarantined` discontinuity first runs the guarded `RequestEpoch` and `NewEpoch` source-epoch sequence to clear old arming, then disables input. Missing indispensable input while active is a technical `Stop`.

## Native event boundary

Read [`api-mapping.json`](api-mapping.json) before integration. The actor runs every fallible source, key, clock, actor, and numeric check before consuming a generated event. It then applies the prevalidated native payload and `Keep` or `Advance` watermark choice infallibly. Generated acceptance alone does not mean the source key was consumed.

The generated owner is the sole writer of its control fields. `CarryEngine` and `CarryLedger` remain the financial and order authorities. No model action proves that a cash balance, price, source key, or receipt classification is true. A successful `Observe` can accompany halted risk and must map to `Stop`.

Only an eligible transition from armed `Idle` to `Reserved` authorizes one attempt to call the protected native order path. A rejected native `Plan` or `Dispatch` does not roll back arming or replay the consumed key.

## Model checks and controlled failures

Local verification ran the installed native SGD model, build, and inspect tools on this source. Positive finite exploration completed with no errors and an empty queue. All eight variables were retained across 25 concrete nodes and 129 edges. This is local evidence, not a hosted workflow claim.

The positive project fixes both bug constants to `FALSE`. Two negative projects each enable one deliberate fault:

| Project | Expected invariant failure |
| --- | --- |
| [`project-bad-disarm.json`](project-bad-disarm.json) | `ReservedBusyDisarmed` catches a reserved intent whose arming was not cleared. |
| [`project-bad-restart.json`](project-bad-restart.json) | `StoppedCannotRestart` catches a reset from stopped control to idle. |

Both failures were observed through the native TLC runner. Neither fault is an existing application bug. Never enable these constants in the positive project or weaken invariants to accept a faulty model.

Use native `sgd_model` with `project.json` and the pinned repository JAR for model-only review, and run the two negative projects in separate output folders. Use `sgd_inspect` to read the complete automaton. Executable generation requires `sgd_build` because imported DOT output is not executable authority. The local `generated/` directory holds model-only review output and no executable crate. The executable inventory lives at `spec/sgd/generated/c1-control` from the repository root. Never run model-only generation over that executable output.

The installed runner uses its supported 512 MiB Java heap and one worker. Do not use inherited JVM overrides or label this as a 256 MiB run.

## Generated Rust publication

Controlled generation from this repository-path project wrote its output into `spec/sgd/generated/c1-control`, retaining inventory and provenance. The generated Rust source matches the independently checked private crate. Do not edit those generated files or substitute private provenance.

The generated package name is `sgd-owned-c1opportunitycontrol-50dd0338899d`, and its Rust import name is `sgd_owned_c1opportunitycontrol_50dd0338899d`. Both names appear in [`spec/sgd/generated/c1-control/rust/Cargo.toml`](../../../../spec/sgd/generated/c1-control/rust/Cargo.toml) and [`spec/sgd/generated/c1-control/rust/README.md`](../../../../spec/sgd/generated/c1-control/rust/README.md). Confirm them before changing the backtest path dependency, and obtain `Ops/Release` review for that module edge and manifest. Do not inline the owner as a mutable application module.

The standalone crate must stay outside Cargo workspace members. Placing it under `crates/risk`, even with an exact `workspace.exclude`, causes multiple workspace roots on the checked Cargo version. The root `Cargo.toml` excludes `spec/sgd/generated/c1-control/rust`. The earlier local executable was retired through controlled model-only generation without editing generated manifests or state owners.

The generated API exposes `C1ControlMachine::new()`, `read()`, and `send(Event)`, preserving exact model action IDs. Inspect both before and after snapshots because an `EvaluateEligible` accepted while unarmed is not a reservation. Rejection preserves owner state and revision, while accepted self loops can advance revision. Read the generated Rust README for the exact native contract.

Independent native readback constructed fresh owners through the public API only. It checked every reachable node and event pair through canonical prefixes, full scalar snapshots, rejection immutability, and accepted self-loop revisions. It also checked eight repeated cycles, `Stop`, and pending funding and epoch behavior. Deliberately wrong expected edges and values failed the test before the correct expectations passed. This test does not cover unbounded histories or the native financial and event classifier.

The generated crate's revision-exhaustion test also passed on an isolated byte-identical copy using its internal test-only revision setup. The independent public test does not reach `u64::MAX`. The temporary build target was removed, and this unit ran no broad application or market test.

## Limits

This unit supplies finite control evidence only. It does not prove monetary arithmetic, affordability, clock inequalities, real key ordering, source truth, historical settlement or margin, actor integration, or production durability. Do not encode an account as an opaque string and treat equality as an accounting proof.

Each `new()` call creates an independent `Init` object. The real actor must retain one owner across continuous out-of-sample folds and cycles. Reset prevention, durable history, crash recovery, external-effect atomicity, and liveness need separate contracts and native tests. `StoppedWait` and `Replay` are explicit self loops and do not promise progress.

Test native `RiskObserve` classification, authoritative complete cuts, all-funding settlement, and exact key-watermark behavior at the adapter.
