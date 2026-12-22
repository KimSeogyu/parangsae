# parangsae Blueprint

## System Overview

`parangsae` is a Go 1.27 stdlib-only research and execution modular monolith designed to refute false trading edges before capital is risked across bitemporal `backtest` simulation and flag-gated `paper`/`live` broker connectivity. It combines `10^8` integer fixed-point accounting, a sealed `timeline.Causal[T]` lookahead barrier, a four-proposition adversarial refutation court (`PROVEN_VALID` | `DEV_PASS` | `UNCOUNTED_PASS` | `REFUTED`), Korean exchange-executable disclosure pipelines (OpenDART + KIS OpenAPI + Naver `fchart`), and the frozen 2026-12-19 US/global forward-paper sleeves.

## Subdirectories & System Boundaries

- `cmd`: [./cmd/README.md](./cmd/README.md) - Single `parangsae` CLI binary entrypoint ([./cmd/parangsae/README.md](./cmd/parangsae/README.md)) routing `collect`, `court`, `forward`, and `live` subcommands.
- `internal`: [./internal/README.md](./internal/README.md) - Core private packages spanning `fixed`, `timeline`, `instrument`, `pit`, `event`, `ledger`, `execution`, `engine`, `court`, `eval`, `forward`, `secrets`, `ingest`, `broker`, `sleeves`, and `archcheck`.
- `scripts`: [./scripts/README.md](./scripts/README.md) - Single-source-of-truth verification harness (`./scripts/verify.sh`) executing `gofmt`, `go vet`, isolated `go build`, `-race` unit tests, fixed-point fuzzing, and pinned TLC model checking.
- `spec`: `spec/arch/ArchitecturePolicy.tla` (`ArchitecturePolicy.cfg`) - Formal TLA+ module dependency DAG, `FloatAllowed`, `AllowedEffects`, and `AllowedCapabilityCallers` policy checked by TLC and parsed statically by `internal/archcheck`.
- `specs`: [./specs/README.md](./specs/README.md) - Formal TLA+ specifications and model-checking harnesses ([./specs/tla/README.md](./specs/tla/README.md)) for `ManifestWrite`, `OrderLifecycle`, and `SignalAggregation`.
- `research`: [./research/README.md](./research/README.md) - Frozen preregistrations, protocol amendments, external research notes, and 2026-12-19 forward-paper campaign ledgers.

## CLI

Single binary built from `cmd/parangsae` ([./cmd/parangsae/README.md](./cmd/parangsae/README.md)) with four subcommands:

- `parangsae collect`: Collect OpenDART disclosure lists and document ZIPs (linking `Supersedes` amendment chains), OpenDART corporate actions, KIS paginated dual `Raw+Adj` OHLCV, archival KRX raw CSVs (`--krx-raw-dir`), and Naver `fchart` bars into a survivorship-free canonical `.jsonl` bitemporal fact stream with Holdout date and survivorship gates, plus `--check-creds` safe diagnostics.
- `parangsae court`: Run the 4-proposition adversarial court on a preregistered built-in strategy (`tender`, `rights`, `etf_cta`, `etf_risk_parity`, `regime_switch`, `residual_mom`, `buyback_cliff`, `dividend_carry`, `cb_refix`, and the monthly ETF family `etf_equal_weight`, `etf_risk_parity_v2`, `etf_tsmom_12_1`, `etf_trend_10m`, `etf_relative_strength`, `etf_sector_mom_12_1`, `etf_sector_lowvol`, `etf_sector_reversal_1m`; `flow_smart_money`, `nxt_post_disclosure`, and `long_short_pair` are on hold and excluded from the strategy count) over canonical `.jsonl` dev and single-shot sealed holdout fact streams, count every run in the repository's one hash-chained log, `research/prereg/trials.jsonl` (a `--prereg` outside `research/prereg` exits `2`, so copying a prereg cannot restart `M` or reopen the single-shot holdout), or, for reproduction and benchmarks only, in a `--scratch-trial-log` that never counts, never unlocks the holdout and never supports live, exit `0` on `PROVEN_VALID`, `3` on `DEV_PASS` (a counted dev-only run that passed P1-P3 and `DSR >= 0.95` with the holdout sealed), `4` on `UNCOUNTED_PASS` (the same gates passed in a scratch run), and `1` on `REFUTED`, cap fills at 10% of bar volume by default (`--max-participation-bps=1000`), optionally write a dev-run report with daily equity, realized risk and the DSR at a preregistered family trial count (`--dev-report-out`, `--family-trials`), and emit a verdict receipt whose `provenance` block binds it to the raw stream SHA-256, the parsed-stream digest, the court code version, the full run config, and the anchored trial-log row.
- `parangsae live`: Flag-gated KIS startup broker reconciliation against persisted integer-tick ledger state (`--ledger-state`, one-time `--bootstrap-from-broker`), verified `PROVEN_VALID` court receipt enforcement (`--proven-receipt`), KRX-session-gated `GuardedExecutor` order dispatch (`--mode=paper|live`) for the OpenDART disclosure strategies (`tender`, `rights`) and, through the universal live adapter, the bar strategies `etf_cta`, `etf_risk_parity`, `residual_mom` and the monthly ETF family (`--universe`); the on-hold strategies are refused.
- `parangsae forward`: Daily runner for the three frozen 2026-12-19 US forward-paper sleeves (`f1`, `inst_rp_cta`, `lft_qv_qm`).

## Global Invariants

- **Stdlib-Only & Zero Go Comments**: `go.mod` (`module parangsae`, `go 1.27`) carries zero external dependencies and forbids `os/exec` (`~(\E m \in Modules : <<m, "process">> \in AllowedEffects)` in `spec/arch/ArchitecturePolicy.tla`); all `.go` files carry zero comments except `//go:` directives (`[internal/archcheck/check.go:checkComments]`).
- **Integer Fixed-Point Money Path**: Every registered production module forbids `unsafe` (`[internal/archcheck/check.go:checkProdBoundaries]`), and every module outside `FloatAllowed` (`internal/court`, `internal/eval`, `internal/sleeves`) forbids `float32`/`float64`/`complex*` (`[internal/archcheck/check.go:checkTypes]`), representing prices, quantities, cash, and notionals as checked `10^8` integer ticks (`[internal/fixed/fixed.go:Scale]`).
- **0-Tick Balance-Sheet Conservation**: Every simulation step verifies exact `math/big.Int` double-entry conservation (`[internal/ledger/ledger.go:Ledger.VerifyConservation]`) and rolls back atomically on fill or corporate-action errors.
- **Bitemporal Lookahead & Holdout Sealing**: Facts are gated by unexported `timeline.Causal[T]` (`[internal/timeline/timeline.go:Causal]`, `causal_sealed` AST and `go/types` rule) and development runs physically filter observations before `HoldoutStart` unless an unconsumed `*engine.HoldoutUnlockToken` is supplied (`[internal/engine/engine.go:Run]`).
- **Least-Privilege Effects & Live Safety Gate**: `internal/secrets` is the sole module in the repository granted the `env` effect (`spec/arch/ArchitecturePolicy.tla`); `internal/broker` owns `live_order_submit`; `execution.ModeLive` requires `--confirm-live`, positive `--max-order-krw` and `--max-daily-loss-krw`, a strategy-matched `PROVEN_VALID` court receipt with a complete `provenance` block verified by `court.VerifyProvenReceipt` against its anchored row in the canonical `research/prereg/trials.jsonl` passed as `--trial-log`, any other log being refused (unless `--allow-unverified` is explicitly set; `DEV_PASS` and scratch receipts are rejected) (`[internal/court/receipt_verify.go:VerifyProvenReceipt]`, `[internal/execution/execution.go:LiveSafetyFlags.Validate]`), startup broker reconciliation against persisted local ledger state (`[internal/execution/execution.go:GuardedExecutor.Reconcile]`, `[cmd/parangsae/live.go:runLive]`), operator-acknowledged halt resets (`[internal/execution/execution.go:GuardedExecutor.OperatorReset]`), and fsynced pre-submit 117-cell `OrderLifecycle.tla` WAL persistence on `Dispatch` (`[internal/execution/execution.go:GuardedExecutor.Dispatch]`).

## Global Side Effects

- **Environment & Credentials**: Process environment reads (`os.Getenv`, `os.UserHomeDir`), `0600`-enforced local `.env` reads (`PARANGSAE_SECRETS_FILE`, `~/.config/parangsae/secrets.env`), and default cache directory resolution (`PARANGSAE_CACHE_DIR`, `~/.cache/parangsae`) are strictly isolated to `internal/secrets`.
- **External Network I/O**: Outbound HTTP/HTTPS calls to OpenDART (`opendart.fss.or.kr`), KIS OpenAPI (`openapi.koreainvestment.com:9443`, `openapivts.koreainvestment.com:29443`), Naver Finance `fchart` (`fchart.stock.naver.com`), and public US/global sleeve feeds (Yahoo Finance, SEC EDGAR, BIS, Binance public funding, GitHub S&P 500 CSV).
- **Local Filesystem Persistence**: Atomic temp-file + `fsync` + `os.Rename` writes (`internal/forward.WriteFileAtomic`) for Korean market/ZIP caches, OAuth2 token cache (`~/.cache/parangsae/`), court verdict receipts, and persisted live ledger snapshots (`--ledger-state`); fsynced `O_APPEND` JSONL writes for order WALs (`execution.WAL.Append`) and `prev_sha256` hash-chained trial logs (`forward.RecordTrial`, which refuses broken or legacy unchained logs); and local CSV/JSON caches plus idempotent `forward_ledger.jsonl` / dated allocation snapshots under gitignored `./data/` for the frozen forward sleeves.

## System Verification

- Run: `./scripts/verify.sh` (executes `gofmt`, `go vet ./...`, isolated `go build ./cmd/...`, `go test -count=1 -race ./...`, and single-worker TLC model checks on `ArchitecturePolicy.tla`, `ManifestWrite.tla`, and `OrderLifecycle.tla`).

## Historical Archives

- `rust-archive` git tag: Previous Rust workspace.
- `python-legacy` git tag: Original Python prototype.
