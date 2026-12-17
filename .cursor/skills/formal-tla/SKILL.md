---
name: formal-tla
description: Add or change a TLA+ model under specs/tla and check it with TLC. Use when specifying a collector, order, or gate state machine, or when a model and the code disagree.
---

# Check TLA+ models with TLC

TLC is the model checker in this repository. A TLA+ file that has not passed TLC is a note, not a specification. Do not vendor the GPL formal-verify toolkit. CI runs `tlc2.TLC` from the pinned `tla2tools.jar` (TLA+ 1.7.4, TLC 2.19).

## Decide when to write a model

Write a TLA+ model when a state machine can accept an invalid event such as a sequence gap, a duplicate write, or a paper-to-live transition. Keep the finite bounds small enough that TLC completes in CI. Finite IDs and a single feed are enough for an ingest segment.

Existing models under `specs/tla/` include `IngestSegment.tla`, `ManifestWrite.tla`, `FactWriteEnvelope.tla`, `execution/OrderLifecycle.tla`, and `execution/PmCarrySlice.tla`. `specs/tla/IngestSegment.tla` models the ingest protocol, while `crates/collector/src/segment.rs` defines only the `SegmentPhase` enum without implementing those transitions. State the exact code-binding scope in the module comment whenever you add a new model.

## Update and check a model

1. Write each invariant in plain English, then write it in TLA+. Reject any invariant that merely repeats an action's `UNCHANGED` clause.
2. Put `SPECIFICATION`, `INVARIANT`, and `PROPERTY` in the `.cfg` file.
3. Run TLC from `specs/tla/` with `-workers 1` and a `-metadir` outside the repository. Keep `-workers 1` because TLC 2.19 can miss a liveness violation with multiple workers:

```bash
java -Xmx512m -cp /path/to/tla2tools.jar tlc2.TLC \
	-workers 1 -metadir /tmp/tlc-ingest \
	-config IngestSegment.cfg IngestSegment.tla
```

4. Before trusting a new invariant, plant a bug that violates it (such as appending during `gap` or accepting a duplicate ID). Confirm TLC exits non-zero and names the invariant, then restore the spec. Never weaken an invariant to match a bug.
5. Document what the finite model omits in the module comment. When matching Rust transitions exist, either update the model in the same change or record why the model did not change.

## Interpret TLC results

Keep the TLC verdict line. `Model checking completed. No error has been found.` is the passing result. Treat any violation as a real finding rather than deleting the property. CI fails whenever TLC exits non-zero.
