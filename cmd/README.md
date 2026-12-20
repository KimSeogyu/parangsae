# cmd

## Overview

Command-line binary entrypoints for the `parangsae` systematic event-driven and multi-sleeve trading monolith. Per the repository's single-CLI minimal surface area discipline, all operational subcommands (`collect`, `court`, `forward`, and `live`) live under a single binary package.

## Subdirectories & Boundaries

- `parangsae`: [./parangsae/README.md](./parangsae/README.md) — Single CLI binary (`package main`) routing data ingestion and non-secret credential checks (`collect`), 4-proposition adversarial strategy evaluation (`court`), frozen forward-paper sleeve execution (`forward`), and flag-gated KIS broker reconciliation with intraday OpenDART disclosure polling (`live`).
