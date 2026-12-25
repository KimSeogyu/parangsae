# cmd

## Overview

Command-line binary entrypoints of `parangsae`. The repository keeps one command-line tool, so all subcommands (`collect`, `import`, `export-jsonl`, `court`, `compare`, and `live`) live in one package.

## Subdirectories & Boundaries

- `parangsae`: [./parangsae/README.md](./parangsae/README.md) — Single CLI binary (`package main`) for KRX daily data collection and non-secret credential checks (`collect`), Parquet dataset ingestion from CSV, Yahoo Finance, and Binance Vision (`import`), canonical dev JSONL export (`export-jsonl`), four-proposition adversarial strategy verdicts and Ed25519 receipt signing (`court`), uncounted side-by-side strategy comparison (`compare`), and the Phase 1b fail-closed live-execution stub pending Phase 2a (`live`).
