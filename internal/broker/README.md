# internal/broker

## Overview
Exchange broker connectivity subsystem housing live and paper order execution, account balance reconciliation, symbol market/delisting metadata lookup, and backward-paginated dual raw/adjusted market-data adapters gated by the `internal/execution` lifecycle contracts.

## Subdirectories & Boundaries
- `kis`: [./kis/README.md](./kis/README.md) - Korea Investment & Securities (KIS) OpenAPI paper/live client (`kis.Client`) providing OAuth2 token management, bounded `16 MiB` HTTP reads, canonical-URL read-only rate pacing and `EGW00201` retry backoff, backward-paginated dual raw/adjusted daily OHLCV ingestion (`FetchDailyDualOHLCV`), symbol exchange/delisting metadata lookup (`FetchSymbolMeta`), live/paper cash order submission (`SubmitOrder`), and account balance/position reconciliation (`FetchAccountState`).

## Invariants
- Fixed-point money path and capability boundary (`[spec/arch/ArchitecturePolicy.tla:FloatAllowed]`, `[spec/arch/ArchitecturePolicy.tla:AllowedEffects]`, `[spec/arch/ArchitecturePolicy.tla:AllowedCapabilityCallers]`): `internal/broker` forbids `float32`/`float64`, `unsafe`, `"env"` (delegated to `internal/secrets`), and `"process"`, is restricted to `"net"` effects (delegating atomic token cache writes to `internal/forward`), and is the sole module granted the `"live_order_submit"` capability.
- Paper/live mode separation & single-shot order dispatch: KIS credential keys and `tr_id` transaction codes strictly partition `execution.ModeLive` (`TTTC*`) from virtual/paper modes (`VTTC*`), and automatic `EGW00201` retries apply exclusively to read-only queries (`doReadOnly`), never to `SubmitOrder` (`[kis/kis.go:requirementsForMode]`, `[kis/kis.go:(*Client).doReadOnly]`, `[kis/kis.go:(*Client).SubmitOrder]`).

## Side Effects
- Network (`net`) & order execution (`live_order_submit`): Outbound HTTPS requests to KIS OpenAPI live (`openapi.koreainvestment.com:9443`) or paper (`openapivts.koreainvestment.com:29443`) endpoints for OAuth2 token issuance, paginated daily/spot quotations, symbol metadata, balance inquiries, and cash order submission.
- Local cache I/O: Resolves default cache directory via `secrets.DefaultCacheDir()` and reads/persists OAuth2 token cache files (`<cacheDir>/kis_token_*.json`, mode `0600` via `forward.WriteFileAtomic`).

## Verification
- Run: `go test -race ./internal/broker/...`
