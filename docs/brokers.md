# Brokers, Execution Modes & Live Safety

All live and paper broker connectivity shares the exact same `10^8` fixed-point engine, `GuardedExecutor` WAL state machine, and startup reconciliation checks used in backtesting.

## 1. Execution Modes (`paper` | `live` | `sim`)

`parangsae` defaults to `paper` mode everywhere:

- **`paper`**: Routes orders to the venue's paper/sandbox/testnet API (`KIS VTS`, `Alpaca paper-api`, `IBKR paper`, `Binance Testnet`) through `GuardedExecutor` and a persistent WAL.
- **`sim`**: Reads live market quotes through a quote-only HTTP transport that physically refuses order submission, position, and account endpoints, while booking orders, fills, cash, and distributions into a local simulated account file (`--sim-account`).
- **`live`**: Dispatches real capital orders to production venue endpoints only when every safety gate passes.

## 2. Live Safety Gates (`execution.LiveSafetyFlags`)

To run in `ModeLive`, all of the following are mechanically enforced before any WAL mutation or network order submission:

1. **Explicit Live Acknowledgement**: `--confirm-live` must be set.
2. **Hard Per-Order & Daily-Loss Caps**: Positive `--max-order-krw` (or currency-specific `MaxOrderNotionalByCurrency` for `USD`/`USDT` venues) and positive `--max-daily-loss-krw`. Reduce-only exits remain permitted when daily-loss halt latches, while all new exposure is blocked.
3. **Proven Epistemic Receipt**: A `PROVEN_VALID` receipt (`--proven-receipt`) matching the strategy name, stream/data digests, court code version, run config, and an anchored row in the canonical `<repo>/research/prereg/trials.jsonl` (`--trial-log`). `DEV_PASS`, `UNCOUNTED_PASS` (`--scratch-trial-log`), and `AUDIT_PASS` (`TrackBetaAudit`) receipts are rejected unless `--allow-unverified` is explicitly passed.
4. **117-Cell WAL Idempotency**: Every order intent receives a deterministic `ClientOrderID`, is fsynced to the WAL (`orders.wal.jsonl`) before HTTP dispatch, and records `ApprovalEpoch`. Unacknowledged `Unknown` orders after network timeouts are reconciled via `QueryOrder` / `QueryUnattributedOrder` before retry, respecting `NotFoundAuthorityBound` across the 9-state x 13-event transition table (`internal/execution/testdata/transitions.json`).
5. **Startup Broker Reconciliation**: On startup, `GuardedExecutor.Reconcile` compares local persisted ledger state (`--ledger-state`, including `applied_fills` and `booked_loss_ticks` watermarks) against `FetchAccountState` (cash, multi-currency `CurrencyCash`, spot `Positions`, and `SignedPositions`) within `--cash-tolerance-krw`. Drift aborts startup before any order is sent. First-time initialization uses `--bootstrap-from-broker` only when `--ledger-state` does not yet exist and zero open broker orders exist. Halted WAL states persist across restarts until explicitly cleared by `--reset-halt` (`OperatorReset`).

## 3. Credential & Secret Isolation (`internal/secrets`)

`internal/secrets` is the sole module in the repository permitted the `"env"` effect (`spec/arch/policy.json`). Secret values are never logged, error-leaked, or committed to Git.

Store credentials in environment variables or `~/.config/parangsae/secrets.env` (must be a regular file with **`chmod 0600`**, overridable via `PARANGSAE_SECRETS_FILE`):

```bash
chmod 600 ~/.config/parangsae/secrets.env
```

Inspect non-secret credential presence without printing values:

```bash
./parangsae collect --check-creds
```

## 4. Supported Venue Adapters

### Korea Investment & Securities (`KIS` — KRX Equities & ETFs)
- **Markets**: `KRX_KOSPI`, `KRX_KOSDAQ`, `KRX_ETF` (whole-share quantities, KRX tick-grid alignment, `[09:00, 15:20)` KST regular-session gating, T+2 settlement).
- **Credentials**:
  - Paper (`openapivts.koreainvestment.com:29443`): `KIS_PAPER_APP_KEY`, `KIS_PAPER_APP_SECRET`, `KIS_PAPER_ACCOUNT_NO` (plus `OPENDART_API_KEY` for disclosure strategies).
  - Live (`openapi.koreainvestment.com:9443`): `KIS_LIVE_APP_KEY`, `KIS_LIVE_APP_SECRET`, `KIS_LIVE_ACCOUNT_NO`.
  - Quote-only `--mode=sim`: uses `kis.QuoteClient` (key + secret only, no account number).

### Alpaca (`US` Equities)
- **Markets**: `US` equities (supports fractional `10^8` shares, `OrderMarket`, `OrderLimit`, `OrderStop`, `OrderStopLimit`, `TIFDay`, `TIFGTC`, `TIFIOC`, `TIFMOO` / `opg`, `TIFMOC` / `cls`, `client_order_id` idempotency, `USD` `AccountState` reconciliation).
- **Endpoints**: Paper `https://paper-api.alpaca.markets`, Live `https://api.alpaca.markets`, Sim quote-only `https://data.alpaca.markets`.
- **Credentials**: `ALPACA_API_KEY`, `ALPACA_API_SECRET` (optional `ALPACA_BASE_URL`, `ALPACA_DATA_URL`).

### Interactive Brokers (`IBKR` — US Equities via Client Portal Web API)
- **Markets**: `US` equities via Client Portal Gateway / Web API (`cOID` = `ClientOrderID`, deterministic pre-approved warning reply handling, order status query, portfolio reconciliation, quote-only `ModeSim` restricted to `/v1/api/iserver/marketdata/*` and `/v1/api/trsrv/*`).
- **Credentials**: `IBKR_BASE_URL`, `IBKR_ACCOUNT_ID`, `IBKR_SESSION_COOKIE` / `IBKR_TOKEN`.

### Binance (`CryptoSpot` & `CryptoPerp` + WebSocket Feed)
- **Markets**: `MarketCryptoSpot` (`/api/v3/*`, testnet `https://testnet.binance.vision`) and `MarketCryptoPerp` USD-M perpetual futures (`/fapi/v1/*`, `/fapi/v2/*`, testnet `https://testnet.binancefuture.com`).
- **Execution & Feed**:
  - `newClientOrderId` mapping, `reduceOnly` on futures, `TIFDay`/`TIFGTC`/`TIFIOC`/`TIFFOK`, `recvWindow` sync, `-1007` timeout -> `Unknown` reconciliation, `-2013` not-found authority bound, and HTTP `418` rate-limit ban halt latching.
  - Pure-Go WebSocket market-data feed (`github.com/coder/websocket`) emitting `pit.TradeTick`, `pit.QuoteL1`, and `pit.OrderBookL2` (snapshot + buffered sequence-checked diff depth) as bitemporal `timeline.Fact` streams with automatic reconnect and snapshot resync.
- **Credentials**: `BINANCE_API_KEY` and `BINANCE_API_SECRET` (HMAC-SHA256) or `BINANCE_ED25519_PRIVATE_KEY` (Ed25519), optional `BINANCE_BASE_URL`, `BINANCE_FAPI_BASE_URL`.
