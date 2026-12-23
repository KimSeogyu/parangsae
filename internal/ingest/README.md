# internal/ingest

## Overview
External market-data and regulatory disclosure ingestion subsystem providing read-only HTTP `GET` clients, bounded anti-ZIP-bomb extraction, pure-Go Korean CP949/XML normalization, survivorship-free corporate universe & corporate-action queries, and deterministic disclosure amendment-chain linking.

## Subdirectories & Boundaries
- `fchart`: [./fchart/README.md](./fchart/README.md) - Naver Finance `fchart` HTTP client (`fchart.Client`) and strict `<chartdata>` XML parser (`ParseFChartXMLReport`) emitting unverified adjusted daily `pit.MarketBar` slices in `10^8` fixed-point representation.
- `opendart`: [./opendart/README.md](./opendart/README.md) - OpenDART (`opendart.fss.or.kr`) filing list/document client (`opendart.Client`), corporate code & corporate-action loaders (`FetchCorpCodesCached`, `FetchCorpActions`, `ResolveMarketFromFiling`), amendment-chain linker (`LinkAmendmentChains`), path-validated atomic ZIP cache (`FetchDocumentZipCached`), URL-encoded API key scrubber, and single-pass CP949/EUC-KR XML plaintext decoder (`DecodeCP949`, `ReadZipPlainText`, `NormalizeXMLToText`).

## Invariants
- Fixed-point, read-only `GET`, and process-free ingestion boundary (`[spec/arch/ArchitecturePolicy.tla:FloatAllowed]`, `[spec/arch/ArchitecturePolicy.tla:AllowedEffects]`, `[spec/arch/ArchitecturePolicy.tla:AllowedCapabilityCallers]`): `internal/ingest` forbids `float32`/`float64`, `unsafe`, `"env"` (delegated to `internal/secrets`), `"process"` (`os/exec`), and `"live_order_submit"` (all HTTP requests must be direct compile-time `GET` calls), permitting only `"net"` and `"fs_write"` effects.
- Bounded payloads & anti-ZIP-bomb defense: all HTTP bodies and ZIP streams are read through `io.LimitReader` caps (`16 MiB` JSON/XML, `32 MiB` ZIP downloads, `64 MiB` uncompressed ZIP streams), and `rcept_no` inputs are validated (`^\d{14}$`) prior to filesystem path construction.
- Unverified adjusted bar tagging: Naver `fchart` bars always carry `VerifiedRaw = false` (`[fchart/fchart.go:ParseFChartXMLReport]`), preventing single-series adjusted bars from masquerading as dual-verified raw execution prices.
- Secret hygiene: OpenDART errors redact raw and percent/query-encoded API keys to `"[REDACTED]"` while preserving `errors.Is` without raw `Unwrap()` leaks (`[opendart/client.go:(*Client).scrub]`).

## Side Effects
- Network (`net`): Read-only outbound HTTP/HTTPS `GET` calls to Naver `fchart` (`/sise.nhn`) and OpenDART (`/api/list.json`, `/api/document.xml`, `/api/corpCode.xml`, `/api/fricDecsn.json`, `/api/crDecsn.json`, `/api/piicDecsn.json`).
- Filesystem (`fs_write` & reads): Reads cached ZIP archives and atomically writes validated `<rceptNo>.zip` and `corpCode.zip` archives (`0600`) via `forward.WriteFileAtomic`.

## Verification
- Run: `go test -race ./internal/ingest/...`
