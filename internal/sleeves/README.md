# sleeves

## Overview

`internal/sleeves` groups the frozen 2026-12-19 multi-asset forward-paper strategy sleeves and their shared 4-axis causal market regime detector. Unlike the integer fixed-point Korean disclosure execution path, `internal/sleeves` is explicitly authorized under `FloatAllowed` in `spec/arch/ArchitecturePolicy.tla` to perform `float64` econometric optimization, covariance shrinkage, Markov-switching filtering, and cross-sectional factor ranking while enforcing causal Point-in-Time (`PIT`) alignment, `2025-01-01` development holdout fences, source SHA-256 provenance hashing, and idempotent `AsOfDate`-keyed JSONL forward ledgers.

## Subdirectories & Boundaries

- **f1pension**: [`./f1pension/README.md`](./f1pension/README.md) — Contrarian NYSE month-end pension rebalancing sleeve (`F1_PENSION_MONTH_END_REBAL`) trading a dollar-neutral 4-ETF equity basket (`SPY`, `QQQ`, `IWM`, `MDY`) against a 2-ETF Treasury bond basket (`TLT`, `IEF`) across 4/10/20 bps forward-paper books.
- **instrpcta**: [`./instrpcta/README.md`](./instrpcta/README.md) — Institutional 3-sleeve multi-asset allocator (`INST_RP_CTA`) combining Equal Risk Contribution (`RP_ERC`), symmetric trend-following (`CTA_SYM_TREND`), and 12-1M sector momentum (`QM_12_1M_SECTOR`) with ex-ante vol targeting, [`./regimedetector/README.md`](./regimedetector/README.md) + structural-break (`SMT`) risk-lens scaling, and dual-book Stop-and-Restart (`SAR`) drawdown throttling.
- **lftqvqm**: [`./lftqvqm/README.md`](./lftqvqm/README.md) — Smart-quarterly S&P 500 equity sleeve (`LFT_QV_QM_SMART_QUARTERLY`) combining 25 SEC EDGAR XBRL Point-in-Time Quality-Value (`QV25`) holdings and 25 Frog-in-the-Pan Quality-Momentum (`QM25`) holdings weighted by capped inverse 60-day idiosyncratic volatility, with fast daily mark-to-market updates.
- **regimedetector**: [`./regimedetector/README.md`](./regimedetector/README.md) — Causal 4-axis regime classifier (Hamilton Markov-switching Volatility, Kaufman ER Trend, `SPY`/`TLT` & `SPY`/`BTC-USD` Correlation, and Binance USD-M Crypto Carry), `2025-01-01` holdout fence enforcer, and 6-sleeve risk weight recommender consumed by `instrpcta`.

## Invariants

- **Architecture & Effect Isolation**: Under `spec/arch/ArchitecturePolicy.tla`, `internal/sleeves` is permitted `float64` arithmetic (`FloatAllowed`) and `"fs_write"` / `"net"` effects (`AllowedEffects`), while `"env"` and `"process"` (`os/exec`) effects are forbidden across all child packages; internally, `instrpcta` depends on `regimedetector`, while `f1pension`, `lftqvqm`, and `regimedetector` have zero sibling dependencies.
- **Causal Prefix & Point-in-Time Gates**: All sleeves align prices, yields, funding rates, and SEC XBRL filings causally (`Date <= asOfDate`, `Filed <= asOfDate`, `TimeMS <= endOfDayUTCMS`) with zero backward fill before asset inception and strict `T+1` close-to-next-open execution queues in daily rebalancing simulations (`[f1pension/engine.go:stepBookBar]`, `[instrpcta/engine.go:twoSlotFillQueue]` in `RunBacktest`, `[lftqvqm/sec_pit.go:selectPITFacts]`, `[regimedetector/detector.go:ComputeRegimes]`; `instrpcta` forward-live snapshots mark weights close-to-close via `advanceForwardSARState`).
- **Sealed `2025-01-01` Development Holdout Fence**: Development cache builders and auditors reject any bar or funding row on or after `2025-01-01T00:00:00Z` with `ErrHoldoutDateViolation` and exclude live futures basis from historical dev backtests (`[regimedetector/fence.go:ValidateDevDate]`, `[instrpcta/data.go:AuditDevCacheStrict]`).
- **Idempotent Forward-Paper Ledgers & Source Provenance**: Forward-live runners (`f1pension`, `instrpcta`, `lftqvqm`) record deterministic SHA-256 hashes over `*.go` module sources, track floating-point accounting drift via `MaxConserveErr` (`f1pension` and `lftqvqm` forward rows, plus `instrpcta` backtest `StrategyMetrics`), deduplicate `<outDir>/forward_ledger.jsonl` appends strictly by `AsOfDate`, and refuse with `ErrForwardLedgerOrder` any new `AsOfDate` that is not a valid `YYYY-MM-DD` date strictly after every existing row (no backfill; weekend dates such as the Saturday Day-0 remain allowed) before any network fetch (`[f1pension/engine.go:AppendForwardLedgerIdempotent]`, `[instrpcta/engine.go:AppendForwardLedgerIdempotent]`, `[lftqvqm/engine.go:AppendForwardLedgerIdempotent]`, `checkAsOfAfterLedger` in each).

## Side Effects

- **Outbound HTTP (`net/http`)**: Read-only `GET` requests to Yahoo Finance v8 chart endpoints (`f1pension`, `instrpcta`, `lftqvqm`, `regimedetector`), Binance USD-M `fapi/v1/fundingRate` and `fapi/v1/premiumIndex` (`regimedetector`, `instrpcta`), BIS `WS_CBPOL` daily US policy rates (`instrpcta`), SEC EDGAR XBRL `companyfacts` (`lftqvqm`), and S&P 500 constituent CSVs (`lftqvqm`).
- **Filesystem Cache & Forward-Ledger Persistence (`os`)**: Reads and writes local CSV/JSON market and SEC caches (`live_cache/`, `sec_cache/`, `manifest.json`), dev verification reports (`dev_verification_2015_2024.json`, `dev_summary.csv`), append-only forward ledgers (`forward_ledger.jsonl`), and dated allocation snapshots (`latest_allocation_<YYYY_MM_DD>.json`). Ledgers and snapshots are written through `forward.WriteFileAtomic` (temp file, fsync, rename, directory fsync) with mode `0o600`; an append rewrites the prior ledger bytes unchanged plus one new line and refuses a ledger whose last line lacks a trailing newline; a snapshot that exists but is not valid JSON is rebuilt from its ledger row.

## Verification

- Run: `go test -race ./internal/sleeves/...`
