# `internal/venue`

## Overview
Tier 4 venue adapter subsystem providing fail-closed HTTP/WebSocket endpoint validation, read-only RPC transport, and exchange-specific live execution, account reconciliation, and market-data feed adapters for KRX (KIS), Binance (Spot and USD-M Perpetual Futures), and Hyperliquid (L1 and HIP-3 Perpetual Futures). All venue adapters operate strictly in `10^12` (`fixed.Int128`) fixed-point arithmetic with zero `"fs_write"` and zero `"env"` effects (delegating credential loading and OAuth token-cache persistence to [internal/secrets](../secrets/README.md)).

## Subdirectories & Boundaries
- `venuehttp`: [./venuehttp/README.md](./venuehttp/README.md) — Shared fail-closed endpoint allowlisting (`ParseAllowedEndpoint`, `RequireAllowedEndpoint`), loopback-only insecure-scheme guards, `read_rpc_post` (`PostReadRPC`), bounded body reading (`ReadBounded`), redirect refusal (`RefuseRedirects`), `QuoteOnlyTransport`, and error/log secret scrubbing.
- `kis`: [./kis/README.md](./kis/README.md) — KIS OpenAPI read-only `QuoteClient` (`FetchDailyDualOHLCV`, `FetchSymbolMeta`, `CredentialStatus`) and Phase 2a live/paper `Client` (`ExecutionPort`, `FeedEventSource`, `CTRP6548R` downtime ledger events, priority cancel pacing).
- `binance`: [./binance/README.md](./binance/README.md) — Binance Spot and USD-M Perpetual Futures REST + WebSocket execution, reconciliation, `ScheduleCancelPort` (`countdownCancelAll`), and `FeedEventSource` (`github.com/coder/websocket`, HMAC-SHA256 signing).
- `hyperliquid`: [./hyperliquid/README.md](./hyperliquid/README.md) — Hyperliquid L1 and HIP-3 `dex:asset` on-chain CLOB Perpetual Futures adapter (`ExecutionPort`, `SignedOrderPort`, `ServerTimePort`, `FeedEventSource`) using pure-Go canonical msgpack + Phantom Agent EIP-712 (`secp256k1/v4` + `x/crypto/sha3`, sole `"tx_sign"` owner).
