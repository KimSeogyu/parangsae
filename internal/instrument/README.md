# `internal/instrument`

## Overview
`internal/instrument` encodes venue-specific market microstructure rules, historical and 2026+ Korean securities transaction tax schedules, explicit execution cost schedules with checked scaling, KRX T+2 ex-rights date calculation, and complete 2015–2030 KRX and pure-arithmetic O(1) NYSE trading-day calendars using pure fixed-point ([internal/fixed](../fixed/README.md)) and calendar ([internal/timeline](../timeline/README.md)) types.

## Interface
- Venue Regime Enum & Sentinel Errors:
  - `[krx.go:Market]` — `uint8` venue identifier with constants `[krx.go:MarketKRXKOSPI]` (`1`), `[krx.go:MarketKRXKOSDAQ]` (`2`), and `[krx.go:MarketUS]` (`3`).
  - `[krx.go:ErrMissingCosts]` — returned when a `CostSchedule` does not have `Explicit: true`.
  - `[krx.go:ErrInvalidCost]` — returned when any cost basis-point parameter is negative, a KRX `SellTaxOverride` is `<= 0`, or `Scaled` receives `multiplier <= 0`.
  - `[krx.go:ErrZeroFriction]` — returned when `Explicit: true` has `BuyFeeBps == 0 && SellFeeBps == 0 && SlippageBps == 0`.
  - `[krx.go:ErrInvalidMarket]` — returned when `CostSchedule.Market` is outside `{MarketKRXKOSPI, MarketKRXKOSDAQ, MarketUS}`.
  - `[krx.go:ErrInvalidSymbol]` — exported sentinel error for empty instrument symbol validation.
- KRX Microstructure & Statutory Schedule Functions:
  - `[krx.go:KRXTickSizeWon]` — returns the whole-KRW tick size for `(priceWon, market, date)`, modeling the `2023-01-25` unified KRX tick-table reform as well as pre-reform `KOSDAQ` vs `KOSPI` price brackets.
  - `[krx.go:IsOnKRXTickGrid]` — checks whether a `fixed.Price` is a positive whole-KRW amount aligned to `KRXTickSizeWon`.
  - `[krx.go:KRXPriceLimitBps]` — returns daily KRX price-limit band in basis points (`1500` bps before `2015-06-15`; `3000` bps on and after `2015-06-15`).
  - `[krx.go:KRXExRightsBasePrice]` — computes the exact `math/big.Int` theoretical ex-rights base price `(prevClose * den + issuePrice * num) / (den + num)` (validating `prevClose > 0`, `issuePrice >= 0`, `num > 0`, `den > 0`) and rounds half-up to the valid KRX tick unit on `(market, exDate)` (re-checking the tick unit if rounding crosses a bracket boundary).
  - `[krx.go:KRXSellTaxBps]` — returns statutory KRX securities transaction tax on sells in basis points evaluated on the T+2 settlement date (`결제일 = AddKRXTradingDays(tradeDate, 2)`) for `(market, settleDate)` (`0` bps for `MarketUS`; `30` bps before `2019-06-03`; `25` bps from `2019-06-03` through `2020-12-31`; `23` bps in `2021`–`2022`; `20` bps in `2023`; `18` bps in `2024`; `15` bps in `2025`; `20` bps on and after `2026-01-01` across both `KOSPI` `0.05% + 0.15%` and `KOSDAQ` `0.20%`).
  - `[krx.go:KRXTradeSellTaxBps]` — evaluates `KRXSellTaxBps(market, AddKRXTradingDays(tradeDate, 2))` on the T+2 settlement date corresponding to `tradeDate`.
- Execution Cost Schedule:
  - `[krx.go:CostSchedule]` — `struct { Explicit bool; Market Market; BuyFeeBps, SellFeeBps, SlippageBps fixed.Bps; SellTaxOverride *fixed.Bps }`.
  - `[krx.go:CostSchedule.Validate]` — verifies `Explicit == true`, valid `Market`, non-negative cost parameters, strictly positive KRX `*SellTaxOverride` when non-nil, and strictly positive total friction (`BuyFeeBps + SellFeeBps + SlippageBps > 0`).
  - `[krx.go:CostSchedule.SellTaxBpsForMarket]` — resolves effective sell tax for `(market, settleDate)` (where statutory rate cutovers are evaluated on `결제일 = AddKRXTradingDays(tradeDate, 2)`), falling back to `c.Market` when `market == 0`. For KRX markets (`MarketKRXKOSPI`/`MarketKRXKOSDAQ`), returns `*SellTaxOverride` only when non-nil and `> 0`, and enforces statutory `KRXSellTaxBps(eff, date)` otherwise (preventing `MarketUS` + `SellTaxOverride=0` from zeroing KRX STT). For non-KRX markets, returns `*SellTaxOverride` when non-nil, `0` bps for `MarketUS`, or `KRXSellTaxBps`.
  - `[krx.go:CostSchedule.Scaled]` — `func (c CostSchedule) Scaled(multiplier int64) (CostSchedule, error)` returning an overflow-checked copy with `BuyFeeBps`, `SellFeeBps`, `SlippageBps`, and non-nil `*SellTaxOverride` multiplied by `multiplier > 0`.
  - `[krx.go:DefaultKRXSchedule]` — constructs an explicit KRX schedule (`Explicit: true`, `BuyFeeBps: 2`, `SellFeeBps: 2`, `SlippageBps: 10`, `SellTaxOverride: nil`).
- Trading Calendars & Ex-Rights Helper:
  - `[krx.go:IsKRXTradingDay]`, `[krx.go:AddKRXTradingDays]`, `[krx.go:PrevOrSameKRXTradingDay]`, `[krx.go:NextOrSameKRXTradingDay]` — complete 2013–2030 statutory KRX calendar (weekday closures of 2013–2014 match the sessions KODEX 200 traded in the KIS daily bars) (`krxClosures2013To2030`: weekends, solar holidays including July 17 Constitution Day `제헌절` restored from `2026+` with `krxSubSatSunOrOverlap` substitute coverage, Labor Day `05-01`, Seollal/Buddha's Birthday/Chuseok lunar spans, effective-date statutory substitute holidays (none before 2014) compensating single weekday overlaps once, 20 verified election/temporary closures, and weekend-shifted KRX Year-End Closing Day), deterministic solar/substitute/year-end fallback outside `2013..2030` (including `2026+` July 17 and Monday July 18/19 substitutes, and Hangul Day `10-09` closed only when `y <= 1990 || y >= 2013`), and signed/directional trading-day stepping.
  - `[krx.go:KRXExRightsDate]` — returns KRX T+2 ex-rights date `AddKRXTradingDays(PrevOrSameKRXTradingDay(recordDate), -1)` (or zero `timeline.Date{}` when `recordDate.IsZero()`).
  - `[krx.go:IsNYSETradingDay]`, `[krx.go:AddNYSETradingDays]` — allocation-free O(1) NYSE calendar covering weekends, special closures (`2012-10-29`, `2012-10-30`, `2018-12-05`, `2025-01-09`), New Year's Day (Sun Jan 1 observed Mon Jan 2; Sat Jan 1 never closes Fri Dec 31), MLK Day (`y >= 1998`), Washington's Birthday, Good Friday (Gregorian Computus), Memorial Day, Juneteenth (`y >= 2022`), Independence Day, Labor Day, Thanksgiving, and Christmas.
  - `[calendar_nyse.go:USSettlementDate]` — returns the US settlement date of a sale traded on `tradeDate`, counted in NYSE trading days on the cycle in force that day: `T+3` before `2017-09-05`, `T+2` from `2017-09-05` through `2024-05-27`, and `T+1` from `2024-05-28`.

## Invariants
- No implicit or zero-friction cost bypass: `[krx.go:CostSchedule.Validate]` rejects `!c.Explicit` (`ErrMissingCosts`), invalid `Market` (`ErrInvalidMarket`), negative cost fields or KRX `*SellTaxOverride <= 0` (`ErrInvalidCost`), and `BuyFeeBps == 0 && SellFeeBps == 0 && SlippageBps == 0` (`ErrZeroFriction`).
- Checked friction scaling: `[krx.go:CostSchedule.Scaled]` rejects `multiplier <= 0` (`ErrInvalidCost`), checks every multiplication via `fixed.CheckedMul` (`fixed.ErrOverflow`), and allocates an independent `*fixed.Bps` copy when scaling non-nil `SellTaxOverride`.
- Sell-tax resolution precedence: `[krx.go:CostSchedule.SellTaxBpsForMarket]` resolves `eff = market` (or `c.Market` if `market == 0`), never permits a zero or negative `SellTaxOverride` to bypass statutory `[krx.go:KRXSellTaxBps]` on `MarketKRXKOSPI`/`MarketKRXKOSDAQ`, returns `*SellTaxOverride` for non-KRX markets when non-nil, and returns `0` bps for `MarketUS` otherwise.
- Zero-date calendar safety: `IsKRXTradingDay(timeline.Date{}) == false` and `IsNYSETradingDay(timeline.Date{}) == false`; `AddKRXTradingDays`, `PrevOrSameKRXTradingDay`, `NextOrSameKRXTradingDay`, `KRXExRightsDate`, `AddNYSETradingDays`, and `USSettlementDate` all return `timeline.Date{}` when given `timeline.Date{}`.
- Strict KRX tick-grid alignment: `[krx.go:KRXTickSizeWon]` always returns a positive step `>= 1` (clamping `priceWon <= 0` to `1` and switching schedules at `2023-01-25`); `[krx.go:IsOnKRXTickGrid]` requires `price.Ticks() > 0`, exact whole-KRW divisibility (`price.Ticks() % fixed.Scale == 0`), and `won % KRXTickSizeWon(...) == 0`.

## Side Effects
- None. `krxClosures2013To2030` is constructed once at package initialization and never mutated thereafter; all functions and methods in `internal/instrument` are pure deterministic value computations with zero I/O, state mutation, or external effects.

## Verification
- Run: `go test -race ./internal/instrument/...`
