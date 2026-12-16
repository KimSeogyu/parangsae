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
| Failure and kill switches | On spot hedge failure, retry up to 3 times within 2 to 3 seconds, then auto-flatten that perp slice and latch `HaltEpoch` (manual `operator_reset` required). `PmRiskMode` has 3 states (`Normal`, `DeleverOnly`, `Halted(PmHaltCause)`). `uniMMR` <= 2.5 triggers `DeleverOnly` and `uniMMR` <= 1.8 latches `Halted`. Drawdown >= 4% triggers `DeleverOnly` and >= 6% latches `Halted`. Watchdog and startup cancel all open orders (`DELETE /papi/v1/um/allOpenOrders`, `DELETE /papi/v1/margin/allOpenOrders`). |
| Rollout ladder | Multi-symbol PM backtest (Dev + one-shot Holdout) -> Shadow Live (1 to 2 weeks) -> Canary live account (1M to 3M KRW, 2 to 4 weeks) -> Staged capital ramp |
| Hosting & ops | Personal Linux host + static IP/VPN + systemd watchdog + Telegram/Slack alerts + withdrawal-disabled API key |

## 2. Milestones and current status (2026-12-16)

Core Waves 1 to 3 landed in PR `#46` (`a0c1ce6`), guardrail commits (`a74a615` to `ec48352`), and the public-feed paper runner `pm_paper_live` (`crates/backtest/src/bin/pm_paper_live.rs`, PR `#49`). No signed `/papi/v1` host daemon (`parangsae-pm-shadow`) or live order submission path (`POST`) exists in this repository yet.

### Milestone 1. Multi-symbol PM backtest and empirical validation
1. **M1-1 (`crates/sim/src/pm_carry.rs`, implemented).** Fixed-point (`SCALE = 10^8`, no `f64`) multi-symbol Portfolio Margin ledger (`PmCarryLedger`) with per-symbol collateral ratios, `uniMMR`, sub-wallet negative-USDT borrow interest (`accrue_subwallet_interest`), Maker-Taker fills, and funding settlement.
2. **M1-2 (Multi-symbol ingestion and universe rules, implemented for 2023-2025 Dev; 2020-2023 cleanup pending).** Added repeatable `--symbol` and `--monthly-only` flags plus kline gap verification to `parangsae-collect`, and added `crates/core/src/pm_universe.rs` (`PmUniverse`, leaving `crates/core/src/instrument_spec/` `BTCUSDT_RULES` untouched). Backfilled `BTCUSDT`, `ETHUSDT`, and `SOLUSDT` into `./data`: `2023-04-01..2025-09-30` verified cleanly (`360/360` monthly archives, 3 allowlisted 2024-08-12 `mark-price-kline` gaps), while `2020-12-18..2023-03-31` still has unpatched historical anomalies logged in `docs/data/pm1-dev-2023-2025-evaluation.md`.
3. **M1-3 (Multi-symbol PM simulator and draft preregistration, implemented; protocol freeze pending).** Added `crates/backtest/src/pm_carry/` and `pm_carry_batch` with hysteresis entry/exit, equal-slot allocation, 35% symbol cap, 15% USDT buffer, Maker-Taker fee model, sub-wallet interest, and machine-checked `PmGateVerdict` (`PmBacktestReport::evaluate_gates`). Draft preregistration lives at `research/prereg/2026-12-16-pm-multisymbol-carry.md` (unfrozen pre-outcome snapshot; a revised `-r2` protocol is required before Holdout).
4. **M1-4 (Promotion gate, Dev `PASS` achieved under Auto-Repay; revised prereg freeze and Holdout pending).** After wiring `PmCarryLedger::auto_repay_subwallets()` (Binance PM Auto-Repay), VIP 0 `1,000 USDT` realized-wallet Headline rules, and `min_entry_basis_bps >= 0` parity across `sim.rs` and `paper.rs`, `k=0.35, p=6, H=72` passed all Dev Headline gates on `2023-05-01..2025-09-30` (`20,000 USDT`, `+15.53%` net APR, Sharpe `8.61`, daily MDD `0.57%`, LowF `+82 bps`, DSR `1.000` at `N=28`, Stress `+7.61%`; see `docs/data/pm1-dev-2023-2025-evaluation.md` section 6). Freezing a revised `-r2` preregistration and explicit human approval are still required before opening one-shot Holdout (`2025-10-01..present`).

### Milestone 2. Two-leg slice execution core and seeded DST (implemented)
1. Implemented sliced Perp Maker to Spot IOC hedge with bounded retry, auto-flatten, and `HaltEpoch` state machine in `crates/execution/src/pm_carry/` (`PmCarryEngine`, `PmSliceFsm`).
2. Implemented `PmRiskGate` in `crates/risk/src/pm_gate.rs` enforcing `uniMMR` (2.5 / 1.8), drawdown (4% / 6%), symbol caps, USDT buffer, and affine `PmApprovedSlice` consumption.
3. Built seeded deterministic simulation tests (`crates/execution/tests/pm_carry_dst.rs`) and wired TLC trace validation (`specs/tla/execution/PmCarrySlice.tla`, `PmCarrySliceTrace.tla`, `pm-trace-check.sh`).

### Milestone 3. Binance `/papi/v1` adapter and Shadow Live (library + public-feed paper runner implemented, signed `/papi/v1` host daemon pending)
1. Implemented pure `/papi/v1` read-only and cancel-all codec, zero-margin `uniMMR` `"99999999"` normalization, `parse_api_restrictions` (`assert_shadow_safe`), `reconcile_account`, `PmShadowRunner`, and binary `PMS1` WAL framing in `crates/execution/src/papi/`.
2. Implemented public-market paper trading binary `pm_paper_live` (`crates/backtest/src/bin/pm_paper_live.rs`) with explicit strategy provenance (`--from-passing-report` requiring `PASS` or `--allow-unverified`), negative entry basis refusal (`--min-entry-basis-bps 0`), typed `EntryBlockReason`, strict-through maker simulation, and `PMS1` WAL persistence.
3. The remaining Milestone 3 work is to build the signed read-only `/papi/v1` host wrapper (`parangsae-pm-shadow`) after M1-4 produces a `PmGateVerdict::Pass` strategy, and run 1 to 2 weeks of Shadow Live on the personal Linux host.

### Milestone 4. Live Canary (1M to 3M KRW, 2 to 4 weeks, human-gated)
1. Enable live order routing only after explicit human approval per `AGENTS.md` principle 12 with IP-whitelisted, withdrawal-disabled credentials.
2. Verify a full cycle (entry, 8h funding settlement, sub-wallet USDT buffer, restart recovery, and exit) with zero reconciliation drift and realized round-trip costs within the 18 to 22 bps envelope.

### Milestone 5. Staged ramp and production operations (human-gated)
1. Ramp capital in 2-week steps (10M, 30M, and 50M KRW) subject to zero reconciliation drift and zero unhedged incidents.
2. Automate weekly telemetry reports (net APR, fee drag, minimum `uniMMR`, USDT borrow interest, and reconnect count).
