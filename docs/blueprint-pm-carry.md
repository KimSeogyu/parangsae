# Production blueprint for multi-symbol Portfolio Margin funding carry

This document records the architecture, risk policy, verification tiers, and milestone plan for `parangsae` multi-symbol funding carry on Binance Portfolio Margin (`/papi/v1`).

All live-trading gates, API keys, and mainnet orders require explicit human approval per [AGENTS.md](../AGENTS.md) principle 12.

## Settled targets and constraints

These decisions govern capital limits, risk limits, execution behavior, and operational controls.

| Dimension | Decision |
| --- | --- |
| Initial capital | 10M to 50M KRW, staged after a 1M to 3M KRW canary |
| Performance and risk target | 15% to 30% net APR, Sharpe at least 1.5, MDD at most 5% to 10%, low leverage |
| Strategy scope | Positive-funding carry only (Cross Margin spot long and USD-M perpetual short, with no spot borrowing short) |
| Symbol universe | 3 to 5 large-cap symbols (`BTCUSDT`, `ETHUSDT`, `SOLUSDT`, plus 1 to 2 liquid high-collateral symbols) with a 35% to 40% per-symbol cap |
| Venue and margin | Binance Standard Portfolio Margin (`/papi/v1`), shared spot collateral, 10% to 15% USDT interest buffer, `uniMMR` guard |
| Execution style | Sliced maker and taker hedge (USD-M Post-Only maker first, then immediate Cross Margin spot IOC or market hedge, BNB fee discount, about 18 to 22 bps round-trip target) |
| Entry and exit | Hysteresis entry when expected funding clears round-trip cost, and unwind to USDT on persistent negative funding to avoid high-turnover rotation |
| Verification policy | Tiered checks. Use Rust capability types, TLA+ trace validation, and seeded deterministic simulation tests for the money, risk, and two-leg execution core. Freeze new `spec/sgd/` codegen expansion. Use fast integration and replay tests for network adapters and backtests, and keep core `xtask` safety checks active. |
| Failure and kill switches | Spot hedge failures retry up to 3 times within 2 to 3 seconds, then auto-flatten that perpetual slice and latch `HaltEpoch` (manual `operator_reset` required). `PmRiskMode` has 3 states (`Normal`, `DeleverOnly`, `Halted(PmHaltCause)`). `uniMMR` at or below 2.5 triggers `DeleverOnly`, and `uniMMR` at or below 1.8 latches `Halted`. Drawdown at or above 4% triggers `DeleverOnly`, and drawdown at or above 6% latches `Halted`. Watchdog and startup cancel all open orders (`DELETE /papi/v1/um/allOpenOrders` and `DELETE /papi/v1/margin/allOpenOrders`). |
| Rollout ladder | Multi-symbol PM backtest (Dev and one-shot Holdout), then Shadow Live (1 to 2 weeks), then a live Canary account (1M to 3M KRW, 2 to 4 weeks), then a staged capital ramp |
| Hosting and operations | Personal Linux host, static IP or WireGuard VPN, `systemd` watchdog, Telegram and Slack alerts, and withdrawal-disabled API keys |

## Architecture design choices

Positive-funding carry earns funding while staying delta-neutral across spot and perpetual legs. Negative-funding carry requires borrowing spot assets, which adds borrow-rate volatility and recall risk. Restricting the strategy to positive funding limits risk to collateral haircuts, sub-wallet USDT interest, and basis execution cost.

Sliced maker and taker execution bounds unhedged exposure to one slice at a time. Placing the USD-M Post-Only maker order first avoids taker fees on half the hedge. Immediately hedging filled perpetual size on Cross Margin spot with an IOC or market order limits leg risk to seconds. If the spot hedge fails after 3 retries, the engine flattens that perpetual slice and latches `HaltEpoch`. Stale slice approvals cannot execute after that latch.

Verification effort focuses on the code where a bug loses money. The accounting ledger, risk gate, and two-leg slice state machine use fixed-point integer arithmetic (`SCALE = 10^8`, no `f64`). They also use non-cloneable slice approvals, TLA+ trace validation, and seeded deterministic simulation tests. Network adapters and offline backtest drivers rely on integration and replay tests instead of expanding `spec/sgd/` code generation.

## Milestones and current status (2026-12-17)

Core Waves 1 to 3 landed in PR `#46` (`a0c1ce6`), followed by guardrail commits (`a74a615` to `ec48352`). Later commits added the public-feed paper runner `pm_paper_live` (`crates/backtest/src/bin/pm_paper_live.rs`, PR `#49`), Auto-Repay parity (`f49de29`, `226d962`), and the PR `#53` cleanup refactor (`d757742`). PR `#55` (`d5333de`) hardened PM-carry accounting, added formal proofs, and required 10-field `strategy` plus 7-field `costs` report provenance.

PR `#53` split the paper module into `crates/backtest/src/pm_carry/paper/` (`mod.rs`, `format.rs`, `verify.rs`, `wire.rs`). It also extracted shared PM CLI flags into `crates/backtest/src/bin/common/pm_args.rs`, shared math into `crates/backtest/src/pm_carry/math.rs`, and shared HMAC signing into `crates/execution/src/signing.rs`.

This repository contains no signed `/papi/v1` host daemon (`parangsae-pm-shadow`) and no live order submission path (`POST`). See the [PM carry delivery plan](graph-plan-pm-carry.md) for the full PR dependency list.

### Milestone 1. Multi-symbol PM backtest and empirical validation

This milestone covers fixed-point PM accounting, multi-symbol data backfill, simulation parity, and the Dev promotion gate.

1. **M1-1 (`crates/sim/src/pm_carry.rs`, implemented).** The multi-symbol Portfolio Margin ledger (`PmCarryLedger`) uses fixed-point integers (`SCALE = 10^8`, no `f64`). It tracks collateral ratios, `uniMMR`, sub-wallet borrow interest (`accrue_subwallet_interest`), Auto-Repay transfers (`auto_repay_subwallets`), maker and taker fills, and funding settlement.
2. **M1-2 (Multi-symbol ingestion and universe rules, Dev and Holdout windows implemented).** `parangsae-collect` supports repeatable `--symbol` and `--monthly-only` flags plus kline gap verification. `crates/core/src/pm_universe.rs` adds `PmUniverse` without modifying `BTCUSDT_RULES` in `crates/core/src/instrument_spec/`. Local `./data` holds `BTCUSDT`, `ETHUSDT`, and `SOLUSDT` for Dev (`2023-04-01` to `2025-09-30`, 360 monthly archives with 3 allowlisted `2024-08-12` `mark-price-kline` gaps) and Holdout (`2025-10-01` to `2026-11-30`, 168 monthly archives plus 3 daily `2026-06-29` `mark-price-kline` archives, 0 gaps, 0 conflicts, 0 faults). Historical anomalies in `2020-12-18` to `2023-03-31` remain open in [the 2023 to 2025 Dev evaluation](data/pm1-dev-2023-2025-evaluation.md).
3. **M1-3 (`crates/backtest/src/pm_carry/`, `PM1-r2` frozen).** `crates/backtest/src/pm_carry/` and `crates/backtest/src/bin/pm_carry_batch.rs` implement hysteresis entry and exit, equal-slot allocation, a 35% symbol cap, and a 15% USDT buffer. They also model maker and taker fees, sub-wallet interest, `IdleUsdtSleeveAllocator` (`PM1` priority 1, `TS-PM2` priority 2 idle-USDT handoff), and machine-checked `PmGateVerdict` (`PmGatePolicy::prereg_dev_headline()` and `PmGatePolicy::ts_pm2_headline()` with `G1_EXCESS_RF`). The preserved pre-outcome draft lives in [the 2026-12-16 draft](../research/prereg/2026-12-16-pm-multisymbol-carry.md). Human approval on `2026-12-17T14:14:52Z` froze [2026-12-17 PM1-r2 preregistration](../research/prereg/2026-12-17-pm1-multisymbol-carry-r2.md) (`chmod 444`, commit `6c29604`, SHA-256 `991072773bc613b70fefa56c7250be14d5d7933e4f2106e47d0bb05bd3dae255`) with Holdout end date `E = 2026-11-30` and cumulative `N_global = 160` after Holdout.
4. **M1-4 (Promotion gate, Dev `PASS` and one-shot Holdout Gate G7 `PASS`).** We wired `PmCarryLedger::auto_repay_subwallets`, `PmInterestBasis` (VIP 0 `1,000 USDT` realized-wallet Headline rules), and `min_entry_basis_bps >= 0` parity across `sim.rs` and `crates/backtest/src/pm_carry/paper/`. On Dev (`2023-05-01` to `2025-09-30`, 884 scored days plus 30-day warmup, `20,000 USDT`), `k = 0.35`, `p = 6`, `H = 72` recorded `+15.54%` Headline APR (`+37.63%` net), Sharpe `8.61`, daily MDD `0.58%`, interest `0.54 USDT`, LowF `+82 bps`, max symbol share `56.74%` (`SOLUSDT`), and DSR `1.000`, with Stress `+7.61%` net (`+3.14%` APR). See [the 2023 to 2025 Dev evaluation](data/pm1-dev-2023-2025-evaluation.md) sections 6 and 7. On the one-shot frozen Holdout (`2025-10-01` to `2026-11-30`, 426 scored days plus 30-day warmup, `20,000 USDT`), `PM1-r2` cleared Gate G7 with Headline `+0.64%` net (`+0.54%` APR), Sharpe `3.58`, daily MDD `0.09%`, LowF `+18 bps` across `320 / 426` low-funding days, interest `0.00 USDT`, max symbol share `59.41%` (`BTCUSDT`), DSR `0.987` (`N=32`) and `0.975` (`N_global=160`), and machine verdict `PASS`. Holdout Stress returned `+0.36%` net (`+0.31%` APR, daily MDD `0.10%`, interest `50.10 USDT`). The account stayed flat `76.1%` of Holdout (`324 / 426` days, `2` entries) during the 2026 crypto bear market. See [the 2025 to 2026 Holdout evaluation](data/pm1-holdout-2025-2026-evaluation.md).

### Milestone 2. Two-leg slice execution core and seeded DST (implemented)

This milestone covers the deterministic execution engine, risk gate, and formal trace validation.

1. `crates/execution/src/pm_carry/` implements `PmCarryEngine` and `PmSliceFsm` with sliced perpetual maker to spot IOC hedging, bounded retries, auto-flatten, and `HaltEpoch` latching.
2. `crates/risk/src/pm_gate.rs` implements `PmRiskGate` with `uniMMR` limits (2.5 and 1.8), drawdown limits (4% and 6%), symbol caps, USDT buffer checks, and affine `PmApprovedSlice` consumption.
3. `crates/execution/tests/pm_carry_dst.rs` runs seeded deterministic simulation tests. `specs/tla/execution/PmCarrySlice.tla`, `specs/tla/execution/PmCarrySliceTrace.tla`, and `specs/tla/execution/pm-trace-check.sh` validate exported traces with TLC.

### Milestone 3. Binance `/papi/v1` adapter and Shadow Live (library and public-feed paper runner implemented)

This milestone separates the pure library and public-feed paper runner from the planned signed host daemon.

1. `crates/execution/src/papi/` implements the pure `/papi/v1` read-only and cancel-all codec, zero-margin `uniMMR` `"99999999"` normalization, `parse_api_restrictions` (`assert_shadow_safe`), `reconcile_account`, `PmShadowRunner`, and binary `PMS1` WAL framing.
2. `crates/backtest/src/bin/pm_paper_live.rs` (`pm_paper_live`) and `crates/backtest/src/pm_carry/paper/` implement the public-market paper runner. It requires `--from-passing-report` (a verified `PASS` report matching all 10 `strategy` fields, all 7 `costs` fields, and the symbol set, such as `data/dev_eval_2023_2025/reports-pm-post55/pm1-094a5bdb6058-2023-05-01-2025-09-30-a3.json`) or `--allow-unverified`, refuses negative entry basis by default (`--min-entry-basis-bps 0`), and reports typed `EntryBlockReason` values. It also simulates strict-through maker fills and writes `PMS1` WAL frames.
3. Holdout Gate G7 passed on `2026-12-17`. Building the signed read-only `/papi/v1` host daemon (`parangsae-pm-shadow`) is the next engineering step before running 1 to 2 weeks of Shadow Live on the personal Linux host using the [PM shadow live operations runbook](ops/pm-shadow-live-runbook.md).

### Milestone 4. Live Canary (1M to 3M KRW, 2 to 4 weeks, human-gated)

This milestone starts only after Shadow Live passes every gate in the runbook and a human signs off.

1. After explicit human approval per [AGENTS.md](../AGENTS.md) principle 12, enable live order routing with IP-whitelisted, withdrawal-disabled credentials.
2. Verify one full cycle (entry, 8-hour funding settlement, sub-wallet USDT buffer, restart recovery, and exit). Confirm zero reconciliation drift and realized round-trip costs within the 18 to 22 bps target envelope.

### Milestone 5. Staged ramp and production operations (human-gated)

This milestone scales capital after a clean Canary period.

1. Ramp capital in 2-week steps (10M, 30M, and 50M KRW) subject to zero reconciliation drift and zero unhedged incidents.
2. Automate weekly telemetry reports that record net APR, fee drag, minimum `uniMMR`, USDT borrow interest, and reconnect count.
