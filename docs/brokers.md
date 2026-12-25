# Brokers and live safety

## Phase 1 (PR 1b) Status

In Phase 1 (`PR 1b`), `parangsae` focuses on research, Parquet ingestion, and `Court` `v2` verification:

- **`internal/venue/kis` is read-only (`"market_net"` only).** `QuoteClient` (`FetchDailyDualOHLCV`, `FetchSymbolMeta`, `CredentialStatus`) serves `parangsae collect --kis` over [internal/venue/venuehttp](../internal/venue/venuehttp/README.md) and [internal/secrets](../internal/secrets/README.md), using live quote credentials (`KIS_LIVE_APP_KEY`, `KIS_LIVE_APP_SECRET`) with `QuoteOnlyTransport` blocking every non-quotation endpoint. See [`internal/venue/kis/README.md`](../internal/venue/kis/README.md).
- **`parangsae live` is a CLI stub.** Invoking `parangsae live --help` prints usage and exits `0`; any live execution flags or trailing arguments exit `2` pending Phase 2a (`internal/execution` `Realm` isolation, `WAL-First`, and KIS/Binance order adapters).
- **Binance historical data (`internal/ingest/binancevision`).** Binance Vision spot klines, USD-M funding rates, and mark/index CSVs are supported in `parangsae import` (`binance-kline`, `binance-funding`, `binance-mark-index`) for multi-currency and linear Perp backtesting and `court` evaluation.

## Credentials and Signing Keys (`internal/secrets`)

`internal/secrets` is the sole module granted the `"env"` effect in `spec/arch/policy.json`. Set API credentials in environment variables or in `~/.config/parangsae/secrets.env` with file mode `0600` (`PARANGSAE_SECRETS_FILE` overrides the path; symlink and wide-mode files are refused fail-closed via TOCTOU-free `Lstat` + `f.Stat()` + `os.SameFile`). See [`.env.example`](../.env.example).

```bash
./parangsae collect --check-creds
```

This prints non-secret presence diagnostics (`opendart`, `kis_paper`, `kis_live` with `app_key`, `app_secret`, `account_no`, and optional `prod_code`) without revealing secret values.

For canonical `--unlock-holdout` runs that issue Ed25519-signed `PROVEN_VALID` receipts, `internal/secrets` loads the `0600` local signing seed from `PARANGSAE_SIGNING_KEY_FILE` or `~/.config/parangsae/receipt_signing.key` (matched against the embedded keyring in `internal/forward/keys/court_pubkeys.json`). Development runs, `--scratch-trial-log`, and CI do not require a signing key.

## Planned Live Execution Architecture (Phase 2a–3b)

When live trading lands in Phase 2a–3b (`internal/execution` and `internal/venue/{kis,binance,hyperliquid}`), execution uses the same deterministic `internal/runtime.Step` reducer and enforces:

1. **Physical `Realm` isolation (`0700`).** Every `(Env, VenueID, AccountID)` account keeps an isolated WAL, lock, and state directory under `./.parangsae_data/realms/<env>/<venue>/<account>/`.
2. **`WAL-First` & Dual-Protocol FSM.** Every order intent writes and `fsync`s `PRE_SUBMIT` to the WAL before network dispatch, governed by the 170-cell `OrderBookProtocol` ([`transitions_orderbook.json`](../internal/runtime/testdata/transitions_orderbook.json)) and 228-cell `OnChainCLOBProtocol` ([`transitions_onchain_clob.json`](../internal/runtime/testdata/transitions_onchain_clob.json)).
3. **Ed25519 `PROVEN_VALID` Receipt Gate.** `--mode=live` requires `--confirm-live`, explicit notional/daily-loss limits, and an Ed25519-verified `PROVEN_VALID` `SignedReceiptV2` matching `court_code_version`, `strategy_code_sha256`, `asset_spec_code_sha256`, `canonical_spec_sha256`, universe/cost floors, and capital bounds (`--allow-unverified` is permanently removed).
4. **KIS Multi-Sleeve & Cross-Realm Risk Coordinator.** KIS `MarginCashOnly` accounts isolate sleeves via `--sleeves-config` with cross-sleeve opposite-order guards; Phase 2b adds `--hedge-group-config` for cross-exchange spot/perp hedging.

See the [command-line reference](../cmd/parangsae/README.md) for current Phase 1 CLI flags and exit codes.
