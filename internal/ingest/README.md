# internal/ingest

## Overview
External market-data and regulatory disclosure ingestion subsystem providing HTTP clients, pure-Go Korean character encoding normalization, and atomic artifact caching for Naver Finance daily bars and OpenDART corporate filings.

## Subdirectories & Boundaries
- `fchart`: [./fchart/README.md](./fchart/README.md) - Naver Finance `fchart` HTTP client (`fchart.Client`) and XML parser (`ParseFChartXML`) emitting unverified adjusted daily `pit.MarketBar` slices in `10^8` fixed-point representation.
- `opendart`: [./opendart/README.md](./opendart/README.md) - OpenDART (`opendart.fss.or.kr`) filing list/document client (`opendart.Client`), atomic ZIP document cache (`FetchDocumentZipCached`), API key error scrubber, and stdlib-only table-driven CP949/EUC-KR XML plaintext decoder (`DecodeCP949`, `DecodeKoreanXML`, `ReadZipPlainText`).

## Invariants
- Fixed-point and process-free ingestion boundary (`[spec/arch/ArchitecturePolicy.tla:FloatAllowed]`, `[spec/arch/ArchitecturePolicy.tla:AllowedEffects]`): `internal/ingest` forbids `float32`/`float64`, `unsafe`, `"env"` (delegated to `internal/secrets`), and `"process"` (`os/exec`), permitting only `"net"` and `"fs_write"` effects.
- Unverified adjusted bar tagging: Naver `fchart` bars always carry `VerifiedRaw = false` (`[fchart/fchart.go:ParseFChartXML]`), preventing single-series adjusted bars from masquerading as dual-verified raw execution prices.
- Secret hygiene and cache validity: OpenDART HTTP errors scrub non-empty API keys to `"[REDACTED]"` (`[opendart/client.go:(*Client).scrub]`), and cached/downloaded document archives must pass `IsValidZipBytes` before use or atomic persistence (`[opendart/client.go:(*Client).FetchDocumentZipCached]`, `[opendart/cp949.go:IsValidZipBytes]`).

## Side Effects
- Network (`net`): Outbound HTTP/HTTPS `GET` calls to Naver `fchart` (`/sise.nhn`) and OpenDART (`/api/list.json`, `/api/document.xml`).
- Filesystem (`fs_write` & reads): Reads fallback OpenDART key files (`~/.config/parangsae/opendart.key`, `~/.config/kr-event/opendart.key`) via `os.ReadFile` when unresolved by `secrets.Store`, reads cached ZIP disclosures, and atomically writes validated `<rceptNo>.zip` archives (`0600`) via `forward.WriteFileAtomic`.

## Verification
- Run: `go test -race ./internal/ingest/...`
