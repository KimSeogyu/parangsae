# Research

This directory holds frozen experiment inputs, protocol amendments, preregistration records, and external research notes.

Frozen documents are pinned by their SHA-256 and are never edited, so some of their links no longer work. Links that start with `file:///home/agent/` point to the author's private workspace and cannot be opened by anyone else.

## Canonical trial log

[`prereg/trials.jsonl`](prereg/trials.jsonl) is the only log that counts court trials (`M` per `AssetClass`) and records holdout unlocks for this repository. `parangsae court` counts a run there when its `--prereg` lives in `prereg/` and refuses a preregistration anywhere else, so commit every new preregistration to `prereg/` before its first run. The log is append-only (`schema_version` 1 legacy rows and `schema_version` 2 `TRIAL`/`HOLDOUT_RESULT` rows) and verified against an embedded prefix checkpoint (`internal/forward/keys/trial_log_checkpoint.json`): never edit, reorder, cut or replace a row, and commit the new row with the result it records. `./scripts/verify.sh trial-log` fails when committed rows are missing or changed. Runs with `--scratch-trial-log` are reproductions or benchmarks; they are not trials and prove nothing, and their log must stay outside `prereg/`.

## Frozen sweep inputs

[`sweep-runner-inputs-v2.md`](sweep-runner-inputs-v2.md) is frozen with SHA-256 `be7f5dd05d9adc9d557355e509a4ab1c33742599a123a0167812b0fbec01dc75`. Do not edit it.

Protocol amendments apply on top of the frozen file:

1. [`sweep-runner-inputs-v2-amendment-1.md`](sweep-runner-inputs-v2-amendment-1.md) defines train-end flatten as the open of the last `count > 0` minute before train end, with trading costs applied. This amendment replaces the frozen "mark close" sentence in Section 2.3.

## Portfolio Margin multi-symbol carry (PM1)

These documents record the PM1 preregistration, data probes, and Dev diagnostics:

- [2026-12-16 PM multi-symbol carry preregistration draft](prereg/2026-12-16-pm-multisymbol-carry.md). Preserved pre-outcome draft (`sha256=cfea9b9bc36453d4cff3ca6da8609e2e19e5cebe09e8feb4233d606677d0980a`). Do not edit it in place. Record post-diagnostic protocol updates in a new revision file.
- [5-symbol Binance Vision ingestion probe](https://github.com/KimSeogyu/parangsae/blob/rust-archive/docs/data/multisymbol-vision-probe.md). Live archive availability and verification check across `BTCUSDT`, `ETHUSDT`, `SOLUSDT`, `BNBUSDT`, and `XRPUSDT`.
- [PM1 2024 empirical pilot](https://github.com/KimSeogyu/parangsae/blob/rust-archive/docs/data/pm1-empirical-pilot.md). Historical point-in-time diagnostic run pinned to commit `f512be6d`. Its raw artifact `runs/pm1-pilot-2024/summary.json` is preserved in git history (`0cd5712`).
- [PM1 2023-2025 Dev evaluation](https://github.com/KimSeogyu/parangsae/blob/rust-archive/docs/data/pm1-dev-2023-2025-evaluation.md). Unfrozen Dev diagnostic over 884 scored days. Holdout (`2025-10-01` to present) remains locked.

## External research and independent review

- [Quant knowledge hub](knowledge/README.md). Source-by-source notes, event-driven research, access and coverage limits, and handoff questions for the existing developer. This hub is research input only and does not alter frozen experiments or grant trading authorization.

## 2026-12-22 KRX monthly ETF family

Eight rule-based ETF strategies, preregistered as one batch before any run on real data. Each file fixes the universe, rule, costs, windows, risk tier and run order. Three earlier real-data trials (`tender`, `etf_cta`, `etf_risk_parity`) are disclosed in every file. Every strategy is judged at the family count of 11 trials (`family_dsr` in the court's `--dev-report-out` file), so a pass does not depend on the run order.

- [`etf_equal_weight`](prereg/2026-12-22-etf-equal-weight.md): 1/N over the multi-asset ETF set.
- [`etf_risk_parity_v2`](prereg/2026-12-22-etf-risk-parity-v2.md): inverse volatility over the multi-asset ETF set.
- [`etf_tsmom_12_1`](prereg/2026-12-22-etf-tsmom-12-1.md): 12-1 time-series momentum over the multi-asset ETF set.
- [`etf_trend_10m`](prereg/2026-12-22-etf-trend-10m.md): 10-month moving-average timing over the multi-asset ETF set.
- [`etf_relative_strength`](prereg/2026-12-22-etf-relative-strength.md): top-3 relative strength with an absolute filter over the multi-asset ETF set.
- [`etf_sector_mom_12_1`](prereg/2026-12-22-etf-sector-mom-12-1.md): top-3 KRX sector momentum with an absolute filter.
- [`etf_sector_lowvol`](prereg/2026-12-22-etf-sector-lowvol.md): three lowest-volatility KRX sectors.
- [`etf_sector_reversal_1m`](prereg/2026-12-22-etf-sector-reversal-1m.md): three worst KRX sectors of the last month.

All nine were judged once on 2026-12-22; see the [campaign report](reports/2026-12-22-strategy-campaign.md). Two pass P1-P3 (`etf_equal_weight`, `etf_trend_10m`) and none passes statistically.

One event strategy is preregistered after the batch as trial 12:

- [`tender`](prereg/2026-12-22-tender-2015-2024.md): the unchanged tender-offer rule on 107 symbols and 316 filings of 2015-2024.

## 2026-12-19 Multi-Asset Forward Paper & Research Campaign

Frozen research archive for the three parallel unseen forward paper engines (`2026-12-21` onward) and the closed 2-year Holdout verdict (`2025-01-01..2026-12-17`). The forward trial log and receipt verification live in `internal/forward`, while point-in-time `Causal[T]` guards, calendar/bar hygiene, and disclosure supersession now live in `internal/timeline`, `internal/spec`, `internal/event/codec`, and `internal/runtime`; the Rust crates that these documents name exist only at the `rust-archive` git tag. Local datasets, Parquet caches, and runtime state live under `./.parangsae_data/` (gitignored; legacy `/data/` is also gitignored).

- **Preregistrations (`research/prereg/`)**:
  - [2026-12-19-regime-portfolio-2yr-holdout.md](prereg/2026-12-19-regime-portfolio-2yr-holdout.md)
  - [2026-12-19-inst-rp-cta-forward.md](prereg/2026-12-19-inst-rp-cta-forward.md)
  - [2026-12-19-f1-pension-rebal-forward.md](prereg/2026-12-19-f1-pension-rebal-forward.md)
  - [2026-12-19-lft-qv-qm-forward.md](prereg/2026-12-19-lft-qv-qm-forward.md)
- **Reports (`research/reports/`)**:
  - [2026-12-19-first-principles-quant-master-thesis.md](reports/2026-12-19-first-principles-quant-master-thesis.md)
  - [2026-12-19-regime-portfolio-2yr-holdout-report.md](reports/2026-12-19-regime-portfolio-2yr-holdout-report.md)
  - [2026-12-19-track-l-pit-audit-summary.md](reports/2026-12-19-track-l-pit-audit-summary.md)
- **Campaign ledger & Day-0 snapshots (`research/ledger/2026-12-19-campaign/`)**: `decisions-regime-portfolio.tsv`, `decisions-inst-v3.tsv`, `decisions-lft-mft-extreme.tsv`, `mft_flow_summary.csv`, `inst_rp_cta_dev_summary.csv`, and Day-0 `2026-12-19` JSON snapshots.

Raw bulk scrape dumps, generated sweep parameter grids, and superseded run outputs were removed from HEAD during codebase detox and remain recoverable at commit `0cd5712`.
