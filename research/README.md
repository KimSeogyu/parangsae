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
