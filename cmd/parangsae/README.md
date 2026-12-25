# `cmd/parangsae` (`package main`)

## Purpose

CLI entrypoint routing `parangsae` subcommands (`collect`, `import`, `export-jsonl`, `court`, `compare`, `live`, `emergency-flatten`, `help`) to canonical data collection, dataset ingestion, sealed statistical judging, strategy comparison, live execution, and emergency flattening.

## Public API

- `parangsae` subcommand dispatcher (`[main.go:main]`, `[main.go:run]`, `[main.go:printUsage]`, `[main.go:loadCLIRegistry]`):
  - `collect` -> `[collect.go:runCollect]`, `[collect_config.go:parseCollectFlags]`
  - `import` -> `[import.go:runImport]`, `[import.go:parseImportFlags]`
  - `export-jsonl` -> `[export_jsonl.go:runExportJSONL]`, `[export_jsonl.go:parseExportJSONLFlags]`
  - `court` -> `[report_cli.go:runCourtCLI]`, `[court.go:runCourtWithEnv]`, `[court_flags.go:parseCourtFlags]`
  - `compare` -> `[compare.go:runCompare]`, `[compare.go:parseCompareFlags]`
  - `live` -> `[live.go:runLive]`, `[live_flags.go:parseLiveFlags]`, `[live_sleeves.go:runMultiSleeveLive]`, `[live_hedge_group.go:runHedgeGroupLive]`, `[live_ports.go:buildLivePortFactory]`
  - `emergency-flatten` -> `[emergency_flatten.go:runEmergencyFlatten]`, `[emergency_flatten.go:parseFlattenFlags]`
- `parangsae collect` (`[collect.go:runCollectWithEnv]`, `[collect_config.go:parseCollectFlags]`):
  - `--venue` (`string`, default `"KRX"`): Venue ID (`KRX` only; use `parangsae import` for other venues) (`[collect_config.go:--venue]`).
  - `--market-type` (`string`, default `""`): Optional KRX market type filter (`equity | etf`) (`[collect_config.go:--market-type]`).
  - `--asset-class` (`string`, default `"KRX_EQUITY"`): Dataset asset class written to the Parquet manifest (`[collect_config.go:--asset-class]`).
  - `--interval` (`string`, default `"1d"`): Bar interval (`1d` only; use `parangsae import` for other intervals) (`[collect_config.go:--interval]`).
  - `--split` (`string`, default `"dev"`): Dataset split (`dev | holdout`) (`[collect_config.go:--split]`).
  - `--holdout-start`, `--holdout-end` (`string`, default `""`): Inclusive holdout bounds `YYYY-MM-DD` (required when `--split=holdout`) (`[collect_config.go:--holdout-start]`, `[collect_config.go:--holdout-end]`).
  - `--spec-dir` (`string`, default `"spec/markets"`): Market specification directory (falls back to embedded `spec/markets` when omitted and absent on disk) (`[collect_config.go:--spec-dir]`, `[main.go:loadCLIRegistry]`).
  - `--cache-dir` (`string`, default `"./.parangsae_data/kr_events"`): Raw OpenDART, KIS, and Naver fchart cache directory (`[collect_config.go:--cache-dir]`).
  - `--out-dir` (`string`, default `""`): Optional Parquet dataset output directory (`[collect_config.go:--out-dir]`).
  - `--manifest-out` (`string`, default `""`): Optional Parquet manifest path (defaults to `<out-dir>/manifest.json`; refused if `--out-dir` is empty) (`[collect_config.go:--manifest-out]`).
  - `--from`, `--to` (`string`, default `"20150101"` / `"20241231"`): Window bounds (`YYYYMMDD` or `YYYY-MM-DD`; required when `--out-dir` is set) (`[collect_config.go:--from]`, `[collect_config.go:--to]`).
  - `--detail-ty` (`string`, default `"D004"`): Comma-separated OpenDART detail types (`[collect_config.go:--detail-ty]`).
  - `--symbols` (`string`, default `""`): Comma-separated KRX symbols (`<venue>:<market_type>:<native_symbol>:<board>`, `<native_symbol>:<board>`, or 6-char `<native_symbol>`) (`[collect_config.go:--symbols]`).
  - `--kis` (`bool`, default `false`): Collect dual Raw+Adj daily OHLCV via KIS OpenAPI (`[collect_config.go:--kis]`).
  - `--fchart` (`bool`, default `false`): Collect delisted-inclusive adjusted daily OHLCV via Naver fchart (`[collect_config.go:--fchart]`).
  - `--fetch-docs` (`bool`, default `false`): Fetch and cache OpenDART document ZIPs (`[collect_config.go:--fetch-docs]`).
  - `--corp-actions` (`bool`, default `false`): Fetch OpenDART corporate action tables (`[collect_config.go:--corp-actions]`).
  - `--krx-raw-dir` (`string`, default `""`): Directory containing archival KRX daily raw CSV files (`<symbol>.csv`) (`[collect_config.go:--krx-raw-dir]`).
  - `--series-csv` (`string`, default `""`): Optional CSV path of canonical `FactSeries` records (`[collect_config.go:--series-csv]`).
  - `--market-map` (`string`, default `""`): Optional JSON path mapping symbol to `KOSPI | KOSDAQ | ETF` (`[collect_config.go:--market-map]`).
  - `--report-name-regex` (`string`, default `""`): Collect documents and bars only for matching report names (`[collect_config.go:--report-name-regex]`, `[collect_selection.go:parseCollectSelection]`).
  - `--event-window` (`string`, default `""`): Collect KIS bars only `BEFORE:AFTER` KRX sessions around events (`[collect_config.go:--event-window]`, `[collect_selection.go:parseEventWindow]`).
  - `--allow-missing-delisted` (`bool`, default `false`): Write dataset even when event filings lack post-filing raw bars (`[collect_config.go:--allow-missing-delisted]`).
  - `--timeout` (`duration`, default `30m`): Collection timeout duration (`[collect_config.go:--timeout]`).
  - `--check-creds` (`bool`, default `false`): Print non-secret `credReport` JSON (`opendart`, `kis_paper`, `kis_live`) to stdout and exit `0` (`[collect_config.go:--check-creds]`, `[collect_config.go:credReport]`, `[collect_config.go:buildCredReport]`).
- `parangsae import` (`[import.go:runImport]`, `[import.go:parseImportFlags]`, `[import.go:prepareImport]`, `[import.go:executeImportPlan]`):
  - `--source` (`string`, default `""`): Input source (`csv | yahoo-csv | yahoo-fetch | binance-kline | binance-funding | binance-mark-index | mark-index-csv | funding-csv | fx-csv | universe-status-csv`) (`[import.go:--source]`).
  - `--asset-class` (`string`, required): Target dataset asset class (`KRX_EQUITY | CRYPTO_SPOT_PERP | TOKENIZED_EQUITY | US_EQUITY`) (`[import.go:--asset-class]`).
  - `--venue` (`string`, default `""`): Target venue ID (`[import.go:--venue]`).
  - `--market-type` (`string`, default `""`): Market type (`equity | etf | spot | perp`) (`[import.go:--market-type]`).
  - `--board` (`string`, default `""`): Market board (`KOSPI | KOSDAQ | ETF | SPOT | PERP | US`) (`[import.go:--board]`).
  - `--symbol` (`string`, default `""`): Native symbol for single-input sources (`[import.go:--symbol]`).
  - `--input` (`string`, default `""`): Input file path (`[import.go:--input]`).
  - `--index-input` (`string`, default `""`): Index price klines CSV path (`binance-mark-index`) (`[import.go:--index-input]`).
  - `--inputs-manifest` (`string`, default `""`): JSON batch inputs manifest path (`[import.go:--inputs-manifest]`).
  - `--from`, `--to` (`string`, default `""`): Start/end date (`YYYY-MM-DD`, used by `yahoo-fetch`) (`[import.go:--from]`, `[import.go:--to]`).
  - `--yahoo-base-url` (`string`, default `""`): Yahoo Finance base URL override (`[import.go:--yahoo-base-url]`).
  - `--interval` (`string`, default `"1d"`): Bar interval (`1m | 5m | 15m | 1h | 1d`) (`[import.go:--interval]`).
  - `--split` (`string`, default `"dev"`): Dataset split (`dev | holdout`) (`[import.go:--split]`).
  - `--holdout-start`, `--holdout-end` (`string`, default `""`): Holdout start/end date (`YYYY-MM-DD`, required for `--split=holdout`) (`[import.go:--holdout-start]`, `[import.go:--holdout-end]`).
  - `--spec-dir` (`string`, default `"spec/markets"`): Market specification directory (`[import.go:--spec-dir]`).
  - `--out-dir` (`string`, required): Parquet dataset output directory (`[import.go:--out-dir]`).
  - `--manifest-out` (`string`, default `""`): Optional Parquet manifest path (defaults to `<out-dir>/manifest.json`) (`[import.go:--manifest-out]`).
- `parangsae export-jsonl` (`[export_jsonl.go:runExportJSONL]`, `[export_jsonl.go:parseExportJSONLFlags]`):
  - `--manifest` (`string`, required): Source dev Parquet manifest path (refuses `holdout` manifests with exit `2`) (`[export_jsonl.go:--manifest]`).
  - `--out` (`string`, required): Output JSONL file path (`[export_jsonl.go:--out]`).
  - `--from`, `--to` (`string`, default `""`): Optional inclusive date filter (`YYYY-MM-DD`) (`[export_jsonl.go:--from]`, `[export_jsonl.go:--to]`).
- `parangsae court` (`[court.go:runCourtWithEnv]`, `[report_cli.go:runCourtCLI]`):
  - `--strategy` (`string`, default `"tender"`): Strategy CLI key resolved by `lookupStrategyByCLIKey`; strategies with `RanksWholeStream == true` refuse manifests carrying `FactDisclosure` facts (`[court_flags.go:--strategy]`, `[court_streams.go:refuseUnsuitableManifest]`, `[court_strategy_dispatch.go:lookupStrategyByCLIKey]`, `[court_strategy_dispatch.go:courtStrategyUsage]`, `[strategy_registry.go:strategyRegistryEntries]`).
  - `--asset-class` (`string`, required): `KRX_EQUITY | CRYPTO_SPOT_PERP | TOKENIZED_EQUITY | US_EQUITY` (`[court_flags.go:--asset-class]`).
  - `--spec-dir` (`string`, default `"spec/markets"`): Market specification directory (`[court_flags.go:--spec-dir]`).
  - `--track` (`string`, default `"alpha"`): `alpha` or `beta_audit` (`[court_flags.go:--track]`).
  - `--benchmark` (`string`, default `""`): Optional benchmark `<venue>:<market_type>:<native_symbol>` (`[court_flags.go:--benchmark]`).
  - `--liquidity-policy` (`string`, default `"auto"`): `auto | volume_cap | etf_lp` (`[court_flags.go:--liquidity-policy]`).
  - `--max-participation-bps` (`int64`, default `1000`): Per-bar volume participation cap in `[0, 10000]` bps (`[court_flags.go:--max-participation-bps]`).
  - `--hypothesis` (`string`): Unique hypothesis identifier (`[court_flags.go:--hypothesis]`).
  - `--prereg` (`string`): Frozen preregistration markdown path (`[court_flags.go:--prereg]`, `[court_trial_log.go:resolveCourtTrialLog]`, `[../../internal/court/trial_log_location.go:CanonicalTrialLog]`).
  - `--prereg-sha256` (`string`, default `""`): Optional expected SHA-256 hex digest of `--prereg` (`[court_flags.go:--prereg-sha256]`).
  - `--dev-manifest` (`string`, required): Dev Parquet dataset manifest path (`[court_flags.go:--dev-manifest]`).
  - `--holdout-manifest` (`string`, default `""`): Sealed holdout Parquet dataset manifest path (`[court_flags.go:--holdout-manifest]`).
  - `--holdout-start`, `--holdout-end` (`string`, default `""`): Inclusive holdout bounds validated against `--holdout-manifest` (`[court_flags.go:--holdout-start]`, `[court_flags.go:--holdout-end]`).
  - `--unlock-holdout` (`bool`, default `false`): Single-shot holdout unlock gate delegated to `court.Judge`; requires `--holdout-manifest`, canonical `--prereg`, writable `--receipt-out`, and local signing key (`[court_flags.go:--unlock-holdout]`, `[../../internal/court/README.md]`).
  - `--scratch-trial-log` (`string`, default unset): Non-canonical scratch trial log (`[court_flags.go:--scratch-trial-log]`, `[court_trial_log.go:resolveCourtTrialLog]`, `[../../internal/court/trial_log_location.go:ScratchTrialLog]`).
  - `--receipt-out` (`string`, default `""`): Output path for signed/unsigned verdict JSON receipt (`[court_flags.go:--receipt-out]`, `[court_output.go:verifyCourtOutputPaths]`, `[../../internal/court/output_paths.go:VerifyOutputPaths]`).
  - `--dev-report-out` (`string`, default `""`): Output path for dev report JSON (`[court_flags.go:--dev-report-out]`, `[court_output.go:writeCourtOutputs]`).
  - `--report-html` (`string`, default unset): Offline HTML tearsheet path (`[court_flags.go:--report-html]`, `[report_cli.go:writeCourtTearsheetHTML]`).
  - `--family-trials` (`int`, default `0`): Strategy family trial count for `--dev-report-out` (`[court_flags.go:--family-trials]`, `[court_output.go:validDevReportFlags]`).
  - `--initial-capital` (repeatable `string`, required): `<venue>:<account>:<asset>:<amount>` or single-venue shorthand `<asset>:<amount>` (`[court_flags.go:--initial-capital]`).
  - `--realm-map` (repeatable `string`, optional): `<instrument_id>=<venue>:<account>` (`[court_flags.go:--realm-map]`).
  - `--reporting-currency` (`string`, required): Reporting currency asset ID (`[court_flags.go:--reporting-currency]`).
  - `--eval-return-interval` (`string`, default `"1d"`): Evaluation return interval (`"1d"` | `"1h"`) (`[court_flags.go:--eval-return-interval]`).
- `parangsae compare` (`[compare.go:runCompare]`, `[compare.go:parseCompareFlags]`, `[compare.go:validateComparePaths]`, `[compare.go:buildCompareRequest]`):
  - `--strategies` (`string`, required): Comma-separated strategy CLI keys (`[compare.go:--strategies]`).
  - `--asset-class` (`string`, required): Dataset asset class (`[compare.go:--asset-class]`).
  - `--spec-dir` (`string`, default `"spec/markets"`): Market specification directory (`[compare.go:--spec-dir]`).
  - `--track` (`string`, default `"beta_audit"`): `beta_audit` or `alpha` (`[compare.go:--track]`).
  - `--benchmark` (`string`, default `""`): Optional benchmark `<venue>:<market_type>:<native_symbol>` (`[compare.go:--benchmark]`).
  - `--liquidity-policy` (`string`, default `"auto"`): `auto | volume_cap | etf_lp` (`[compare.go:--liquidity-policy]`).
  - `--max-participation-bps` (`int64`, default `1000`): Per-bar volume participation cap in `[0, 10000]` bps (`[compare.go:--max-participation-bps]`).
  - `--prereg` (`string`, default `""`): Optional preregistration markdown path (`[compare.go:--prereg]`).
  - `--dev-manifest` (`string`, required): Dev Parquet dataset manifest path (`[compare.go:--dev-manifest]`).
  - `--scratch-trial-log` (`string`, default `""`): Optional non-canonical scratch trial log path (`[compare.go:--scratch-trial-log]`).
  - `--report-html` (`string`, default `""`): Optional offline HTML comparison tearsheet path (`[compare.go:--report-html]`).
  - `--initial-capital` (repeatable `string`, required): `<venue>:<account>:<asset>:<amount>` or single-venue shorthand `<asset>:<amount>` (`[compare.go:--initial-capital]`).
  - `--realm-map` (repeatable `string`, optional): `<instrument_id>=<venue>:<account>` (`[compare.go:--realm-map]`).
  - `--reporting-currency` (`string`, required): Reporting currency asset ID (`[compare.go:--reporting-currency]`).
  - `--eval-return-interval` (`string`, default `"1d"`): Evaluation return interval (`"1d"` | `"1h"`) (`[compare.go:--eval-return-interval]`).
- `parangsae live` (`[live.go:runLive]`, `[live.go:runLiveWithEnv]`, `[live_flags.go:parseLiveFlags]`, `[live_ports.go:buildLivePortFactory]`, `[live_feed_mux.go:muxFeedSource]`, `[live_hedge_group.go:runHedgeGroupLive]`):
  - `--mode` (`string`, default `"paper"`): Execution mode (`paper | live`) (`[live_flags.go:--mode]`).
  - `--confirm-live` (`bool`, default `false`): Explicit confirmation required when `--mode=live` (`[live_flags.go:--confirm-live]`).
  - `--venue` (`string`, default `""`): Venue ID (`KRX | BINANCE | HYPERLIQUID`; required for single-realm, optional check for `--sleeves-config`) (`[live_flags.go:--venue]`).
  - `--account` (`string`, default `"default"`): Realm account ID (`[live_flags.go:--account]`).
  - `--strategy` (`string`, default `""`): Strategy CLI key resolved by `lookupStrategyByCLIKey` (single-realm only) (`[live_flags.go:--strategy]`).
  - `--bar-interval` (`string`, default `"1d"`): Live bar interval (`1m | 5m | 15m | 1h | 1d | tick`; defaults to strategy `BarInterval` when omitted) (`[live_flags.go:--bar-interval]`).
  - `--receipt` (`string`, default `""`): Verified court receipt JSON path (required for `--mode=live` single-realm) (`[live_flags.go:--receipt]`).
  - `--trial-log` (`string`, default `""`): Canonical trial log JSONL path checked when verifying `--receipt` (`[live_flags.go:--trial-log]`).
  - `--reporting-currency` (`string`, default `""`): Reporting currency asset ID (required for `--mode=live`; defaults to venue `AccountBaseCurrency` in `--mode=paper`) (`[live_flags.go:--reporting-currency]`).
  - `--sleeves-config` (`string`, default `""`): KIS shared-account multi-sleeve config JSON path (exclusive with single-realm flags) (`[live_flags.go:--sleeves-config]`, `[live_sleeves.go:runMultiSleeveLive]`).
  - `--hedge-group-config` (`string`, default `""`): Multi-realm hedge group config JSON path (exclusive with single-realm and `--sleeves-config` flags) (`[live_flags.go:--hedge-group-config]`, `[live_hedge_group.go:runHedgeGroupLive]`).
  - `--dissolve` (`bool`, default `false`): Verify all member legs flat and remove `hedge_group.ref` bindings for `--hedge-group-config` (`[live_flags.go:--dissolve]`, `[live_hedge_group.go:runHedgeGroupLive]`).
  - `--universe` (`string`, default `""`): Comma-separated `<venue>:<market_type>:<native_symbol>[:<board>]` instruments (`[live_flags.go:--universe]`).
  - `--max-order-notional` (`string`, default `""`): Single-order notional cap `<asset>:<amount>` (required for `--mode=live`) (`[live_flags.go:--max-order-notional]`).
  - `--max-daily-loss` (`string`, default `""`): Daily MTM loss cap `<asset>:<amount>` (required for `--mode=live`) (`[live_flags.go:--max-daily-loss]`).
  - `--max-slippage-bps` (`int64`, default `50`): Slippage cap in `[0, 10000]` bps (`[live_flags.go:--max-slippage-bps]`).
  - `--cash-tolerance` (repeatable `string`, optional): Cash reconciliation tolerance `<asset>:<amount>` (`[live_flags.go:--cash-tolerance]`).
  - `--detail-ty` (`string`, default `""`): Comma-separated OpenDART detail types enabling multiplexed KIS + OpenDART live feed (`[live_flags.go:--detail-ty]`, `[live_ports.go:buildOpenDARTLiveFeed]`).
  - `--poll-interval` (`duration`, default `15s`): Quote and feed polling interval (`[live_flags.go:--poll-interval]`).
  - `--poll-timeout` (`duration`, default `10s`): HTTP/order reconciliation timeout (`[live_flags.go:--poll-timeout]`).
  - `--once` (`bool`, default `false`): Execute bootstrap/recovery and a single feed/maintenance cycle then exit (`[live_flags.go:--once]`).
  - `--bootstrap-from-broker` (`bool`, default `false`): Initialize an empty realm from settled broker balances (`[live_flags.go:--bootstrap-from-broker]`).
  - `--reset-halt` (`bool`, default `false`): Clear safe manual/daily-loss halts after Step 2 reconciliation (`[live_flags.go:--reset-halt]`).
  - `--cache-dir` (`string`, default `""`): OpenDART live document cache directory (defaults to `<realm-root>/<env>/<venue>/<account>/dart_docs`) (`[live_flags.go:--cache-dir]`).
  - `--spec-dir` (`string`, default `"spec/markets"`): Market specification directory (`[live_flags.go:--spec-dir]`).
  - `--realm-root` (`string`, default `"./.parangsae_data/realms"`): Root directory for isolated realm WAL and snapshot state (`[live_flags.go:--realm-root]`).
- `parangsae emergency-flatten` (`[emergency_flatten.go:runEmergencyFlatten]`, `[emergency_flatten.go:parseFlattenFlags]`):
  - `--realm` (`string`, required): Target realm `<env>/<venue>/<account>` (`[emergency_flatten.go:--realm]`).
  - `--market-type` (`string`, default `""`): Market type (`spot | perp | equity | etf`; required for `BINANCE` `--force-venue-state` or empty interner offline flatten, defaults to `perp` for `HYPERLIQUID` `--force-venue-state`) (`[emergency_flatten.go:--market-type]`).
  - `--hedge-group-config` (`string`, default `""`): Multi-realm hedge group config path (requires `--realm` membership; flattens all member legs online or offline) (`[emergency_flatten.go:--hedge-group-config]`).
  - `--realm-root` (`string`, default `"./.parangsae_data/realms"`): Root directory for isolated realm WAL and snapshot state (`[emergency_flatten.go:--realm-root]`).
  - `--spec-dir` (`string`, default `"spec/markets"`): Market specification directory (`[emergency_flatten.go:--spec-dir]`).
  - `--reduce-only` (`bool`, default `true`): Reduce-only safety guard (`--reduce-only=false` is refused with exit `2`) (`[emergency_flatten.go:--reduce-only]`).
  - `--max-slippage-bps` (`int64`, default `50`): IOC limit slippage offset in `[0, 10000]` bps (`[emergency_flatten.go:--max-slippage-bps]`).
  - `--force-venue-state` (`bool`, default `false`): Offline-only WAL corruption bypass (refused with exit `2` while daemon owns `realm.sock`) (`[emergency_flatten.go:--force-venue-state]`).
  - `--timeout` (`duration`, default `30s`): Emergency flatten timeout duration (`[emergency_flatten.go:--timeout]`).

## Invariants

- Zero comments (`//`, `/* */`), zero `init()`, zero `float32`/`float64`, zero `"env"` calls, zero `fs_write` calls (`os.WriteFile`, `os.Create`, `os.MkdirAll`, `forward.WriteFileAtomic`, `forward.VerifyWritable` are delegated to `internal/report`, `internal/ingest/opendart`, `internal/storage/parquet`, `internal/execution`, and `internal/secrets`), zero `net`, zero `syscall` locks, and `<= 300` effective LOC per production Go file.
- `court*.go` files import only standard library packages and approved internal packages (`internal/report` allowed strictly in `court_output.go`), enforcing exact `court_code_version` and `strategy_code_sha256` immutability (`[../../internal/court/code_version_test.go]`).
- `collect` uses `*kis.QuoteClient` (paper credentials unused), tracks collection-time session finality, drops unfinished bars, enforces survivorship (`ErrSurvivorshipGap`) and mid-window continuity (`ErrBarsEndMidWindow`), and tracks quarantined OpenDART disclosures in `WriteMeta.QuarantinedDisclosures` (`[collect.go:runCollectWithEnv]`, `[collect_selection.go:(*collectState).planEventWindows]`, `[reconcile_kis.go:(*kisReconcileState).enterSpan]`).

## Side Effects

- Reads CLI arguments and prints JSON diagnostics/summaries, court verdicts, or compare tables to stdout/stderr.
- Delegates filesystem writes strictly to `internal/report` (artifacts & HTML), `internal/ingest/opendart` (OpenDART/KIS/fchart caches), `internal/storage/parquet` (Parquet datasets & JSONL export), and `internal/court` (trial log appends).

## Verification

- Run: `go test -race ./cmd/parangsae/...`
