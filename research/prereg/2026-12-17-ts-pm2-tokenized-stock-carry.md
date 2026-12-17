# Tokenized-stock single-name positive-funding carry protocol and architecture (draft)

Status: DRAFT_POST_PROBE_UNFROZEN.
Protocol version: `TS-PM2-2026-12-17-draft`.
Intended repository path: `research/prereg/2026-12-17-ts-pm2-tokenized-stock-carry.md`.
Results seen before drafting: `docs/data/tokenized-stock-strategy-arena.md` (Dev window `2026-08-01` to `2026-10-31` only).
Holdout status: `2026-11-01` to present is locked, untouched, and never downloaded (`holdout_files=0`).

This document combines the post-arena protocol draft for `TS-PM2` and the Rust architecture sketch across `crates/core`, `crates/collector`, `crates/sim`, and `crates/backtest`. Dev runs (`2026-08-01` to `2026-10-31`) verify fixed-point engine parity and sub-wallet borrow interest mechanics only. Out-of-sample confirmation requires the locked Holdout (`2026-11-01` to approval date) plus forward public-feed paper validation. Freezing requires closing all open decisions in Section 12, recording `N_global` and SHA-256, and running `chmod 444` before the first `RunStarted`.

## 1. Hypothesis and estimand

Hypothesis: on Binance Standard Portfolio Margin, a delta-neutral basket of single-stock tokenized equities (`*BUSDT` spot long hedged by equal-quantity `*USDT` `TRADIFI_PERPETUAL` short) that enters when trailing 72-hour funding clears a multiple of round-trip cost and exits only after consecutive strictly negative funding settlements (`rate < 0`) earns positive net return above cash yield and sub-wallet borrow interest with sub-1% maximum drawdown.

Estimand: daily 00:00 UTC net return of one continuous fixed-point Portfolio Margin account running the frozen rule at `0.85x` deployable capital (`15%` USDT buffer), evaluated at Headline (`22.6 bps` round-trip) and Stress (`28.6 bps` round-trip) costs under Binance PM Auto-Repay and VIP 0 `1,000 USDT` realized-wallet rules (and conservative `IncludeUnrealizedUmPnl` stress).

Why the edge can exist:

1. **Structural retail leverage demand.** Non-US crypto traders buy leveraged USD-M equity perpetuals without holding underlying shares, paying positive funding to delta-neutral hedgers (`+4.34%` to `+9.21%` annualized across 9 single stocks in Dev).
2. **Non-martingale carry, not directional speculation.** Holding paid `*BUSDT` spot against equal-quantity `*USDT` perp short cancels equity price drift and volatility drag. Unlike leveraged ETF dual-short (`ETF1`, rejected as zero-mean martingale) or 19-stock cross-sectional reversal (`TS-XSEC-REV`, rejected for 109.3% crypto-proxy concentration), every single stock in the 9-name basket earned positive net carry (`9/9`) in Dev.
3. **Portfolio role (decided 2026-12-17).** Standalone `TS-PM2` at `0.85x` PM deployment earned `+4.53%` Headline APR (`+0.53%` over 4% cash yield) and `+2.16%` Stress APR (after `$109.88` unrealized UM rally borrow interest on `20,000 USDT`). Standalone `TS-PM2` does not clear cash yield under Stress. Therefore `TS-PM2` is designated as the **secondary idle-USDT sleeve inside a unified `PM1 + PM2` Portfolio Margin allocator** (`PM1` priority 1, `TS-PM2` priority 2 on idle USDT). On `PM1`'s Dev flat-day fractions (`12.1%` at `k=0.35` Headline, `73.4%` at `k=1.5` Headline, `50.6%` under Stress), adding `TS-PM2` raises portfolio APR from `+15.53%` to `+16.08%` (`k=0.35` HL), from `+3.82%` to `+7.15%` (`k=1.5` HL), and from `+3.14%` to `+4.23%` (Stress).

What falsifies the hypothesis:

- Net annualized return on Holdout fails to clear either `0%` (hard floor) or the `4.0%` USD cash-yield opportunity hurdle (`Rf`) under Headline PM collateral.
- Live Binance PM collateral ratios for `*B` tokens fall below `40%` or VIP 0 to 2 liquidity-tier caps prevent deploying `>= 0.80x` notional, pushing effective capital efficiency toward `0.5x` (`~2.2%` APR, below cash yield).
- Ex-dividend net mismatch (spot dividend withholding tax exceeding perp special-dividend funding credit) erases net carry on dividend-paying stocks (`NVDA`, `GOOGL`, `MU`).

## 2. Universe

| Rule | Value |
| --- | --- |
| Core single-stock basket (9 matched pairs) | `NVDABUSDT`/`NVDAUSDT`, `CRCLBUSDT`/`CRCLUSDT`, `MSTRBUSDT`/`MSTRUSDT`, `INTCBUSDT`/`INTCUSDT`, `GOOGLBUSDT`/`GOOGLUSDT`, `SNDKBUSDT`/`SNDKUSDT`, `MUBUSDT`/`MUUSDT`, `TSLABUSDT`/`TSLAUSDT`, `SPCXBUSDT`/`SPCXUSDT` |
| Excluded asset classes | All 3x leveraged and inverse ETFs (`SOXL`, `SOXS`, `TQQQ`, `SQQQ`, `KORU`), which introduced negative funding (`SOXS -0.73%`, `KORU -0.63%`) and reverse-split risk |
| Single-pair weight cap | `25%` of deployable capital per leg notional (diversified across at least 4 active slots when available) |
| USDT interest buffer | `15%` of equity held in undeployed USDT |
| Deployable capital | `0.85 * equity` |
| Collateral haircut rule | Pinned Binance PM collateral ratio snapshot for each `*B` asset minus a uniform `500 bps` extra safety haircut (`NVDAB` and `GOOGLB` verified raised to `60%` -> `55%` effective; conservative floor `40%` -> `35%` effective still kept `min uniMMR = 5.25x` under the `25%` pair cap) |
| Dividend-yield cap | Exclude stocks with annualized trailing dividend yield above `100 bps` (`1.0%`/yr) so 30% US withholding tax drag stays below `30 bps`/yr (measured Dev drag across all 9 stocks was `$0.82` on `20,000 USDT` = `0.016%` APR) |

## 3. Data and collector contract

| Dataset | Symbol leg | Use | Visibility rule |
| --- | --- | --- | --- |
| `spot-kline` 1m | `*BUSDT` | Spot fill reference and MTM valuation | `close_time + 1 ms` |
| `um-kline` 1m | `*USDT` | Perp fill reference | `close_time + 1 ms` |
| `mark-price-kline` 1m | `*USDT` | Funding notional proxy and `uniMMR` rail | `close_time + 1 ms` |
| `funding-rate` | `*USDT` | Regular 8h and special-dividend settlements | `settlement_ts + 60 s` floor |

All four datasets must pass `parangsae-collect verify` with `gaps=0`, `conflicts=0`, and `faults=0`. Spot Vision kline timestamps (16-digit microseconds since 2025) and perpetual Vision timestamps (13-digit milliseconds) are normalized once at the collector boundary.

## 4. Architecture and domain model (`architect`)

We evaluated two Rust designs across `crates/core`, `crates/collector`, `crates/sim`, and `crates/backtest`.

### Shape 1 (rejected): patch existing `PmSymbolRule` with optional overrides

- Add `spot_symbol_override: Option<Symbol>` to `PmSymbolRule`, add `allow_zero_funding: bool` to carry config, and loosen `funding_interval_hours == 8` in `crates/collector/src/run.rs` with an `if is_tradfi` branch.
- **Why rejected.** Every downstream crate (`sim`, `risk`, `execution`, `backtest`) must remember to call `.spot_symbol_override.as_ref().unwrap_or(&self.symbol)`. Forgetting one call site silently prices `NVDAUSDT` on both legs instead of `NVDABUSDT` on spot. Scattered booleans (`allow_zero_funding`, `is_tradfi`) violate single-source-of-truth domain modeling and invite regression.

### Shape 2 (selected): typed `CarryPair`, `FundingSettlementKind`, and `FundingExitPredicate`

Each piece of state has one owner, illegal states cannot compile, and external parsing happens once at the boundary:

1. **`crates/core/src/pm_universe.rs` (Type System Discipline).**
	- Introduce branded newtypes `SpotSymbol(Symbol)` and `PerpSymbol(Symbol)` so callers cannot pass a perpetual ticker to a spot order or parquet lookup.
	- Replace the single `symbol: Symbol` field on `PmSymbolRule` with `pair: CarryPair { spot: SpotSymbol, perp: PerpSymbol, asset_class: CarryAssetClass }` (for crypto `BTCUSDT`, both wrap `BTCUSDT`; for tokenized stocks, `SpotSymbol("NVDABUSDT")` pairs with `PerpSymbol("NVDAUSDT")`).
	- Define `CarryAssetClass`:
		```rust
		pub enum CarryAssetClass {
			Crypto,
			TokenizedEquity {
				dividend_withholding_bps: u32,
			},
		}
		```
	- Enforce `PmRuleProvenance::VerifiedExchangeSnapshot` with an explicit `spot_collateral_ratio_bps: u32` parsed from a pinned Binance PM snapshot (refusing live or paper launch if `AssumedDefault`).

2. **`crates/collector` (Boundary Discipline).**
	- Parse raw Vision funding rows once at the CSV boundary into an exhaustive enum:
		```rust
		pub enum FundingSettlementKind {
			Regular { interval_hours: u8 },
			SpecialDividend,
		}
		```
	- Accept `interval_hours == 1` transitions and `SpecialDividend` rows (1 second after hour boundary, observed on `NVDAUSDT`, `GOOGLUSDT`, `MUUSDT`, and `QQQUSDT`) while preserving strict monotonic ordering, exact `.CHECKSUM` verification, and conflict rejection on differing payloads for the same key.

3. **`crates/strategies` and `crates/backtest` (Model the Domain).**
	- Replace implicit `rate <= 0` streak checks with an exhaustive `FundingExitPredicate` enum:
		```rust
		pub enum FundingExitPredicate {
			NonPositive,
			StrictlyNegative,
		}
		```
	- `PM1` (crypto) selects `NonPositive`. `TS-PM2` (tokenized equities, where 48% to 71% of normal settlements are `0.00%`) selects `StrictlyNegative` so zero-funding pauses never trigger churn.

4. **Structural guardrails encoded in CI (`Encode Lessons in Structure`).**
	- Planted-violation test proving `SpotSymbol` and `PerpSymbol` cannot be swapped and that `NVDABUSDT` spot parquet never reads `NVDAUSDT` perp data.
	- Gherkin scenario in `specs/features/collector/` verifying `GOOGLUSDT-fundingRate-2026-09.zip` special-dividend ingestion and conflict rejection on tampered dividend rows.
	- Unit test proving `FundingExitPredicate::StrictlyNegative` executes zero exits across a 24-hour `0.00%` equity funding plateau (preventing the 56-entry `-1.05%` bug from recurring).
	- Machine-enforced Holdout fence in `pm_carry_batch` refusing any timestamp `>= 2026-11-01` for `TS-PM2` until an explicit Holdout grant flag is passed.
	- Machine-checked excess-return gate `G1_EXCESS_RF` in `PmGateVerdict` so `0.5x`-style below-cash-yield runs automatically report `FAIL`.

## 5. Cost and accounting model

All accounting runs in checked fixed-point `10^8` scale (`PmCarryLedger`, `forbid(unsafe_code)`, `deny(clippy::float_arithmetic)`).

| Item | Headline | Stress |
| --- | ---: | ---: |
| Perp maker fee (BNB-discounted) | `1.8 bps` | `1.8 bps` |
| Spot taker fee (BNB-discounted) | `7.5 bps` | `7.5 bps` |
| Slippage per taker fill | `2.0 bps` | `5.0 bps` |
| Round-trip cost `C_rt` | `22.6 bps` | `28.6 bps` |
| PM Auto-Repay & interest basis | `RealizedWalletOnly` with VIP 0 `1,000 USDT` free band | `IncludeUnrealizedUmPnl` with `0 USDT` band (`20.0%` APR negative-USDT borrow rate) |
| Dividend withholding model (equities) | Conservative `30%` withholding drag on observed `SpecialDividend` perp funding credits | Same |

## 6. Strategy rule

Decision cadence: each UTC hour plus `1,000 microseconds`, using only `Causal<T>` views available at that instant. Orders execute causally at the next 1-minute open (`t + 1 min`) for spot taker and post-only trade-through (600-second deadline) for perp maker.

For each admitted pair `p`:

- **Entry** when all hold:
	1. `p` is flat and admitted.
	2. Latest settled regular funding rate is strictly positive (`last_f > 0`).
	3. Trailing 72-hour cumulative funding `F72(p)` satisfies `F72(p) * (H_min / 72) >= k * C_rt`.
	4. Current spot-perp entry basis `(perp_open - spot_open) / spot_open >= min_entry_basis_bps` (`0 bps`).
	5. Slot notional fits within the `25%` pair cap, `15%` USDT buffer, and pinned `*B` collateral ratio `uniMMR` rail.
- **Exit** when either holds:
	1. Held at least `H_min` hours and the last `p_exit` consecutive settled regular rates satisfy `FundingExitPredicate::StrictlyNegative` (`rate < 0`).
	2. Risk rail fires (`uniMMR` floor or drawdown halt).

Fixed constants (never swept): 72-hour trailing window, `25%` per-pair cap, `15%` USDT buffer, `min_entry_basis_bps = 0`, `StrictlyNegative` exit predicate, 600-second maker slice deadline.

## 7. Grid and trial budget

| Parameter | Values |
| --- | --- |
| Entry multiple `k` | `0.5`, `1.0` |
| Exit persistence `p_exit` (strictly negative settlements) | `3`, `6` |
| Minimum hold `H_min` (hours) | `72` (fixed) |

Grid size: 4 configurations. Each configuration runs once at Headline and once at Stress on Dev (parity + sub-wallet interest check). Exactly one configuration (highest Dev Headline net return passing Stress positive and `MDD <= 2%`) freezes for the single-shot Holdout run. Total trials added to `research/trials.jsonl`: at most 10 identities (8 Dev + 2 Holdout).

## 8. Splits

1. **Dev parity window (inspected in arena).** `[2026-08-01T00:00:00Z, 2026-11-01T00:00:00Z)` (92 days). Verifies exact Rust `PmCarryLedger` parity against `research/tools/tradfi_arena_probe.sh` and measures Binance PM sub-wallet borrow interest during single-stock rallies (`CRCL`, `MSTR`, `INTC`).
2. **Locked Holdout window (one shot).** `[2026-11-01T00:00:00Z, E)` with `E >= 2026-12-31` (minimum 61 calendar days). Opened only after explicit human approval, freeze (`chmod 444`), and live `*B` collateral snapshot pinning.
3. **Forward public-feed paper (`pm_paper_live`).** Minimum 60 calendar days recording live `*BUSDT` depth, maker fill rates, real `SpecialDividend` events, and `uniMMR` headroom.

## 9. Promotion gates

Daily returns at 00:00 UTC, `ddof 1`, `sqrt(365)`, exact `T` calendar days.

- [ ] G1 (Headline excess return): Holdout Headline annualized net return `>= 4.0%` (clears USD cash-yield hurdle) OR positive incremental return when simulated as an idle-USDT sleeve alongside `PM1`.
- [ ] G2 (Drawdown bound): Daily equity MDD `<= 2.0%` and 1-minute MTM MDD `<= 3.0%` across both Dev and Holdout.
- [ ] G3 (Stress survival): Cumulative net return remains strictly positive (`> 0`) under Stress (`28.6 bps` RT plus `IncludeUnrealizedUmPnl` borrow interest).
- [ ] G4 (Breadth): At least 6 of 9 single stocks contribute positive net return in Holdout, and no single stock supplies more than `40%` of gross funding income.
- [ ] G5 (Solvency): Minimum `uniMMR >= 3.0x` across every 1-minute bar under the pinned `*B` collateral ratio minus `500 bps` haircut.
- [ ] G6 (Trial discipline): Cumulative `N` logged in `research/trials.jsonl` with zero unlogged retries.
- [ ] G7 (Forward paper): 60-day live public-feed paper session confirms spot slippage `<= 5 bps` and post-only perp fill parity.

## 10. Fallback and abort rules

- If live Binance PM collateral verification shows `*B` collateral ratios below `40%` or VIP tier restrictions that cap deployable capital near `0.5x`, abort before coding and keep capital in `PM1` plus USD yield.
- If Dev sub-wallet borrow interest (`PmCarryLedger`) wipes out net return under Headline Auto-Repay, `REJECT` before spending Holdout.
- If Holdout fails G1, G2, or G3, `REJECT`. Holdout is spent and no rescue grid runs.

## 11. Known failure modes, stated before results

- **Low equity funding ceiling.** Unlike crypto perps (which carry a `+10.95%` APR base interest rate), TradFi equity perps settle at `0.00%` on 48% to 71% of intervals, capping standalone APR near `4%` to `7%` unless deployed on PM collateral or limited to higher-funding names.
- **Single-stock rally sub-wallet interest.** A `+50%` rally in `MSTR` or `CRCL` creates UM short losses. Even with PM Auto-Repay, intraday or unrealized UM deficit stress must be measured in `PmCarryLedger`.
- **Dividend tax asymmetry.** Shorting the perp receives or pays exact gross dividend adjustments via `SpecialDividend` funding, while `*BUSDT` spot dividend payouts may incur withholding tax depending on issuer jurisdiction.
- **Thin spot liquidity during weekends.** Spot `*BUSDT` ADV is `1.4%` to `8.0%` of perp ADV (`2.89M` to `26.38M USDT/day`), capping strategy capacity to mid-six-figure notional per name.

## 12. Implementation sequence and open decisions before freeze

Verifiable delivery sequence (each unit ends in a green test before the next begins):

1. **Unit 1 (`crates/core`).** Introduce `SpotSymbol`, `PerpSymbol`, `CarryPair`, `CarryAssetClass`, and `FundingExitPredicate` with compile-fail and unit tests verifying `spot != perp` safety.
2. **Unit 2 (`crates/collector`).** Parse `FundingSettlementKind::{Regular { interval_hours }, SpecialDividend}` at the Vision boundary and pass Gherkin + property tests on `NVDAUSDT`, `GOOGLUSDT`, and `MUUSDT` special-dividend archives.
3. **Unit 3 (`crates/sim` and `crates/backtest`).** Wire `TS-PM2` into `PmCarryLedger` as priority-2 idle-USDT sleeve (disjoint symbol ownership from `PM1`, single `idle_usdt_budget` handoff, idempotent restart reconciliation) and reproduce `research/tools/ts_pm2_sleeve_decision.sh` within fixed-point rounding tolerance.
4. **Unit 4 (live snapshot and freeze).** Run read-only `GET /sapi/v1/portfolio/collateralRate` with an approved read-only key to pin exact `*B` collateral ratios and confirm VIP tier status (VIP 0 to 2 liquidity-tier cap versus VIP 3+ exemption), record Dev SHA-256 and `N_global`, and freeze (`chmod 444`) before Holdout (`2026-11-01` to `E`).
