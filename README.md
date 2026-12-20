# parangsae

`parangsae` is a Go 1.27 stdlib-only research and live-execution engine designed to refute false trading edges before capital is risked and run the exact same kernel across `backtest`, `paper`, and `live` modes.

## Architecture

- **`internal/fixed`**: `10^8` integer fixed-point types (`Price`, `Qty`, `Cash`, `Notional`, `Bps`) with `math/bits` 128-bit checked arithmetic and `math/big.Rat` oracle verification.
- **`internal/timeline`**: Bitemporal `Fact(EventTs, AvailableTs, Seq)` stream and sealed `Causal[T]` gate.
- **`internal/instrument`**: KRX tick grid (pre/post 2023-01-25), price limits (15%/30%), historical sell tax schedules, trading calendars (`T+2` KRX / `T+1` NYSE), and explicit cost validation.
- **`internal/pit`**: OpenDART amendment chain resolution (`Supersedes`), KRX bar hygiene (halts, limit-up lock, unverified raw price, tick-grid distortion), and SEC EDGAR PIT + post-filing split adjustment.
- **`internal/event/{tender,rights}`**: Pure fixed-point parsers for Korean tender offers (`공개매수신고서`) and rights offerings (`유상증자결정`), plus plugin interface for future buyback and administrative-issue families.
- **`internal/ledger`**: Single-owner fixed-point portfolio ledger with FIFO/AvgCost tax lots, reverse-split cash-in-lieu, `T+2` pending settlement, idle-cash risk-free interest parking, and `0`-tick conservation verification.
- **`internal/execution`**: `ExecutionPort`, `OrderLifecycle` FSM, fsync WAL idempotency, startup broker reconciliation, daily-loss kill-switch, Sim-vs-Live residual tracking, and flag-gated `LiveSafetyFlags`.
- **`internal/engine`**: Unified bitemporal event-timeline kernel with physical Holdout seal (`HoldoutUnlockToken`).
- **`internal/court`**: Four-proposition adversarial edge courtroom (`PROVEN_VALID` vs `REFUTED` with concrete counterexamples).
- **`internal/eval` & `internal/forward`**: Appendix statistics (Sharpe, MDD, HHI, PSR/DSR, BH-FDR), idempotent append-only forward ledger, atomic writes, trial counter (`M`), and SHA-256 freeze manifest.
- **`internal/secrets`**: Single-owner credential loader (`env` + `~/.config/parangsae/secrets.env` / `PARANGSAE_SECRETS_FILE`) with `0600` permission warnings and non-secret presence diagnostics (`--check-creds`).
- **`internal/broker/kis`**: Korea Investment & Securities (KIS OpenAPI) adapter supporting dual `Raw+Adj` daily OHLCV, intraday quotes, balance reconciliation, and paper/live cash stock orders.
- **`internal/ingest/{opendart,fchart}`**: Pure-Go OpenDART client (with built-in 17,048-entry CP949 table, zero `iconv` subprocess) and delisted-inclusive Naver `fchart` cross-check client.
- **`internal/sleeves/{f1pension,instrpcta,lftqvqm,regimedetector}`**: Integrated 2026-12-19 frozen US/global forward-paper runners.
- **`internal/archcheck`**: Derived `go/ast` + `go/types` architecture policy and zero-comment fitness checker driven directly by `spec/arch/ArchitecturePolicy.tla`.

## CLI

Single binary built from `cmd/parangsae` with four subcommands:

- `parangsae collect`: Collect OpenDART lists (90-day chunked), KIS dual `Raw+Adj` OHLCV, and Naver `fchart` cross-check bars with Holdout date fence, plus `--check-creds` safe diagnostics.
- `parangsae court`: Run the 4-proposition adversarial court on a preregistered strategy (`tender` / `rights`) and emit a verdict receipt.
- `parangsae live`: Intraday event-driven Korean exchange execution daemon (`--mode=paper|live` with mandatory safety flags and startup reconciliation).
- `parangsae forward`: Daily runner for the three frozen 2026-12-19 US forward-paper sleeves (`f1`, `inst_rp_cta`, `lft_qv_qm`).

## Historical Archives

- `rust-archive` git tag: Previous Rust workspace.
- `python-legacy` git tag: Original Python prototype.
