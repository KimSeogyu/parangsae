# `internal/instrument`

## Overview
`internal/instrument` encodes venue-specific market microstructure rules, historical and 2026+ Korean securities transaction tax schedules, explicit execution cost schedules with checked scaling, KRX T+2 ex-rights date calculation, and complete 2015–2030 KRX and pure-arithmetic O(1) NYSE trading-day calendars using pure fixed-point ([internal/fixed](../fixed/README.md)) and calendar ([internal/timeline](../timeline/README.md)) types.

## Invariants
- No implicit or zero-friction cost bypass: `[cost.go:CostSchedule.Validate]` rejects `!c.Explicit` (`ErrMissingCosts`), invalid `Market` (`ErrInvalidMarket`), negative cost fields or KRX `*SellTaxOverride <= 0` (`ErrInvalidCost`), and `BuyFeeBps == 0 && SellFeeBps == 0 && SlippageBps == 0` (`ErrZeroFriction`).
- Checked friction scaling: `[cost.go:CostSchedule.Scaled]` rejects `multiplier <= 0` (`ErrInvalidCost`), checks every multiplication via `fixed.CheckedMul` (`fixed.ErrOverflow`), and allocates an independent `*fixed.Bps` copy when scaling non-nil `SellTaxOverride`.
- Sell-tax resolution precedence: `[cost.go:CostSchedule.SellTaxBpsForMarket]` resolves `eff = market` (or `c.Market` if `market == 0`), never permits a zero or negative `SellTaxOverride` to bypass statutory `[krx.go:KRXSellTaxBps]` on `MarketKRXKOSPI`/`MarketKRXKOSDAQ`, returns `*SellTaxOverride` for non-KRX markets when non-nil, and returns `0` bps for `MarketUS` otherwise.
- Zero-date calendar safety: `IsKRXTradingDay(timeline.Date{}) == false` and `IsNYSETradingDay(timeline.Date{}) == false`; `AddKRXTradingDays`, `PrevOrSameKRXTradingDay`, `NextOrSameKRXTradingDay`, `KRXExRightsDate`, `AddNYSETradingDays`, and `USSettlementDate` all return `timeline.Date{}` when given `timeline.Date{}`.
- Strict KRX tick-grid alignment: `[krx.go:KRXTickSizeWon]` always returns a positive step `>= 1` (clamping `priceWon <= 0` to `1` and switching schedules at `2023-01-25`); `[krx.go:IsOnKRXTickGrid]` requires `price.Ticks() > 0`, exact whole-KRW divisibility (`price.Ticks() % fixed.Scale == 0`), and `won % KRXTickSizeWon(...) == 0`.
- Six markets: `KRX_KOSPI`, `KRX_KOSDAQ`, `KRX_ETF`, `US`, `CRYPTO_SPOT` and `CRYPTO_PERP`. The default liquidity policy of every market is `volume_cap`; only the commands choose `etf_lp`, which sets no fill size limit, for `KRX_ETF` in a beta audit `[liquidity.go:DefaultLiquidityPolicy]`.
- `KindOfMarket` puts `KRX_KOSPI` and `KRX_KOSDAQ` together as `KRX_STOCK`, because they pay the same sell tax and a stock can move between them; every other market is a kind of its own `[market_kind.go:KindOfMarket]`.
- KRX sell tax is looked up on the settlement date (T+2), not the trade date, because statutory rate changes apply by settlement `[krx.go:KRXTradeSellTaxBps]`. US sales settle T+3 before `2017-09-05`, T+2 until `2024-05-27` and T+1 from then on `[calendar_nyse.go:USSettlementDate]`.
- The KRX calendar is a table for 2013 to 2030; the closures of 2013 and 2014 match the sessions in which KODEX 200 traded in the KIS daily bars. Outside those years only fixed-date holidays, substitutes and the year-end closing are known, so lunar holidays count as sessions `[calendar_krx.go:IsKRXTradingDay]`.

## Side Effects
- None. `krxClosures2013To2030` is constructed once at package initialization and never mutated thereafter; all functions and methods in `internal/instrument` are pure deterministic value computations with zero I/O, state mutation, or external effects.

## Verification
- Run: `go test -race ./internal/instrument/...`
