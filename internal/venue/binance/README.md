# `internal/venue/binance`

## Overview
`internal/venue/binance` implements the Phase 2a Binance Spot and USD-M Perpetual Futures live trading, account reconciliation, market-data backfill, and WebSocket streaming adapter over [internal/venue/venuehttp](../venuehttp/README.md), [internal/secrets](../../secrets/README.md), and [internal/execution](../../execution/README.md). It uses `fixed.Int128` (`10^12` scale) and `spec.InstrumentID` / `spec.Realm` / `spec.Registry` with zero floating-point arithmetic, zero `unsafe` or `reflect`, zero `"fs_write"`, and HMAC-SHA256 request signing only.

## Interface
- `type Credentials struct` (`[creds.go:Credentials]`), `func LoadCredentials` (`[creds.go:LoadCredentials]`): Resolves realm- and market-scoped Binance API credentials via `secrets.Store.ResolveVenueCreds` and redacts keys and secrets in `String()` and `GoString()`.
- `type Config struct` (`[config.go:Config]`), `func LoadConfigFromStore` (`[config.go:LoadConfigFromStore]`): Normalizes and validates REST, market WebSocket, and Spot WS API endpoints against `spec.Registry` via `venuehttp.ParseAllowedEndpoint` (`[config.go:(*Config).ValidateAndNormalize]`).
- `type Client struct` (`[orders.go:Client]`), `func NewClient` (`[orders.go:NewClient]`), `func NewVenuePorts` (`[orders.go:NewVenuePorts]`): Implements `execution.ExecutionPort` for Spot and USD-M Perp (`[orders.go:(*Client).SubmitOrder]`, `[orders.go:(*Client).CancelOrder]`, `[orders.go:(*Client).QueryOrder]`, `[orders.go:(*Client).QueryOpenOrders]`, `[unattributed.go:(*Client).QueryUnattributedOrders]`, `[account.go:(*Client).QueryAccountState]`, `[account_ledger.go:(*Client).QueryDowntimeLedgerEvents]`, `[account_meta.go:(*Client).FetchVenueMeta]`) and provides `execution.ScheduleCancelPort` (`POST /fapi/v1/countdownCancelAll`) exclusively on USD-M Perp (`nil` on Spot; `[orders.go:(*Client).ScheduleCancel]`).
- `type QuoteClient struct` (`[quote_client.go:QuoteClient]`), `type WSFeed struct` (`[ws_feed.go:WSFeed]`), `func NewWSFeed` (`[ws_feed.go:NewWSFeed]`): Implements `execution.FeedEventSource` with REST backfill (`[quote_client.go:(*QuoteClient).BackfillRange]`, fetching both `markPriceKlines` and `indexPriceKlines` via `[quote_client.go:(*QuoteClient).FetchMarkIndexKlines]`) and dual WebSocket streams (`[ws_feed.go:(*WSFeed).Stream]`).

## Invariants
- Endpoint allowlisting, HTTP redirects, and redaction: `[transport.go:newHTTPTransport]` refuses HTTP redirects (`venuehttp.RefuseRedirects`), bounds reads via `venuehttp.ReadBounded`, separates priority cancel/kill-switch pacing from regular requests, and scrubs API keys, secrets, and `listenKey` values in `[scrub.go:scrubErr]`.
- Order mapping and rejection semantics: `[order_validate.go:validateSubmitOrderReq]` rejects Spot `ReduceOnly` buy orders locally and `[order_map.go:buildSubmitParams]` omits `reduceOnly` on Spot wire orders while setting `reduceOnly=true` and `GTX` post-only TIF on Perp. `[order_map.go:mapHTTPError]` maps HTTP 4xx errors to `execution.VenueRejectError` (wrapping `ErrOrderRejected`/`ErrCancelRejected`), `-2013` to `execution.ErrOrderNotFound`, and transient 429/418/5xx errors without rejection wrapping.
- Spot vs Perp WebSocket lifecycle and L2 gap handling: `[ws_session.go:(*Client).runSpotUserWSSession]` uses Spot WS API `userDataStream.subscribe.signature` (`ws-api/v3`), `[ws_session.go:(*Client).runPerpUserWSSession]` manages Perp `listenKey` creation, `30m` keepalive, and close cleanup, `[ws_depth.go:(*depthManager).ApplyDepthUpdate]` detects `U`/`u` (`pu`) sequence gaps to halt entries and trigger REST snapshot resync, and `[ws_feed.go:(*WSFeed).reconcileGap]` runs `QueryOpenOrders` + `QueryAccountState` on reconnect.

## Side Effects
- Holds `"market_net"` and `"exec_net"` only in `spec/arch/policy.json` (outbound HTTPS/WSS requests to allowlisted Binance endpoints); zero `"fs_write"`, `"read_rpc_post"`, or `"tx_sign"`.

## Verification
- Run: `go test -count=1 -race ./internal/venue/binance/...`
