# Research

This directory holds frozen experiment inputs, protocol amendments, preregistration records, and external research notes.

## Frozen sweep inputs

[`sweep-runner-inputs-v2.md`](sweep-runner-inputs-v2.md) is frozen with SHA-256 `be7f5dd05d9adc9d557355e509a4ab1c33742599a123a0167812b0fbec01dc75`. Do not edit it.

Protocol amendments apply on top of the frozen file:

1. [`sweep-runner-inputs-v2-amendment-1.md`](sweep-runner-inputs-v2-amendment-1.md) defines train-end flatten as the open of the last `count > 0` minute before train end, with trading costs applied. This amendment replaces the frozen "mark close" sentence in Section 2.3.

## Portfolio Margin multi-symbol carry (PM1)

These documents record the PM1 preregistration, data probes, and Dev diagnostics:

- [2026-12-16 PM multi-symbol carry preregistration draft](prereg/2026-12-16-pm-multisymbol-carry.md). Preserved pre-outcome draft (`sha256=cfea9b9bc36453d4cff3ca6da8609e2e19e5cebe09e8feb4233d606677d0980a`). Do not edit it in place. Record post-diagnostic protocol updates in a new revision file.
- [5-symbol Binance Vision ingestion probe](../docs/data/multisymbol-vision-probe.md). Live archive availability and verification check across `BTCUSDT`, `ETHUSDT`, `SOLUSDT`, `BNBUSDT`, and `XRPUSDT`.
- [PM1 2024 empirical pilot](../docs/data/pm1-empirical-pilot.md). Historical point-in-time diagnostic run pinned to commit `f512be6d` and local run artifact `runs/pm1-pilot-2024/summary.json`.
- [PM1 2023-2025 Dev evaluation](../docs/data/pm1-dev-2023-2025-evaluation.md). Unfrozen Dev diagnostic over 884 scored days. Holdout (`2025-10-01` to present) remains locked.

## External research and independent review

- [Quant knowledge hub](knowledge/README.md). Source-by-source notes, event-driven research, access and coverage limits, and handoff questions for the existing developer. This hub is research input only and does not alter frozen experiments or grant trading authorization.

## 2026-12-19 Multi-Asset Forward Paper & Research Campaign

Frozen research archive for the three parallel unseen forward paper engines (`2026-12-21` onward), the closed 2-year Holdout verdict (`2025-01-01..2026-12-17`), and reusable Go/shell verification tooling (Go stdlib-only, zero comments). Live forward runtime caches and ledgers remain under `/data/` (gitignored).

- **Go engines (`research/engines/`)**:
  - `inst_rp_cta_forward`: Layer 1 institutional 7-book RP+CTA+Risk-Lens forward paper engine.
  - `f1_pension_rebal_forward`: Layer 2 `F1_PENSION_MONTH_END_REBAL` month-end/quarter-end overlay engine.
  - `lft_qv_qm_forward`: Track L `2-A` US Large-Cap `50/50 QV + QM + FIP + Smart Quarterly` forward paper engine (with `LocalCSVPriceProvider` ready for Track L `2-B`).
  - `mft_mech_flow`: Falsified 6-flow mechanical institutional calendar MFT research engine (`F1` sole survivor).
  - `quant_forward_kit`: Shared `forwardledger` and `pitguard` packages with planted-failure `-race` tests for future engines.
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
- **Validators (`research/tools/`)**: `verify-forward-freeze.sh`, `verify-sidecar-grants.sh`.
