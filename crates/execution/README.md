# Execution crate reference

`parangsae-execution` provides pure, deterministic execution state machines and signed read-only or cancel-all codecs. It forbids `unsafe` code and denies `clippy::float_arithmetic` and `clippy::cast_precision_loss`. It has no network socket, HTTP client, or `POST` order method in non-test builds. `crates/execution/tests/no_live_client.rs`, `#[cfg(test)]` gates, and `compile_fail` doctests in `crates/execution/src/demo/mod.rs` and `crates/execution/src/papi/mod.rs` enforce this boundary. `crates/execution/tests/source_guards.rs` also bans floats and `std::env` reads in `src/`.

## Shared signing (`signing`)

`crates/execution/src/signing.rs` provides pure RFC 2104 HMAC-SHA256 signing (`hmac_sha256` and `hmac_sha256_hex`) and API-key validation helpers shared by `demo` and `papi`. The module operates on byte slices only and performs no network, filesystem, clock, or environment access.

## Offline paper execution (`PaperEngine`)

`PaperEngine` routes scripted order data through `RiskGate`, private approval consumption, the order lifecycle, and `sim::Ledger`. The engine owns all four states and keys tracked orders by `ClientOrderId` (`BTreeMap<ClientOrderId, TrackedOrder>`). Its public API accepts `PaperCommand` values and returns copied outcomes and snapshots.

## Session contract

Configure a session with the symbol, flat initial cash, matching initial equity, and a causal initial mark. Also pass injected monotonic and UTC clocks, explicit costs, risk limits, and execution bounds. Initial equity remains the session loss anchor. Limits and costs stay frozen for that session. There is no automatic reset or day rollover.

Active paper valuation requires event, availability, and receipt timestamps at or before the decision time. Initial and command marks are checked before constructing authority or computing equity. Availability is checked first with `RiskError::FutureMark`. A later event returns `PaperError::FutureMarkEvent`, and a later receipt returns `PaperError::FutureMarkReceipt`. Command refusal latches once and preserves existing economic state and reservations. Normally delayed marks are usable after receipt. No ordering between the three source clocks is imposed, and their values stay unchanged. This boundary applies to active paper inputs, while historical research tape visibility remains separate.

Every admitted command mark is an independent portfolio observation, including an exact receipt replay, an existing plan, or a stale resume request. A duplicate fill changes no economics, though its fresh valuation can still latch session loss or notional risk. A later recovered mark cannot clear a recorded session loss.

The first scope supports one `BTCUSDT` market-order stream:

- `Plan` creates an opaque approval and a reservation.
- `Dispatch` consumes that approval through a fresh risk check. Client order intent and attempt stay lossless, and the attempt must fit the configured budget.
- Cancellation before dispatch releases the unsent reservation through an atomic checked terminal update.

`Deliver` accepts scripted paper acknowledgments, priced fills, and terminal reports for dispatched orders. Fill reference prices receive the configured slippage and taker fee once. The engine prepares lifecycle, ledger, and risk candidates before committing economic changes. A complete identical fill identity is an ingress no-op. A changed payload under that identity halts the engine without changing recorded economics. Receipt identity includes the complete `ClientOrderId` and fill ID. Original event and availability times remain significant, so later receipt-time provenance does not create another fill.

Cancellation confirmation retains any unresolved reservation so `RaceFill` can still account for a late fill on a canceled order. A complete terminal cut must name every priced receipt and match cumulative quantity before residual exposure is released. A definitive paper rejection releases its unfilled reservation.

Timeout creates `Unknown` state, unknown exposure, and a halt. A terminal recovery cut must supply complete priced receipts because cumulative quantity alone cannot invent price, fee, or cash. `ReconcilePortfolio` compares the engine's tracked orders and ledger against `RiskGate`. `Resume` must carry the caller's explicitly observed `expected_epoch`. A stale value returns `EpochMismatch` without resuming, even after a fresh matching reconciliation. The journal codec refuses empty resume records. Session loss remains latched.

Every lifecycle result of `Unknown` commits the matching risk reservation phase and halt before publishing the lifecycle result. This rule includes cancellation denial before any acknowledgment or fill. Earlier approvals become stale, and new exposure-increasing plans stay blocked until complete reconciliation and explicit resume. Cancel denial after an acknowledgment or partial fill keeps its existing known state and reservation.

The current lifecycle forbids late fills from `Expired`. A terminal `Expired` cut with unaccounted priced receipts returns `PaperError::ExpiredReceiptRecoveryUnsupported`, retains conservative exposure, and halts. Extending this boundary requires a lifecycle specification change. Existing known receipts can finalize an `Expired` cut.

`ReconcilePortfolio` refuses terminal lifecycle orders that lack a complete finalized cut or a definitive local refusal. An unsupported `Expired` recovery cannot use `ReconcilePortfolio` and `Resume` to discard its outstanding reservation.

`Limits.capacity` bounds retained order identities, receipts, terminal evidence, and settlement batches. A terminal batch needs capacity for every new receipt plus its terminal entry. Exact known replays remain possible at full receipt retention. The engine never evicts evidence to admit another event.

## Durable replay

`backtest::offline_replay::OfflineReplay` calls `fsync` on typed ingress records before applying them. Recovery rebuilds real approvals and reservations by replaying the initial session and inputs at their original injected times. The journal serializes order data and never serializes an approval credential. Continuation verifies the exact frozen session and durable input prefix.

Each frame is limited to 1 MiB. A journal holds at most 64 MiB and 16,384 records, including its session header. Recovery discards an incomplete final frame. A complete damaged, out-of-order, or schema-invalid record prevents recovery. An uncertain append poisons its handle until reopening. One process must own a journal because the format has no cross-process lock. This scope covers process restart under the same engine protocol and provides no power-loss or multi-writer proof.

Run the synthetic fixture from the repository root:

```bash
cargo run --locked -p parangsae-backtest --bin paper_replay -- \
	run fixtures/backtest/paper-replay/full-fill.json /tmp/parangsae-paper.journal \
	--stop-after 4
cargo run --locked -p parangsae-backtest --bin paper_replay -- \
	resume fixtures/backtest/paper-replay/full-fill.json /tmp/parangsae-paper.journal
```

The sample starts at 10,000 USDT and buys 0.004 BTC at a 30,000 USDT reference price with 5 bps fees and 2 bps slippage. Final cash is 9,879.915988 USDT and fees are 0.060012 USDT. This engineering fixture supplies no strategy research, funding settlements, or operational market data.

## Evidence

[`specs/features/paper_replay.feature`](../../specs/features/paper_replay.feature) tests accounting, partial and duplicate fills, conflicting evidence, delayed delivery, cancellation races, `Unknown`, approval expiry, halt epochs, session loss, and restart equivalence. Native tests also cover pre-application journal commit, torn-frame recovery, complete corruption refusal, attempt binding, capacity bounds, and the `Expired` boundary.

The Risk and `OrderLifecycle` TLA+ models supply bounded model evidence. They do not prove this complete engine, arbitrary batches, or filesystem effects. Kani proof checks cover arithmetic, while native engine, Gherkin, and journal tests cover their stated runtime observations. Execution source guards refuse network clients, floats, and environment reads.

## Single-symbol isolated carry (`carry::CarryEngine`)

`crates/execution/src/carry/` implements single-symbol C1 positive-funding carry execution against `parangsae_sim::carry::CarryLedger` with explicit close preflight and safety-halt evidence retention.

## Multi-symbol Portfolio Margin carry (`pm_carry`)

`crates/execution/src/pm_carry/` implements two-leg sliced Maker-Taker execution (`PmCarryEngine` and per-symbol `PmSliceFsm`) bound to `PmRiskGate`, `PmCarryLedger`, and `PmUniverse`:

- Each slice rests one USD-M post-only maker order and hedges each perp fill with a Cross Margin spot IOC order. A missed hedge retries inside a bounded window. If retries fail, the engine auto-flattens the unhedged perp delta and latches `HaltEpoch`.
- Every perp order, including auto-flatten, spends a single-use `PmApprovedSlice` from `PmRiskGate`.
- `PmCarryEngine::on_interest_hours` charges negative-USDT sub-wallet borrow interest through `PmCarryLedger::accrue_subwallet_interest`.
- `PmCarryEngine::operator_reset` refuses reset when any symbol has non-zero `unhedged_qty` (`PmExecError::UnhedgedExposure`) or an open resting maker order (`PmExecError::Risk(PmRiskError::ResetUnsafe)`).
- `PmCarryEngine::export_trace_jsonl` emits `PmTraceEvent` lines checked against `specs/tla/execution/PmCarrySliceTrace.tla`. Read [the PM carry TLA+ reference](../../specs/tla/execution/README-pm-carry.md) and `crates/execution/tests/pm_carry_dst.rs`.

## Portfolio Margin `/papi/v1` shadow codec and runner (`papi`)

`crates/execution/src/papi/` provides pure signing, parsing, reconciliation, alert formatting, and binary WAL framing for Shadow Live with no network calls:

- **Signed requests (`codec`).** `PapiMethod` exposes `GET` queries (`sign_get_account`, `sign_get_balance`, and `sign_get_um_position_risk`) and `DELETE` cancel-all calls (`sign_cancel_all_um_open_orders` and `sign_cancel_all_margin_open_orders`). No `POST` variant exists in non-test builds.
- **Zero-margin `uniMMR` normalization (`parse_papi_account`).** When `accountMaintMargin` is zero, `uniMMR` values of `None`, `""`, `"0"`, or `"99999999"` normalize to `uni_mmr_bps = None`. When `accountMaintMargin` is positive, missing values or values at or above `99999999` fail with `PapiCodecError::InvalidField("uniMMR")`.
- **API key restriction guard (`parse_api_restrictions`).** `parse_api_restrictions` parses `GET /sapi/v1/account/apiRestrictions` into `PapiApiRestrictions`. `PapiApiRestrictions::assert_shadow_safe(require_read_only)` refuses withdrawals, unrestricted IPs, disabled reading, transfers, and live trading flags (`enableSpotAndMarginTrading`, `enableFutures`, and `enablePortfolioMarginTrading`) when `require_read_only` is `true`.
- **Reconciliation and runner (`reconcile`, `shadow`).** `reconcile_account` compares remote account, balance, and position snapshots against `PmCarryLedger` and emits `ReconciliationVerdict::Clean` or `ReconciliationVerdict::Mismatch`. `PmShadowRunner` tracks heartbeats (`DEFAULT_HEARTBEAT_TIMEOUT_US = 15_000_000`) and replays `ShadowJournalRecord` slices (`replay_records`). `OpsAlert` formats Telegram and Slack JSON (`to_telegram_json` and `to_slack_json`). `encode_shadow_frame` and `decode_shadow_frames` encode and decode binary `PMS1` WAL bytes without disk access.
- **Scope boundary.** `crates/execution` contains library types only. No compiled network daemon binary exists in this repository. Read the [PM shadow live operations runbook](../../docs/ops/pm-shadow-live-runbook.md) for deployment boundaries.
