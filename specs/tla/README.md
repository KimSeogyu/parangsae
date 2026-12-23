# specs/tla

## Overview

TLA+ formal specifications and TLC model-checking configurations verifying idempotent manifest writes (`ManifestWrite.tla`), order lifecycle state machines and safety/liveness guarantees (`execution/`), multi-currency cash and perpetual margin/liquidation invariants (`ledger/`), and causal 200-signal hierarchical aggregation with JSONL trace validation (`signals/`). Checked in standard and heavy verification pipelines via `./scripts/verify.sh tla` and `./scripts/verify.sh heavy-tlc`.

## Local Interface & Invariants

- `MODULE ManifestWrite` ([./ManifestWrite.tla](./ManifestWrite.tla), [./ManifestWrite.cfg](./ManifestWrite.cfg)):
  - **Interface**: `CONSTANT Values` (`Values = {v1, v2}` in `ManifestWrite.cfg`); `VARIABLES phase, stored, rejected` (`vars == <<phase, stored, rejected>>`); specification `Spec` (`Init /\ [][Next]_vars`) over single-key write actions `Insert(v)`, `Same(v)`, and `Clash(v)` (`[ManifestWrite.tla:ManifestWrite]`, `[ManifestWrite.tla:Values]`, `[ManifestWrite.tla:vars]`, `[ManifestWrite.tla:Init]`, `[ManifestWrite.tla:Insert]`, `[ManifestWrite.tla:Same]`, `[ManifestWrite.tla:Clash]`, `[ManifestWrite.tla:Spec]`, `[ManifestWrite.cfg:SPECIFICATION]`).
  - **Invariants & Properties**: `TypeOK` (phase/value/conflict domain consistency), `ConflictKeepsStored` (`phase = "conflict" => stored \in Values`), and temporal action property `StoredStable` (`[][stored # "none" => stored' = stored]_vars` ensuring a committed value is never overwritten by a conflicting write) (`[ManifestWrite.tla:TypeOK]`, `[ManifestWrite.tla:ConflictKeepsStored]`, `[ManifestWrite.tla:StoredStable]`, `[ManifestWrite.cfg:INVARIANT]`, `[ManifestWrite.cfg:PROPERTY]`).
  - **Side Effects**: Pure declarative TLA+ model with no external side effects outside TLC execution (`./scripts/verify.sh tla`).

## Subdirectories & Boundaries

- `execution`: [./execution/README.md](./execution/README.md) — `OrderLifecycle` v3.1 TLA+ specification (`OrderLifecycle.tla`, 9 states x 13 events = 117 cells), 1-intent safety+liveness (`OrderLifecycle.cfg`) and 2-intent symmetry-reduced safety (`OrderLifecycleTwoIntentSafety.cfg`) profiles, committed transition matrix (`transitions.json`), and `run_tlc.sh`.
- `ledger`: [./ledger/MultiCurrencyPerp.tla](./ledger/MultiCurrencyPerp.tla), [./ledger/MultiCurrencyPerp.cfg](./ledger/MultiCurrencyPerp.cfg) — `MultiCurrencyPerp` TLA+ specification verifying multi-currency cash balances, FX flow conservation, initial/maintenance margin locking, funding transfers, bounded mark-price steps, bankruptcy insurance absorb, and mark-price liquidation (`TypeOK`, `ConservationHolds`, `LiquidationTriggersBelowMaintenance`, `NoNewExposureBelowMaintenance`).
- `signals`: [./signals/README.md](./signals/README.md) — `SignalAggregation` and `SignalAggregationTrace` TLA+ specifications (`SignalAggregation.tla`, `SignalAggregationTrace.tla`, `SignalAggregation.cfg`) and `jq`+TLC JSONL trace validator (`signal-trace-check.sh`).
