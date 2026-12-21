# cmd/parangsae

## Overview

Single CLI binary entrypoint (`package main`) for the `parangsae` modular monolith. Dispatches four operational subcommands: market/disclosure ingestion and credential diagnostics (`collect`), 4-proposition adversarial strategy refutation (`court`), frozen forward-paper sleeve execution (`forward`), and flag-gated KIS broker reconciliation with intraday OpenDART disclosure polling (`live`).

## Interface

- `parangsae <collect|court|forward|live> [flags]` — Top-level CLI router exiting with `0` on success or help (`-h`, `--help`, `help`), `1` on runtime error or `REFUTED` verdict, and `2` on missing/unknown subcommands or invalid flags (`[main.go:main]`, `[main.go:run]`, `[main.go:printUsage]`).
- `parangsae collect` (`[collect.go:runCollect]`):
  - `--from` (`string`, default `"20150101"`): Start date in `YYYYMMDD` (`[collect.go:--from]`).
  - `--to` (`string`, default `"20241231"`): End date in `YYYYMMDD` (`[collect.go:--to]`).
  - `--detail-ty` (`string`, default `"D004"`): OpenDART detail type (`D004` tender, `B001` rights) (`[collect.go:--detail-ty]`).
  - `--symbols` (`string`, default `""`): Comma-separated 6-digit KRX symbols for OHLCV price collection (`[collect.go:--symbols]`).
  - `--out-dir` (`string`, default `"./data/kr_events"`): Output cache directory (`[collect.go:--out-dir]`).
  - `--kis` (`bool`, default `false`): Fetch dual Raw+Adj daily OHLCV via KIS OpenAPI (`ModePaper`, `MarketKRXKOSPI`) (`[collect.go:--kis]`).
  - `--fchart` (`bool`, default `false`): Fetch 4,000 delisted-inclusive adjusted daily OHLCV bars ending at `--to` via Naver `fchart` (`[collect.go:--fchart]`).
  - `--allow-holdout` (`bool`, default `false`): Permit `--to` dates after `2024-12-31` (`[collect.go:--allow-holdout]`).
  - `--check-creds` (`bool`, default `false`): Print non-secret `credReport` JSON (`searched_files`, `loaded_files`, `permission_warnings`, `opendart`, `kis_paper`, `kis_live`) to stdout and exit `0` (`[collect.go:--check-creds]`, `[collect.go:credReport]`, `[collect.go:buildCredReport]`).
- `parangsae court` (`[court.go:runCourt]`):
  - `--strategy` (`string`, default `"tender"`): Built-in `engine.Strategy` selector (`tender` -> `tenderExchangeStrat` / `"kr_tender_exchange_v1"` with `minDiscountBps: 100`; `rights` -> `rightsExchangeStrat` / `"kr_rights_exrights_v1"`) (`[court.go:--strategy]`, `[court.go:tenderExchangeStrat]`, `[court.go:rightsExchangeStrat]`).
  - `--hypothesis` (`string`, required): Unique hypothesis identifier (`[court.go:--hypothesis]`).
  - `--prereg` (`string`, required): Path to frozen preregistration markdown (`[court.go:--prereg]`).
  - `--stream` (`string`, required): Path to dev bitemporal fact stream JSON (`streamInputRow` array with `kind` in `"bar"`, `"tender"`, `"rights"` and optional `market` in `"KOSPI"`/`"KOSDAQ"`/`"US"`) (`[court.go:--stream]`, `[court.go:streamInputRow]`, `[court.go:loadStreamJSON]`).
  - `--holdout-stream` (`string`, default `""`): Sealed holdout stream JSON; required when `--unlock-holdout` is set (`[court.go:--holdout-stream]`).
  - `--unlock-holdout` (`bool`, default `false`): Single-shot holdout unlock gate delegated to `court.Judge` (`[court.go:--unlock-holdout]`).
  - `--trial-log` (`string`, default `"./data/trials.jsonl"`): Append-only trial counter JSONL log passed to `court.Judge` (`[court.go:--trial-log]`).
  - `--receipt-out` (`string`, default `""`): Optional output path for verdict JSON receipt serialized via `court.MarshalVerdictJSON` (`[court.go:--receipt-out]`).
  - `--initial-krw` (`int64`, default `100000000`): Initial cash in KRW (`[court.go:--initial-krw]`).
  - `--idle-rate-bps` (`int64`, default `300`): Risk-free idle cash parking rate in basis points (`[court.go:--idle-rate-bps]`).
- `parangsae forward` (`[forward.go:runForward]`):
  - `--sleeve` (`string`, default `"all"`): Frozen forward-paper sleeve selector (`f1`, `inst_rp_cta`, `lft_qv_qm`, or `all`) (`[forward.go:--sleeve]`).
  - `--data-root` (`string`, default `"./data"`): Root directory containing frozen forward ledgers (`[forward.go:--data-root]`).
  - `--repo-root` (`string`, default `"."`): Repository root used to hash `internal/sleeves/<pkg>` (`[forward.go:--repo-root]`).
  - `--as-of` (`string`, default current UTC `YYYY-MM-DD`): Evaluation date (`[forward.go:--as-of]`).
  - `--force-rebalance` (`bool`, default `false`): Force rebalance on `lft_qv_qm` (`[forward.go:--force-rebalance]`).
- `parangsae live` (`[live.go:runLive]`):
  - `--mode` (`string`, default `"paper"`): Execution mode (`paper` or `live`) (`[live.go:--mode]`).
  - `--confirm-live` (`bool`, default `false`): Explicit live mode acknowledgement (`[live.go:--confirm-live]`).
  - `--max-order-krw` (`int64`, default `0`): Hard per-order notional cap in KRW (`[live.go:--max-order-krw]`).
  - `--max-daily-loss-krw` (`int64`, default `0`): Hard daily loss kill-switch in KRW (`[live.go:--max-daily-loss-krw]`).
  - `--proven-receipt` (`string`, default `""`): Path to `PROVEN_VALID` court receipt file hashed into `ProvenReceiptSHA256` (`[live.go:--proven-receipt]`).
  - `--allow-unverified` (`bool`, default `false`): Explicit override for verified receipt requirement (`[live.go:--allow-unverified]`).
  - `--wal` (`string`, default `"./data/live/orders.wal.jsonl"`): Idempotent order write-ahead log path (`[live.go:--wal]`).
  - `--detail-ty` (`string`, default `"D004"`): OpenDART detail type polled intraday (`[live.go:--detail-ty]`).
  - `--poll-interval` (`duration`, default `30s`): Intraday disclosure poll interval (`[live.go:--poll-interval]`).
  - `--once` (`bool`, default `false`): Run startup reconciliation plus a single intraday poll cycle and exit (`[live.go:--once]`).

## Invariants

- Money-path code in `cmd/parangsae` uses integer/fixed-point constructors (`fixed.PriceFromInt`, `fixed.QtyFromInt`, `fixed.CashFromInt`, `fixed.NotionalFromInt`, `fixed.NewBps`, `fixed.MulDivCeil`) with zero floating-point expressions, zero comments, and zero `holdout_read` capability references (`[court.go:sizeFiveSlotEntry]`, `[court.go:loadStreamJSON]`, `[court.go:runCourt]`, `[live.go:runLive]`).
- `collect` blocks `--to` dates after `2024-12-31` with exit code `2` unless `--allow-holdout` is explicitly set (`[collect.go:--allow-holdout]`, `[collect.go:runCollect]`).
- `collect --check-creds` short-circuits before date parsing or network I/O and reports presence metadata without printing raw secret values (`[collect.go:--check-creds]`, `[collect.go:buildCredReport]`).
- `collect` fetches OpenDART disclosure lists only when `--detail-ty != ""` and `--symbols == ""`; passing `--symbols` restricts execution to `--kis` and/or `--fchart` symbol bar collection under a 5-minute `context.WithTimeout` (`[collect.go:runCollect]`).
- `court` requires non-empty `--hypothesis`, `--prereg`, and `--stream` plus non-empty `--holdout-stream` whenever `--unlock-holdout` is true (exit `2`), delegates single-owner trial recording (`TrialLogPath`) and internal holdout session unlocking (`UnlockHoldout`) to `court.Judge` (`ModeBacktest`, `FillDelayBars: 1`, `HoldoutStart: 2025-01-01`), validates finiteness of `--receipt-out` via `court.MarshalVerdictJSON` (exit `1` on error), and exits `0` iff `verdict.Status == court.StatusProvenValid` (`[court.go:runCourt]`).
- `tenderExchangeStrat` and `rightsExchangeStrat` iterate sorted `ctx.HeldSymbols()` for deterministic exits, prune `targetExit`/`pendingRcept` only when `ctx.PositionQty(sym).IsZero() && !ctx.HasPendingOrder(sym)` (so rejected buys never blacklist a symbol, rejected sells retry on the next bar without zombie positions, and `filledRcepts` marks disclosures only after a fill lands), size 20% slots from remaining intra-step settled cash with `100 bps` fee+slippage headroom (`sizeFiveSlotEntry`), and propagate `bar.Market` (`resolveBarMarket`) from `ctx.LatestBar` (`[court.go:tenderExchangeStrat.OnDecision]`, `[court.go:rightsExchangeStrat.OnDecision]`).
- `live` defaults to `paper`, rejects any `--mode` outside `paper|live` (exit `2`), fail-closes `--mode=live` via `execution.LiveSafetyFlags.Validate()` (`execution.ErrLiveDisabled`, exit `2`) before credential or network access, validates `execution.NewGuardedExecutor(...)` in `paper` mode, and requires startup 0-tick broker reconciliation (`guard.Reconcile(localLed, 0)`) against `brokerClient.FetchAccountState()` before polling (`[live.go:runLive]`).
- `live` intraday polling (`pollOnce`) is observe-only (deduplicating today's KST page-1 OpenDART `RceptNo` entries in memory and querying `FetchCurrentPrice`), looping via `time.NewTicker(*pollInterval)` when `--once` is `false` (which panics at ticker creation if `--poll-interval <= 0`) (`[live.go:runLive]`).

## Side Effects

- Reads `os.Args`, registers `SIGINT`/`SIGTERM` handlers (`signal.NotifyContext`), and terminates with `os.Exit` (`[main.go:main]`, `[live.go:runLive]`).
- Writes JSON `log/slog` records to `os.Stderr` (`collect`, `court`, `forward`) or `os.Stdout` (`live`), usage/flag diagnostics to `os.Stderr`, and command outputs (`credReport`, `court.FormatVerdict`, forward sleeve JSON) to `os.Stdout` (`[main.go:printUsage]`, `[collect.go:runCollect]`, `[court.go:runCourt]`, `[forward.go:runForward]`, `[live.go:runLive]`).
- Loads environment/file credentials via `secrets.Load()`, `opendart.LoadKey()`, and `kis.LoadConfigFromEnv(...)` (`[collect.go:runCollect]`, `[live.go:runLive]`).
- Performs outbound HTTP requests to OpenDART (`FetchListRange`, `FetchListPage`), KIS OpenAPI (`FetchDailyDualOHLCV`, `FetchAccountState`, `FetchCurrentPrice`), Naver `fchart` (`FetchDailyAdjusted`), and—via `forward` sleeve runners (`{f1pension,instrpcta,lftqvqm}.RunForwardLive`)—Yahoo Finance, BIS policy rates, Binance public `fapi`, SEC EDGAR XBRL, and GitHub S&P 500 constituent CSVs (`[collect.go:runCollect]`, `[forward.go:runForward]`, `[live.go:runLive]`).
- Reads `--prereg`, `--stream`, `--holdout-stream`, `--proven-receipt`, and `<repo-root>/internal/sleeves/{f1pension,instrpcta,lftqvqm}/*.go` (for source provenance hashes); atomically writes `0o600` JSON artifacts (`dart_*.json`, `kis_dual/<sym>.json`, `fchart/<sym>.json`, `--receipt-out`) via `forward.WriteFileAtomic`; delegates single-owner `--trial-log` appends to `court.Judge` (`forward.RecordTrial`); creates WAL parent directories and replays existing order WAL files via `execution.OpenWAL`; and updates forward sleeve caches/ledgers under `<data-root>/{f1_pension_rebal_forward,inst_rp_cta_forward,lft_qv_qm_forward}` (`[collect.go:runCollect]`, `[court.go:runCourt]`, `[forward.go:runForward]`, `[live.go:runLive]`).

## Verification

- Run: `go test -race ./cmd/parangsae/...`
