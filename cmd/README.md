# cmd

## Overview

Command-line binary entrypoints of `parangsae`. The repository keeps one command-line tool, so all subcommands (`collect`, `import`, `court`, `compare`, `forward` and `live`) live in one package.

## Subdirectories & Boundaries

- `parangsae`: [./parangsae/README.md](./parangsae/README.md) — Single CLI binary (`package main`) for KRX data collection and non-secret credential checks (`collect`), import of price files and Yahoo Finance data (`import`), strategy verdicts (`court`), uncounted strategy comparison (`compare`), frozen forward-paper sleeve execution (`forward`), and flag-gated KIS broker reconciliation with intraday OpenDART disclosure polling (`live`).
