# parangsae Production Blueprint: Multi-Symbol Portfolio Margin Funding Carry

This document records the settled architecture, risk policy, verification tiers, and milestone plan for bringing `parangsae` from an offline research prototype to live profitable operation on Binance Portfolio Margin (`/papi/v1`).

All live-trading gates, API keys, and mainnet orders remain behind explicit human approval per `AGENTS.md` principle 12.

## 1. Settled Targets and Constraints

| Dimension | Decision |
| --- | --- |
| Initial capital | 10M to 50M KRW (staged after 1M to 3M KRW canary) |
| Performance & risk target | 15% to 30% net APR, Sharpe >= 1.5, MDD <= 5% to 10%, low leverage |
| Strategy scope | Positive-funding carry only (Cross Margin spot long + USD-M perp short; no spot borrowing short) |
| Symbol universe | 3 to 5 large-cap whitelist (`BTCUSDT`, `ETHUSDT`, `SOLUSDT` plus 1 to 2 liquid high-collateral symbols), per-symbol cap 35% to 40% |
| Venue & margin | Binance Standard Portfolio Margin (`/papi/v1`), shared spot collateral, 10% to 15% USDT interest buffer, `uniMMR` guard |
| Execution style | Sliced Maker-Taker hedge (USD-M Post-Only maker first, immediate Cross Margin spot IOC/market hedge, BNB fee discount, ~18 to 22 bps round-trip target) |
| Entry & exit | Hysteresis entry when expected funding clears round-trip cost; unwind to USDT on persistent negative funding (avoid high-turnover rotation) |
| Verification policy | Tiered: Rust capability types + TLA+ trace validation + seeded DST for money/risk/2-leg execution core; freeze new `spec/sgd/` codegen expansion; fast integration/replay tests for I/O adapters and backtests; keep core `xtask` safety fitness checks |
| Failure & kill switches | On spot hedge failure: retry up to 3 times within 2 to 3 seconds, then auto-flatten that perp slice and latch `HaltEpoch` (manual reset required). `uniMMR` <= 2.5 delever / <= 1.8 emergency close. Drawdown >= 4% halt new + halve / >= 6% full unwind + halt. Watchdog and startup cancel all open orders (`/papi/v1/um/allOpenOrders`, `/papi/v1/margin/allOpenOrders`). |
| Rollout ladder | Multi-symbol PM backtest (Dev + one-shot Holdout) -> Shadow Live (1 to 2 weeks) -> Canary live account (1M to 3M KRW, 2 to 4 weeks) -> Staged capital ramp |
| Hosting & ops | Personal Linux host + static IP/VPN + systemd watchdog + Telegram/Slack alerts + withdrawal-disabled API key |

## 2. Milestones

### Milestone 1: Multi-Symbol PM Backtest and Empirical Validation
1. **M1-1 (`crates/sim/src/pm_carry.rs`):** Fixed-point (`SCALE = 10^8`, no `f64`) multi-symbol Portfolio Margin ledger (`PmCarryLedger`) with per-symbol collateral ratios, `uniMMR`, negative-USDT borrow interest, Maker-Taker fills, and funding settlement.
2. **M1-2 (Multi-Symbol Ingestion and Instrument Rules):** Backfill `spot-kline`, `um-kline`, `mark-price-kline`, and `funding-rate` for `BTCUSDT`, `ETHUSDT`, `SOLUSDT`, and candidate symbols via `parangsae-collect --symbol`; generalize `crates/core/src/instrument_spec` beyond `BTCUSDT`.
3. **M1-3 (Multi-Symbol PM Simulator and Preregistration):** Add hysteresis entry/exit, 35% to 40% symbol cap, 10% to 15% USDT buffer, Maker-Taker fee model, and negative-USDT interest to backtest; freeze preregistration in `research/prereg/`.
4. **M1-4 (Promotion Gate):** Run Dev OOS (`2020-12-18..2025-09-30`) with `trials.jsonl` DSR accounting, then one-shot Holdout (`2025-10-01..present`). Gate: net Sharpe >= 1.5, MDD <= 5%, positive net return in low-funding regimes.

### Milestone 2: Two-Leg Slice Execution Core and Seeded DST
1. Implement sliced Perp Maker -> Spot IOC hedge -> bounded retry -> auto-flatten -> `HaltEpoch` state machine.
2. Implement `PmRiskGate` enforcing `uniMMR` (2.5 / 1.8), drawdown (4% / 6%), symbol caps, and affine `ApprovedOrder` consumption.
3. Build seeded deterministic simulation harness (partial fills, delayed acks, hedge failure, 3-day `VPurge`, crash/WAL replay) and wire TLC trace validation.

### Milestone 3: Binance `/papi/v1` Adapter and Shadow Live (1 to 2 Weeks)
1. Isolate live network I/O behind the single `network_order_submit` boundary in `ArchitecturePolicy.tla`.
2. Run read-only Shadow Live on the personal Linux host (+ static IP/VPN) for 1 to 2 weeks to measure real spreads, maker fill probability, `uniMMR` parity, geo-IP status (HTTP 451 absence), and watchdog reconnect recovery.

### Milestone 4: Live Canary (1M to 3M KRW, 2 to 4 Weeks)
1. Enable live order routing only after explicit human approval with IP-whitelisted, withdrawal-disabled credentials.
2. Verify full cycle (entry -> 8h funding settlement -> negative-USDT buffer -> restart recovery -> exit) with zero reconciliation drift and realized round-trip costs within the 18 to 22 bps envelope.

### Milestone 5: Staged Ramp and Production Operations
1. Ramp capital in 2-week steps (10M -> 30M -> 50M KRW) subject to zero reconciliation drift and zero unhedged incidents.
2. Automate weekly telemetry reports (net APR, fee drag, min `uniMMR`, USDT borrow interest, reconnect count).
