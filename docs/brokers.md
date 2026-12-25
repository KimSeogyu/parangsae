# Brokers and live safety

## Phase 2a–3b Live Execution & Venue Adapters

`parangsae` drives paper (`--mode=paper`) and production (`--mode=live`) execution through `internal/execution` (`RunLiveSingleRealm`, `RunLiveMultiSleeve`, `RunEmergencyFlatten`), sharing the same deterministic `internal/runtime.Step` reducer used in backtests and court runs:

- **Cross-Realm Hedge Groups (`--hedge-group-config`, Phase 2b).** `RunLiveHedgeGroup` and `DissolveHedgeGroup` coordinate multi-`Realm` Spot+Perp hedge groups in a single process with `group.wal.jsonl`, `hedge_group.ref` bindings, and the Cross-Realm Risk Coordinator.

- **Korea Investment & Securities (`internal/venue/kis`).** Provides both the read-only `QuoteClient` (for `parangsae collect --kis`) and the live/paper `Client` implementing `execution.ExecutionPort` and `execution.FeedEventSource` over [internal/venue/venuehttp](../internal/venue/venuehttp/README.md) and [internal/secrets](../internal/secrets/README.md). Supports single-sleeve and KIS `MarginCashOnly` multi-sleeve execution (`--sleeves-config`), `CTRP6548R` live downtime ledger reconciliation (with T+2 snapshot synthesis in `EnvPaper`), and optional OpenDART live filing polling ([`internal/ingest/opendart/README.md`](../internal/ingest/opendart/README.md), `opendart/live_feed.go`) multiplexed when `--detail-ty` is set. See [`internal/venue/kis/README.md`](../internal/venue/kis/README.md).
- **Binance Spot & USD-M Perpetuals (`internal/venue/binance`).** Implements `execution.ExecutionPort`, `execution.FeedEventSource`, and USD-M Futures `execution.ScheduleCancelPort` (`POST /fapi/v1/countdownCancelAll`) over REST and `github.com/coder/websocket`. Spot uses signed WS API `userDataStream.subscribe` (`ws-api/v3`); USD-M Futures manages `listenKey` `30m` keepalives; market streams handle `U`/`u` L2 depth sequence-gap resynchronization and `markPriceKlines` + `indexPriceKlines` backfill. See [`internal/venue/binance/README.md`](../internal/venue/binance/README.md).
- **Hyperliquid L1 & HIP-3 Perpetuals (`internal/venue/hyperliquid`, Phase 3b).** Implements `execution.ExecutionPort`, `execution.SignedOrderPort`, `execution.ServerTimePort`, and `execution.FeedEventSource` under `OnChainCLOBProtocol` (`tx_sign` sole owner). Uses pure-Go canonical msgpack + Phantom Agent EIP-712 agent-key signing (`secp256k1/v4` + `x/crypto/sha3`), directional 5-significant-figure + `(6 - szDecimals)` quantization, `/info` routing via `venuehttp.PostReadRPC`, cross-margin collateral (`accountValue - sum(cross unrealizedPnl)`), HIP-3 `dex:asset` isolated markets (`internal/hlmargin`), monotonic nonce serialization (`[est-48h, +24h]`), `30s` remote clock-drift halt, mandatory `expiresAfter`, and `10`/UTC-day `scheduleCancel` dead-man's switch. See [`internal/venue/hyperliquid/README.md`](../internal/venue/hyperliquid/README.md).
- **Historical Ingestion (`internal/ingest/*`).** `parangsae import` and `parangsae collect` write Parquet manifests (`manifest.json` + `partitions/`) for KRX, US, Binance Spot/Perp, and Hyperliquid/tokenized-equity datasets.

## Live Safety Gates (`internal/execution`)

See [`internal/execution/README.md`](../internal/execution/README.md) for full implementation invariants:

1. **Physical `Realm` isolation (`0700`).** Every `(Env, VenueID, AccountID)` account keeps an isolated WAL, snapshot, `realm.lock`, and UID-checked `realm.sock` IPC listener (`peercred_{linux,darwin}.go`) under `./.parangsae_data/realms/<env>/<venue>/<account>/`, plus pre-submit disk-free checks (`diskfree_{linux,darwin}.go`).
2. **`WAL-First` & `C0 -> C1 -> C2` compaction.** Every risk-increasing order writes and `fsync`s `PRE_SUBMIT` (CRC32C framed JSONL) before network dispatch; crash recovery runs Step 1 (WAL replay) -> Step 2 (unknown order / downtime ledger / balance / position reconciliation) -> Step 3 (warmup backfill before opening the order gate).
3. **Ed25519 `PROVEN_VALID` receipt & `--confirm-live` gate.** `--mode=live` requires `--confirm-live`, explicit `--max-order-notional`, `--max-daily-loss`, `--reporting-currency`, and an Ed25519-verified `PROVEN_VALID` `SignedReceiptV2` matching `court_code_version`, `strategy_code_sha256`, `asset_spec_code_sha256`, `canonical_spec_sha256`, universe/cost floors (`ReconcileLiveSpecs`), and capital bounds (`--allow-unverified` is permanently removed).
4. **Dual-protocol order FSM & kill-switches.** Order transitions follow the 170-cell `OrderBookProtocol` ([`transitions_orderbook.json`](../internal/runtime/testdata/transitions_orderbook.json)) and 228-cell `OnChainCLOBProtocol` ([`transitions_onchain_clob.json`](../internal/runtime/testdata/transitions_onchain_clob.json)) tables, guarded by MTM daily-loss, feed-staleness, and `ScheduleCancelPort` kill-switches.
5. **Multi-`Realm` Hedge Groups (`--hedge-group-config`, `--dissolve`, Phase 2b).** Coordinates Spot+Perp or cross-exchange hedge legs in one process owning `group.wal.jsonl`, `hedge_group.ref` member locks (refusing standalone `live` or single-realm offline `emergency-flatten` on bound members), atomic multi-leg batch `PRE_SUBMIT`, `knownBaseFeeDust` imbalance tracking, `min_free_margin` deleveraging, `CoordGuardedWait` -> `CoordNeutralizing` / `CoordEscalated` recovery, and `--dissolve` flat-state unbinding.
6. **Emergency flatten (`parangsae emergency-flatten`).** Executes `--reduce-only` cancellation and tick-quantized IOC limit flattening via online `realm.sock` IPC or offline WAL/broker recovery (`--force-venue-state`), including full multi-realm group flattening when `--hedge-group-config` is supplied.

## Credentials and Signing Keys (`internal/secrets`)

`internal/secrets` is the sole module granted the `"env"` effect in `spec/arch/policy.json`. Set API credentials in environment variables or in `~/.config/parangsae/secrets.env` with file mode `0600` (`PARANGSAE_SECRETS_FILE` overrides the path; symlink and wide-mode files are refused fail-closed via TOCTOU-free `Lstat` + `f.Stat()` + `os.SameFile`). See [`.env.example`](../.env.example).

Multi-`Realm` credentials are resolved per `(Env, VenueID, AccountID)` and `MarketType` via `Store.ResolveVenueCreds` without silent cross-env or cross-account fallbacks:

- **KIS (`KRX`)**: `KIS_{PAPER|LIVE}_{APP_KEY,APP_SECRET,ACCOUNT_NO,PROD_CODE}` for `default`, or `KIS_{PAPER|LIVE}_<ACC>_*` for named accounts.
- **Binance (`BINANCE`)**: `BINANCE_{PAPER|LIVE}_{SPOT|PERP}_{API_KEY,API_SECRET}` (with single-market fallback `BINANCE_{PAPER|LIVE}_{API_KEY,API_SECRET}`) for `default`, or `BINANCE_{PAPER|LIVE}_ACC_<ACC>_{API_KEY,API_SECRET}` for named accounts.
- **Hyperliquid (`HYPERLIQUID`)**: `HYPERLIQUID_{PAPER|LIVE}_{AGENT_PRIVATE_KEY,ACCOUNT_ADDRESS}` (+ optional `VAULT_ADDRESS`) for `default`, or `HYPERLIQUID_{PAPER|LIVE}_<ACC>_*` for named accounts.
- **OpenDART**: `OPENDART_API_KEY`.

```bash
./parangsae collect --check-creds
```

This prints non-secret presence diagnostics (`opendart`, `kis_paper`, `kis_live` with `app_key`, `app_secret`, `account_no`, and optional `prod_code`) without revealing secret values.

For canonical `--unlock-holdout` runs that issue Ed25519-signed `PROVEN_VALID` receipts, `internal/secrets` loads the `0600` local signing seed from `PARANGSAE_SIGNING_KEY_FILE` or `~/.config/parangsae/receipt_signing.key` (matched against the embedded keyring in `internal/forward/keys/court_pubkeys.json`). Development runs, `--scratch-trial-log`, and CI do not require a signing key.

See the [command-line reference](../cmd/parangsae/README.md) for all `live` and `emergency-flatten` flags and exit codes.
