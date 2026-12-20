# specs

## Overview

Formal system, storage, execution, and signal-aggregation specifications for `parangsae`, checked via TLC model checking (`./scripts/verify.sh tla` and `./scripts/verify.sh heavy-tlc`).

## Subdirectories & Boundaries

- `tla`: [./tla/README.md](./tla/README.md) — TLA+ formal specifications and TLC configurations covering single-key idempotent manifest writes (`ManifestWrite.tla`), v3.1 order lifecycle safety and liveness (`execution/`), and causal signal aggregation with trace validation (`signals/`).
