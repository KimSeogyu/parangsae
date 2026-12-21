# cmd/parangsae

## Overview

Single CLI binary entrypoint (`package main`) for the `parangsae` modular monolith. Dispatches four operational subcommands—market/disclosure ingestion, survivorship-free KRX timeline reconciliation, and credential diagnostics (`collect`), 4-proposition adversarial strategy refutation (`court`), frozen forward-paper sleeve execution (`forward`), and flag-gated KIS broker reconciliation with intraday OpenDART disclosure polling (`live`)—backed by a canonical lossless `.jsonl` bitemporal fact stream codec (`stream.go`) and a 3-tier KRX bar/corporate-action reconciler (`reconcile.go`).

## Interface

- `parangsae <collect|court|forward|live> [flags]` — Top-level CLI router exiting with `0` on success or help (`-h`, `--help`, `help`), `1` on runtime error or `REFUTED` verdict, and `2` on missing/unknown subcommands or invalid flags (`[main.go:main]`, `[main.go:run]`, `[main.go:printUsage]`).
- Canonical JSONL Stream Codec (`[stream.go]`):
  - `StreamRecord`, `StreamBar`, `StreamDisclosure`, `StreamCorpAction`: Lossless JSONL schema supporting `Kind` in `"bar" | "disclosure" | "corp_action"`, `Market` in `"KRX_KOSPI" | "KRX_KOSDAQ" | "US"`, and `CorpAction.ActionKind` in `"SPLIT" | "CASH_DIVIDEND" | "RIGHTS_ENTITLEMENT" | "RIGHTS_EXERCISE" | "DELIST"`.
  - `FormatMarket(instrument.Market) (string, error)` / `ParseMarket(string) (instrument.Market, error)`: Strict canonical market formatting and parsing (`[stream.go:FormatMarket]`, `[stream.go:ParseMarket]`).
  - `WriteStreamJSONL(path string, records []StreamRecord) error`: Populates canonical bitemporal timestamps when omitted, sorts deterministically by `(AvailableTs, EventTs, KindRank[corp_action=1, bar=2, disclosure=3], Symbol, RceptNo)`, validates every record, and writes atomically via `forward.WriteFileAtomic(..., 0o600)` (`[stream.go:WriteStreamJSONL]`).
  - `DecodeStreamJSONL(r io.Reader) (*timeline.Stream, string, error)` / `LoadStreamJSONL(path string) (*timeline.Stream, string, error)`: Streams `.jsonl` lines with a 16 MiB `bufio.Scanner` buffer over `io.TeeReader` (computing exact raw SHA-256), `json.NewDecoder` with `DisallowUnknownFields()`, and strict `line N: ...` validation (`[stream.go:DecodeStreamJSONL]`, `[stream.go:LoadStreamJSONL]`).
- Survivorship-Free KRX Timeline Reconciler (`[reconcile.go]`):
  - `ErrSurvivorshipGap`: Sentinel returned when an event symbol has 0 verified raw bars covering its filing date (`[reconcile.go:ErrSurvivorshipGap]`).
  - `DelistInfo`: Terminal delisting descriptor (`IsDelisted`, `DelistDate`, `CashPerShare`) (`[reconcile.go:DelistInfo]`).
  - `LoadKRXRawCSV(path, symbol string, market instrument.Market, fromDate, toDate timeline.Date) ([]pit.MarketBar, error)`: Parses archival KRX daily OHLCV CSV files (UTF-8/BOM or CP949, Korean `일자,시가,고가,저가,종가,거래량` or English `date,open,high,low,close,volume`), validates OHLC bounds, and sets `VerifiedRaw: true` iff all 4 non-halted OHLC prices lie on `instrument.IsOnKRXTickGrid` (`[reconcile.go:LoadKRXRawCSV]`).
  - `ReconcileSymbolTimeline(...) ([]pit.MarketBar, []StreamRecord, error)`: Reconciles symbol bars across Tier 1 (KIS Dual `Raw+Adj`), Tier 2 (`--krx-raw-dir/<symbol>.csv`), and Tier 3 (`fchart` + OpenDART reverse split reconstruction via `fixed.MulDivTrunc`), pairs OpenDART corporate actions (`SPLIT`, `RIGHTS_ENTITLEMENT`), and emits terminal `DELIST` actions (`[reconcile.go:ReconcileSymbolTimeline]`).
- `parangsae collect` (`[collect.go:runCollect]`):
  - `--from` (`string`, default `"20150101"`): Start date in `YYYYMMDD` or `YYYY-MM-DD` (`[collect.go:--from]`).
  - `--to` (`string`, default `"20241231"`): End date in `YYYYMMDD` or `YYYY-MM-DD` (`[collect.go:--to]`).
  - `--detail-ty` (`string`, default `"D004"`): Comma-separated OpenDART detail types (e.g. `"D004"`, `"B001"`, `"D004,B001"`) (`[collect.go:--detail-ty]`).
  - `--symbols` (`string`, default `""`): Optional comma-separated 6-char KRX symbols with optional `:KRX_KOSPI` / `:KRX_KOSDAQ` market suffix (`[collect.go:--symbols]`).
  - `--out-dir` (`string`, default `"./data/kr_events"`): Output cache directory (`[collect.go:--out-dir]`).
  - `--kis` (`bool`, default `false`): Fetch paginated dual Raw+Adj daily OHLCV via KIS OpenAPI (`ModePaper`) (`[collect.go:--kis]`).
  - `--fchart` (`bool`, default `false`): Fetch 4,000 delisted-inclusive adjusted daily OHLCV bars ending at `--to` via Naver `fchart` (`[collect.go:--fchart]`).
  - `--fetch-docs` (`bool`, default `false`): Fetch and cache OpenDART `document.xml` ZIPs under `<out-dir>/dart_docs/<rcept_no>.zip` (`[collect.go:--fetch-docs]`).
  - `--corp-actions` (`bool`, default `false`): Fetch OpenDART corporate actions (`fricDecsn`, `crDecsn`, `piicDecsn`) (`[collect.go:--corp-actions]`).
  - `--krx-raw-dir` (`string`, default `""`): Directory containing archival KRX daily raw CSV files (`<symbol>.csv`) (`[collect.go:--krx-raw-dir]`).
  - `--market-map` (`string`, default `""`): Optional JSON path mapping symbols to `"KRX_KOSPI"` / `"KRX_KOSDAQ"` (and optional delisting metadata) (`[collect.go:--market-map]`).
  - `--stream-out` (`string`, default `""`): Output path for canonical `.jsonl` bitemporal fact stream (`[collect.go:--stream-out]`).
  - `--allow-missing-delisted` (`bool`, default `false`): Permit writing `--stream-out` when an event symbol lacks verified raw bars, skipping `ErrSurvivorshipGap` (`[collect.go:--allow-missing-delisted]`).
  - `--allow-holdout` (`bool`, default `false`): Permit `--to` dates after `2024-12-31` (`[collect.go:--allow-holdout]`).
  - `--timeout` (`duration`, default `30m`): Overall collection timeout (`> 0`) (`[collect.go:--timeout]`).
  - `--check-creds` (`bool`, default `false`): Print non-secret `credReport` JSON (`searched_files`, `loaded_files`, `permission_warnings`, `opendart`, `kis_paper`, `kis_live`) to stdout and exit `0` (`[collect.go:--check-creds]`, `[collect.go:credReport]`, `[collect.go:buildCredReport]`).
- `parangsae court` (`[court.go:runCourt]`):
  - `--strategy` (`string`, default `"tender"`): Built-in `engine.Strategy` selector (`tender` -> `tenderExchangeStrat` / `"kr_tender_exchange_v1"` with `minDiscountBps: 100`; `rights` -> `rightsExchangeStrat` / `"kr_rights_exrights_v1"`) (`[court.go:--strategy]`, `[court.go:tenderExchangeStrat]`, `[court.go:rightsExchangeStrat]`).
  - `--hypothesis` (`string`, required): Unique hypothesis identifier (`[court.go:--hypothesis]`).
  - `--prereg` (`string`, required): Path to frozen preregistration markdown (`[court.go:--prereg]`).
  - `--stream` (`string`, required): Path to dev bitemporal fact stream `.jsonl` loaded via `LoadStreamJSONL` (`[court.go:--stream]`, `[stream.go:LoadStreamJSONL]`).
  - `--holdout-stream` (`string`, default `""`): Sealed holdout stream `.jsonl` loaded via `LoadStreamJSONL`; required when `--unlock-holdout` is set (`[court.go:--holdout-stream]`).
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

- Money-path code in `cmd/parangsae` uses integer/fixed-point constructors (`fixed.PriceFromInt`, `fixed.QtyFromInt`, `fixed.CashFromInt`, `fixed.NotionalFromInt`, `fixed.NewBps`, `fixed.MulDivCeil`, `fixed.MulDivTrunc`) with zero floating-point expressions, zero comments, zero `"env"` calls (`secrets.Load()` owns env/file secret access), and zero `holdout_read` capability references (`[stream.go]`, `[reconcile.go]`, `[collect.go]`, `[court.go]`, `[live.go]`).
- Canonical bitemporal stream encoding (`stream.go`) assigns `09:00 KST` (`KSTMarketOpenMicros`) to `"corp_action"`, `15:30 KST` (`KSTMarketCloseMicros`) to `"bar"`, and `18:00 KST` (`KSTMarketOpenMicros + 9h`, `TimeSource = "estimated_eod_1800_kst"`) or preserved live timestamps to `"disclosure"`; `DecodeStreamJSONL` performs zero silent skips, rejecting unknown fields, trailing JSON tokens, acausal timestamps (`EventTs <= 0`, `AvailableTs < EventTs`, `ReceivedTs < AvailableTs`), invalid OHLC bounds, invalid `rcept_no`, unknown/malformed disclosures, duplicate/cyclic `Supersedes`, and invalid corporate action parameters with `line N:` errors (`[stream.go:DecodeStreamJSONL]`, `[stream.go:streamRecordToFact]`).
- `ReconcileSymbolTimeline` enforces strict `VerifiedRaw` honesty across all three tiers: Tier 3 (`fchart` + OpenDART reverse split reconstruction) sets `VerifiedRaw = true` iff `dartActionsOK` is true AND 100% of non-halted reconstructed bars in `[fromDate, toDate]` pass `instrument.IsOnKRXTickGrid` across all 4 OHLC prices; terminal delistings preserve `T_last` as tradeable, mark post-`T_last` bars `IsDelisted = true`, and emit `DELIST` at `effectiveDelistDate` (`delist.DelistDate` if `> T_last`, else `AddKRXTradingDays(T_last, 1)`) (`[reconcile.go:ReconcileSymbolTimeline]`).
- `collect` blocks `--to` dates after `2024-12-31` with exit code `2` unless `--allow-holdout` is explicitly set, runs OpenDART list collection whenever `--detail-ty != ""` even when `--symbols != ""` (filtering to explicit symbols or deriving the symbol universe from matched OpenDART disclosures), resolves each symbol's `instrument.Market` via `--symbols` suffix -> `--market-map` -> OpenDART `ResolveMarketFromFiling` -> KIS `FetchSymbolMeta` (failing closed if unresolved; never defaulting to `MarketKRXKOSPI`), never overwrites cached `kis_dual/<sym>.json` or `fchart/<sym>.json` when `len(bars) == 0`, and enforces `ErrSurvivorshipGap` on `--stream-out` unless `--allow-missing-delisted` is set (`[collect.go:runCollectWithEnv]`).
- `collect --check-creds` short-circuits before date parsing or network I/O and reports presence metadata without printing raw secret values (`[collect.go:--check-creds]`, `[collect.go:buildCredReport]`).
- `court` requires non-empty `--hypothesis`, `--prereg`, and `--stream` plus non-empty `--holdout-stream` whenever `--unlock-holdout` is true (exit `2`), loads streams strictly via `LoadStreamJSONL`, delegates single-owner trial recording (`TrialLogPath`) and internal holdout session unlocking (`UnlockHoldout`) to `court.Judge` (`ModeBacktest`, `FillDelayBars: 1`, `HoldoutStart: 2025-01-01`), validates finiteness of `--receipt-out` via `court.MarshalVerdictJSON` (exit `1` on error), and exits `0` iff `verdict.Status == court.StatusProvenValid` (`[court.go:runCourt]`).
- `tenderExchangeStrat` and `rightsExchangeStrat` iterate sorted `ctx.HeldSymbols()` for deterministic exits, prune `targetExit`/`pendingRcept` only when `ctx.PositionQty(sym).IsZero() && !ctx.HasPendingOrder(sym)`, size 20% slots from remaining intra-step settled cash with `100 bps` fee+slippage headroom (`sizeFiveSlotEntry`), and propagate `bar.Market` (`resolveBarMarket`); `rightsExchangeStrat` ignores `doc.IsWithdrawn || doc.IsPreferred`, and `tenderExchangeStrat` immediately exits a held symbol via a `ReduceOnly` market sell when a matching active `tender.ResultDoc` with `WasCancelled == true` arrives (`[court.go:tenderExchangeStrat.OnDecision]`, `[court.go:rightsExchangeStrat.OnDecision]`).
- `live` defaults to `paper`, rejects any `--mode` outside `paper|live` (exit `2`), fail-closes `--mode=live` via `execution.LiveSafetyFlags.Validate()` (`execution.ErrLiveDisabled`, exit `2`) before credential or network access, validates `execution.NewGuardedExecutor(...)` in `paper` mode, and requires startup 0-tick broker reconciliation (`guard.Reconcile(localLed, 0)`) against `brokerClient.FetchAccountState()` before polling (`[live.go:runLive]`).
- `live` intraday polling (`pollOnce`) is observe-only (deduplicating today's KST page-1 OpenDART `RceptNo` entries in memory and querying `FetchCurrentPrice`), looping via `time.NewTicker(*pollInterval)` when `--once` is `false` (`[live.go:runLive]`).

## Side Effects

- Reads `os.Args`, registers `SIGINT`/`SIGTERM` handlers (`signal.NotifyContext`), and terminates with `os.Exit` (`[main.go:main]`, `[live.go:runLive]`).
- Writes JSON `log/slog` records to `os.Stderr` (`collect`, `court`, `forward`) or `os.Stdout` (`live`), usage/flag diagnostics to `os.Stderr`, and command outputs (`credReport`, `court.FormatVerdict`, forward sleeve JSON) to `os.Stdout` (`[main.go:printUsage]`, `[collect.go:runCollect]`, `[court.go:runCourt]`, `[forward.go:runForward]`, `[live.go:runLive]`).
- Loads environment/file credentials via `secrets.Load()`, `opendart.LoadKeyFromStore`, `opendart.LoadKey`, `kis.LoadConfigFromStore`, and `kis.LoadConfigFromEnv` (`[collect.go:runCollect]`, `[live.go:runLive]`).
- Performs outbound HTTP requests to OpenDART (`FetchListRange`, `FetchListPage`, `FetchDocumentZipCached`, `FetchCorpCodesCached`, `FetchCorpActions`), KIS OpenAPI (`FetchDailyDualOHLCV`, `FetchSymbolMeta`, `FetchAccountState`, `FetchCurrentPrice`), Naver `fchart` (`FetchDailyAdjusted`), and—via `forward` sleeve runners (`{f1pension,instrpcta,lftqvqm}.RunForwardLive`)—Yahoo Finance, BIS policy rates, Binance public `fapi`, SEC EDGAR XBRL, and GitHub S&P 500 constituent CSVs (`[collect.go:runCollectWithEnv]`, `[forward.go:runForward]`, `[live.go:runLive]`).
- Reads `--prereg`, `--stream`, `--holdout-stream`, `--krx-raw-dir/*.csv`, `--market-map`, `--proven-receipt`, and `<repo-root>/internal/sleeves/{f1pension,instrpcta,lftqvqm}/*.go`; atomically writes `0o600` artifacts (`dart_*.json`, `dart_docs/*.zip`, `corp_actions/*.json`, `kis_dual/<sym>.json`, `fchart/<sym>.json`, `--stream-out` `.jsonl`, `--receipt-out`) via `forward.WriteFileAtomic`; delegates single-owner `--trial-log` appends to `court.Judge` (`forward.RecordTrial`); creates WAL parent directories and replays existing order WAL files via `execution.OpenWAL`; and updates forward sleeve caches/ledgers under `<data-root>/{f1_pension_rebal_forward,inst_rp_cta_forward,lft_qv_qm_forward}` (`[stream.go:WriteStreamJSONL]`, `[collect.go:runCollectWithEnv]`, `[court.go:runCourt]`, `[forward.go:runForward]`, `[live.go:runLive]`).

## Verification

- Run: `go test -race ./cmd/parangsae/...`
