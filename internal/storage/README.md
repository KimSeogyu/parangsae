# `internal/storage`

## Overview
Storage subsystem grouping pure-Go (`CGO_ENABLED=0`) canonical market/control dataset persistence, manifest verification, and single-use holdout gating behind `internal/forward.FactIteratorFactory`.

## Subdirectories & Boundaries
- `parquet`: [./parquet/README.md](./parquet/README.md) — Pure-Go `parquet-go` 13-kind Parquet writer (`.spill-*` bounded external merge-sort), `schema_version: 2` manifest management, single-use `HoldoutUnlockToken` gating (`OpenHoldout`), monthly lazy-open k-way merge iterator, and canonical JSONL export (`ExportJSONLFile`).
