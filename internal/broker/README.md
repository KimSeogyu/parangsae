# internal/broker

## Overview
Exchange broker connectivity subsystem housing live and paper `execution.ExecutionPort` order submission, cancellation, order-status inquiry, paginated T+2 account balance and open-order reconciliation, symbol market/delisting metadata lookup, and backward-paginated dual raw/adjusted market-data adapters gated by the `internal/execution` lifecycle contracts.

## Subdirectories & Boundaries
- `kis`: [./kis/README.md](./kis/README.md) - Korea Investment & Securities (KIS) OpenAPI paper/live client (`kis.Client`) providing OAuth2 token caching and `401`/`EGW00121`–`EGW00123` disk+memory eviction, bounded `16 MiB` HTTP reads, cancellation-safe rate pacing and HTTP 200/non-200 `EGW00201` read-only retry backoff, backward-paginated dual raw/adjusted daily OHLCV ingestion (`FetchDailyDualOHLCV`), symbol exchange/delisting metadata lookup (`FetchSymbolMeta`), strict live/paper cash order submission (`SubmitOrder`), order cancellation (`CancelOrder`), paginated daily execution/order inquiry (`QueryOrder`), and paginated T+2 cash, position, and open-order reconciliation (`FetchAccountState`).
- `binance`, `alpaca`, `ibkr`: Clients for Binance (spot and USD-M perpetuals), Alpaca and IBKR (US stocks), reached only through the public `broker` package. No command uses them; see [the broker guide](../../docs/brokers.md).
- `sim`: [./sim/README.md](./sim/README.md) - Simulated KRX account on a local file for `parangsae live --mode=sim`: real KIS quotes through `kis.QuoteClient`, which needs an app key and secret but no account number; orders, fills, and ETF distributions only in the file, no network code of its own.

## Invariants
- The clients submit an order as soon as `SubmitOrder` is called, also in `ModeLive`. Limits, receipt check, halt and write-ahead log exist only in `internal/execution.GuardedExecutor`, so every caller must go through it.
- Trading clients of KIS, Alpaca and Binance refuse a server of the other mode by host name, and a host that is not plain ASCII (`[venuehttp/mode_host.go:VenueHosts.RequireModeHost]`). The IBKR gateway has one address for both logins, so in `ModePaper` the client sends no order or cancel until the gateway names the configured account as its selected paper account (`[ibkr/paper_account.go:(*Client).requirePaperAccount]`). That reply is known only from a scripted gateway, not from a real one. Alpaca, IBKR and Binance orders without a `Market` are refused, because the KRW cap could not tell their currency.
- Fixed-point money path and capability boundary (`[spec/arch/policy.json:float_allowed]`, `[spec/arch/policy.json:allowed_effects]`, `[spec/arch/policy.json:allowed_capability_callers]`): `internal/broker` forbids `float32`/`float64`, `unsafe`, `"env"` (delegated to `internal/secrets`), `"fs_write"` (delegating atomic token cache writes and eviction to `internal/forward`), and `"process"`, is restricted to `"net"` effects, and is the sole module granted the `"live_order_submit"` capability.
- Paper/live mode separation & single-shot order dispatch: KIS credential keys and `tr_id` transaction codes strictly partition `execution.ModeLive` (`TTTC*`) from virtual/paper modes (`VTTC*`), pre-HTTP validation rejects invalid sides, fractional quantities, `TIFGTC`, and off-grid limit prices before touching the network, and automatic `EGW00201` / token-refresh retries apply exclusively to read-only queries (`doReadOnly`), never to `SubmitOrder` (`[kis/credential_set.go:credentialSetsForMode]`, `[kis/transport.go:(*Client).doReadOnly]`, `[kis/orders.go:(*Client).SubmitOrder]`).
- Simulation cannot reach the order API: `internal/broker/sim` sees KIS only through a quote interface, and `kis.QuoteClient` refuses at the HTTP transport every request except token issuance and quotations (`[kis/quote_client.go:allowsQuoteRequest]`, `[venuehttp/transport.go:QuoteOnlyTransport]`).

## Side Effects
- Network (`net`) & order execution (`live_order_submit`): Outbound HTTPS requests to KIS OpenAPI live (`openapi.koreainvestment.com:9443`) or paper (`openapivts.koreainvestment.com:29443`) endpoints for OAuth2 token issuance, paginated daily/spot quotations, symbol metadata, paginated balance and daily execution/open-order inquiries, cash order submission, and order cancellation.
- Simulated account I/O: `sim` replaces its account file and holds its lock file through `internal/forward`.
- Local cache I/O: Resolves default cache directory via `secrets.DefaultCacheDir()` and reads/persists/evicts OAuth2 token cache files (`<cacheDir>/kis_token_*.json`, mode `0600` via `forward.WriteFileAtomic`).

## Verification
- Run: `go test -race ./internal/broker/...`
