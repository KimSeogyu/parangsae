# Architecture

`parangsae` is one Go module structured into six acyclic Trust Tiers (`Tier 0`–`Tier 4` inside `internal/` plus `Tier 5` at the root facade, CLI, examples, benchmarks, and static verifier). [`spec/arch/policy.json`](../spec/arch/policy.json) declares which module may import which, and which may use floating point, filesystem writes, network I/O, environment variables, or sealed capabilities. `internal/archcheck` enforces these rules statically in `go test`.

```text
Tier 4: internal/ingest/* (incl. opendart/live_feed.go)  |  internal/venue/{kis,binance,hyperliquid,venuehttp}
           |
Tier 3: internal/execution (Realm, WAL-First, KillSwitch)  |  internal/storage/parquet (Parquet I/O)  |  internal/secrets (env, 0600 keys)
           |
Tier 2: internal/forward  ->  internal/eval  ->  internal/court  ->  internal/report
           |
Tier 1: internal/ledger (GLControl)  |  internal/event (+codec)  |  internal/signal  |  internal/runtime (Step/Run)
           |
Tier 0: internal/fixed (Int128 10^12)  |  internal/timeline (144 B Fact, Causal[T])  |  internal/spec (Registry, Calendars)
        + sibling Tier 0 (Phase 3a): internal/tokenizedspec  |  internal/hlmargin
           |
Tier 5: package parangsae (root facade ".")  |  cmd/parangsae (CLI)  |  examples  |  benchmarks  |  internal/archcheck
```

## Facts, time, and Parquet datasets

Every observation is an immutable `144 B` `timeline.Fact` with four timing/sequence fields:

- `SourceEvent`: when the event occurred at the source.
- `SourceAvailable`: when an observer could first know it.
- `LocalReceived`: when the local process recorded it.
- `IngestSeq`: monotonic ingestion sequence number.

Facts are sorted deterministically by `(SourceAvailable, FactKindPriority, SourceEvent, CanonicalInstrumentID, FactDiscriminator)` and stored in partitioned pure-Go Parquet datasets (`internal/storage/parquet`, `manifest.json` `schema_version: 2` + `partitions/<kind>/<YYYY-MM>.parquet`). A strategy never constructs or mutates raw future facts: `internal/runtime.Step` seals each observation into `timeline.Causal[T]` (`fact_seal`), and `internal/signal` emits derived quantized features via `SealDerived` (`causal_combinator`).

Holdout datasets (`split: "holdout"`) are opened only through `OpenHoldout` with a single-use `HoldoutUnlockToken` minted by `internal/court` (`holdout_mint`). Development runs (`split: "dev"`) never access holdout partitions.

## Money and double-entry accounting

Prices, quantities, cash, margin, and fees are `internal/fixed.Int128` integers at fixed scale `10^12` (`Scale = 1_000_000_000_000`). Packages on the money path forbid `float32`, `float64`, `complex*`, `unsafe`, and `reflect`. `float_allowed` is isolated to `.` (root facade), `benchmarks`, `examples`, `internal/court`, `internal/eval`, `internal/report`, and `internal/signal`.

`internal/ledger.GLControl` maintains a 24-bucket Chart of Accounts (`SettledCash`, `UnsettledCash`, `LockedCollateral`, `PositionInventory`, `PositionCost`, `ShortLiability`, `PerpLongNotional`, `PerpShortNotional`, `TradingClearing`, `FXTranslation`, `RoundingDust`, etc.) across arbitrary `Realm(Env, VenueID, AccountID)` accounts and assets. Every journal entry enforces O(1) double-entry conservation (`ΣDebit == ΣCredit`, `|RoundingDust| <= 1 ULP` per currency), supporting multi-currency FX conversion (`FXLookup`), KRX equities/ETFs, T+N settlement, 12 corporate actions (`101..112`), KRX short selling (requiring `LocateID`), and linear crypto perpetuals (`MarginCross` and `MarginIsolated`) with tiered `IM`/`MM` liquidation. Sibling Tier 0 extensions (`internal/tokenizedspec` for `AssetTokenizedEquity` pre-trade/ramp risk rules and `internal/hlmargin` for Hyperliquid `MarginCross`/`MarginIsolated` rules) inject `spec.AssetSpecProvider` policies bound by `asset_spec_code_sha256` without mutating `internal/spec` or Phase 1–2 `CourtCodeVersion`.

## Execution reducer, fills, and dual-protocol FSMs

`internal/runtime.Run` executes a deterministic 5-step loop over `internal/runtime.Step`:
1. Daily interest/borrow fee accrual, pre-open T+N settlement, and corporate-action mark rescaling.
2. Intraday/open fills (`2a`) and close mark alignment, MOC/short-maturity settlement, and margin liquidation (`2b`).
3. Market/funding/disclosure routing (`Step`) updating `PortfolioView` and causal horizon state.
4. `FactFlagDecisionBarrier` invoking `Strategy.OnDecision` and enforcing position risk trims.
5. `VenueMechanics` submitting or canceling orders (`FillDelayBars >= 1` for simulated bars).

- **Bars.** Orders fill on a bar opening after submission (`FillDelayBars >= 1`). `volume_cap` caps bar fills at `MaxParticipationBps` (10% by default); `etf_lp` (used only by default for KRX ETFs in `TrackBetaAudit`) has no fill size limit; see [the court rules](./court.md#fill-size-of-krx-etfs). KRX bar hygiene (`CheckKRXBarHygiene`) rejects off-grid, halted, delisted, unverified, and limit-locked auction fills.
- **Quotes and order books.** Orders walk opposite L1/L2 levels up to 20 levels (`BookMatcher`). Consumed depth stays consumed until a new quote, delta, or snapshot changes that level; older sequence numbers are rejected. `TIFDay` expires at session end; `TIFMOO`/`TIFMOC` are rejected on pure-book symbols. Longs are marked at best bid (or lower ask bound) and shorts at best ask (or higher bid bound).
- **Intraday bars.** `1m`, `5m`, `15m`, `1h`, and `1d` bars follow the same next-bar fill delay; see [the import format rules](./quickstart.md#4-import-other-formats).
- **Dual-protocol order FSMs.** Order lifecycle transitions are validated against 170-cell `OrderBookProtocol` ([`transitions_orderbook.json`](../internal/runtime/testdata/transitions_orderbook.json)) and 228-cell `OnChainCLOBProtocol` ([`transitions_onchain_clob.json`](../internal/runtime/testdata/transitions_onchain_clob.json)) transition matrices.

## Live Execution (`internal/execution`, Phase 2a–3b)

`internal/execution` executes the same `internal/runtime.Step` reducer in `RunModeOnline` (`parangsae live`) and `RunModeForensicReplay` (`OpenForensic`, `ReplayMultiSleeveForensic`, `ReplayMultiRealmForensic`):

- **Physical `Realm` isolation (`0700`).** Each `(Env, VenueID, AccountID)` account owns an isolated WAL, snapshot, `realm.lock`, and authenticated `realm.sock` IPC listener (`peercred_{linux,darwin}.go`) plus disk-free guard (`diskfree_{linux,darwin}.go`).
- **`WAL-First` & `C0 -> C1 -> C2` compaction.** Every risk-increasing order writes and `fsync`s `PRE_SUBMIT` (CRC32C framed JSONL) before network dispatch; periodic 3-phase compaction prunes 14-day windows and rotates 30-day gzip segments.
- **Step 1 -> 2 -> 3 startup recovery & kill-switches.** Startup replays WAL records, resolves unknown in-flight orders and downtime ledger events, warms up signal state via `FeedEventSource.BackfillRange`, and arms MTM daily-loss, feed-staleness, and `ScheduleCancelPort` / `OnChainCLOBTracker.PrepareScheduleCancel` kill-switches.
- **KIS multi-sleeve (`--sleeves-config`).** Shares a `MarginCashOnly` KRX account across isolated per-sleeve `RuntimeState`s and a passive `"SYSTEM"` sleeve under `SleeveGuard` and `PendingDispatchQueue`, maintaining `Σ(Sleeves + SYSTEM) == GLControl` to 0 ULP.
- **Multi-`Realm` Hedge Group Process & Cross-Realm Risk Coordinator (`--hedge-group-config`, Phase 2b).** Runs all member realms in a single process owning `coordinator.lock` -> sorted member `realm.lock`s, `hedge_group.ref` member bindings, every member's `realm.sock` endpoint, `group.wal.jsonl` (`PARANGSAE_GROUP_WAL_V2`), and atomic multi-leg batch `PRE_SUBMIT`. The 2-axis Coordinator (`entry_halted` ⊥ `CoordIdle..CoordEscalated`) executes `CoordGuardedWait` (bounded grace + REST reconciliation), `CoordDeleveraging` (`min_free_margin` proportional unwind), and `CoordNeutralizing` (pre-cancel barrier + `price_relax_steps` residual neutralization, accounting for `knownBaseFeeDust`), escalating unrecoverable states to `CoordEscalated`.
- **`OnChainCLOBProtocol` (`internal/execution/onchain_clob.go`, Phase 3b).** Drives Hyperliquid via `SignedOrderPort` (`StateSigned` / `StateCancelSigned` `PRE_SUBMIT` before `BroadcastSigned`), monotonic nonce serialization (`[est-48h, +24h]`), `30s` remote `ServerTimePort` clock-drift halt (`HaltClockDrift`), mandatory `expiresAfter = est + 5000ms`, `10`/UTC-day `scheduleCancel` cap persistence, and `WaitInflightExpired` drain during recovery and flatten.
- **Emergency flatten (`parangsae emergency-flatten`).** Flattens open positions (`--reduce-only`) via `realm.sock` IPC or offline WAL/broker recovery (`--force-venue-state`), including multi-realm groups via `--hedge-group-config`.

## What enforces the rules

| Rule | Enforced by |
| --- | --- |
| Trust Tier DAG, effects, capabilities, `float_allowed`, `no_clock_wall`, sealed `Causal[T]` | `internal/archcheck` with planted-violation tests against `spec/arch/policy.json` |
| Documentation links and `file.go:Symbol` source anchors | `internal/archcheck` (`TestRepoMarkdownLinksAndSourceAnchorsResolve`) |
| Order lifecycle (`OrderBookProtocol` 170 cells, `OnChainCLOBProtocol` 228 cells) | `internal/runtime` parity tests against [`transitions_orderbook.json`](../internal/runtime/testdata/transitions_orderbook.json) and [`transitions_onchain_clob.json`](../internal/runtime/testdata/transitions_onchain_clob.json) |
| Double-entry ledger balance (`|RoundingDust| <= 1 ULP`) | O(1) per-entry conservation in `internal/ledger.GLControl` & `FuzzDoubleEntryConservation` / `FuzzTwoTierDoubleEntryConservation` |
| `10^12` `Int128` fixed-point arithmetic | `FuzzInt128MulDivMatchesBigRat` & `FuzzInt128StringAndBinaryRoundTrip` |
| Trial log append-only integrity | `v1`/`v2` `prev_sha256` chain + embedded checkpoint in `internal/forward` and `./scripts/verify.sh trial-log` |
