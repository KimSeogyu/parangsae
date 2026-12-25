# internal/ingest

## Overview
External market-data and regulatory disclosure ingestion subsystem providing read-only HTTP `GET` clients, bounded anti-ZIP-bomb extraction, pure-Go Korean CP949/XML normalization, survivorship-free corporate universe & corporate-action queries, deterministic disclosure amendment-chain linking, and `10^12` (`fixed.Int128`) multi-asset CSV/JSON importers.

## Subdirectories & Boundaries
- `opendart`: [./opendart/README.md](./opendart/README.md) - OpenDART (`opendart.fss.or.kr`) filing list/document client (`opendart.Client`), corporate code & corporate-action loaders (`FetchCorpCodesCached`, `FetchCorpActions`, `ResolveMarketFromFiling`), amendment-chain linker (`LinkAmendmentChains`), path-validated atomic ZIP cache (`FetchDocumentZipCached`, `WriteCacheFile`, `RemoveCacheFile`), URL-encoded API key scrubber, and single-pass CP949/EUC-KR XML plaintext decoder (`DecodeCP949`, `ReadZipPlainText`, `NormalizeXMLToText`).
- `fchart`: [./fchart/README.md](./fchart/README.md) - Naver Finance `fchart` HTTP client (`fchart.Client`) and strict `<chartdata>` XML parser (`ParseFChartXMLReport`) emitting unverified adjusted daily `[]timeline.BarPayload` slices in `10^12` (`fixed.Int128`) fixed-point representation.
- `series`: [./series/README.md](./series/README.md) - `ParseDecimalMetric`, `ParseCSV`, and `LoadCSVFile` (`[series/series.go:ParseCSV]`) emitting `[]timeline.SeriesPayload` in `10^12` (`fixed.Int128`) precision validated against `KRX` calendar day starts.
- `binancevision`: [./binancevision/README.md](./binancevision/README.md) - Binance Vision CSV importers (`LoadKlines`, `LoadFunding`, `LoadMarkIndex`) normalizing 13-digit ms and 16-digit us epochs into `timeline.Fact` slices (`FactBar` with `FactFlagBarVerifiedRaw`, `FactFundingRate`, `FactMarkIndex`).
- `yahoo`: [./yahoo/README.md](./yahoo/README.md) - Zero-API-key Yahoo Finance daily chart JSON fetcher (`FetchDaily`) and adjusted CSV importer (`LoadCSV`) emitting unverified adjusted `timeline.FactBar` facts (`FactFlagBarVerifiedRaw` unset).
- `csv`: [./csv/README.md](./csv/README.md) - Causal CSV importers for raw OHLCV (`LoadOHLCVCSV`), adjusted OHLCV (`LoadAdjustedOHLCVCSV`), FX spot conversion rates (`LoadFXCSV`), and universe listing statuses (`LoadUniverseStatusCSV`).

## Invariants
- Fixed-point, read-only `GET`, and process-free ingestion boundary (`[spec/arch/policy.json:float_allowed]`, `[spec/arch/policy.json:allowed_effects]`, `[spec/arch/policy.json:allowed_capability_callers]`): `internal/ingest` forbids `float32`/`float64`, `unsafe`, `env` (delegated to `internal/secrets`), and `process` (`os/exec`), permitting only `market_net` (read-only HTTPS or loopback HTTP `GET` with `venuehttp.RefuseRedirects`) and `fs_write`.
- Bounded payloads & anti-ZIP-bomb defense: HTTP bodies, CSV inputs, and ZIP streams are bounded via `venuehttp.ReadBounded` (`16 MiB` JSON/XML, `32 MiB` ZIP downloads, `64 MiB` CSV/uncompressed ZIP streams), and `rcept_no` inputs are validated (`^\d{14}$`) prior to filesystem path construction.
- Raw vs. adjusted bar tagging: raw `binance-kline` and `csv` OHLCV bars carry `timeline.FactFlagBarVerifiedRaw` on non-halted bars (`[binancevision/kline.go:LoadKlines]`, `[csv/csv.go:LoadOHLCVCSV]`), whereas adjusted `fchart`, `yahoo-csv`, and `yahoo-fetch` bars leave `FactFlagBarVerifiedRaw` unset (`[fchart/fchart.go:ParseFChartXMLReport]`, `[yahoo/yahoo.go:FetchDaily]`).
- Secret hygiene: OpenDART errors redact raw and percent/query-encoded API keys to `"[REDACTED]"` while preserving `errors.Is` without raw `Unwrap()` leaks (`[opendart/redact.go:(*Client).scrub]`).

## Side Effects
- Network (`market_net`): Read-only outbound HTTPS (or loopback HTTP in tests) `GET` calls to Naver `fchart`, Yahoo Finance, and OpenDART.
- Filesystem (`fs_write` & reads): Reads cached ZIP archives and atomically writes validated `<rceptNo>.zip`, `corpCode.zip`, and cache files (`0600` file, `0755` dir) via `forward.WriteFileAtomic` and `forward.RemoveFile`.

## Verification
- Run: `go test -race ./internal/ingest/...`
