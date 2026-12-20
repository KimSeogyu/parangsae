# `internal/instrument`

## Overview
`internal/instrument` encodes venue-specific market microstructure rules, historical transaction tax schedules, explicit execution cost schedules, and trading-day calendars for KRX (`KOSPI`, `KOSDAQ`) and US equity venues using pure fixed-point ([internal/fixed](../fixed/README.md)) and calendar ([internal/timeline](../timeline/README.md)) types.

## Interface
- Venue Regime Enum & Sentinel Errors:
  - `[krx.go:Market]` — `uint8` venue identifier with constants `[krx.go:MarketKRXKOSPI]` (`1`), `[krx.go:MarketKRXKOSDAQ]` (`2`), and `[krx.go:MarketUS]` (`3`).
  - `[krx.go:ErrMissingCosts]` — returned when a `CostSchedule` does not have `Explicit: true`.
  - `[krx.go:ErrInvalidCost]` — returned when any fee, slippage, or sell-tax override basis-point parameter is negative.
  - `[krx.go:ErrInvalidSymbol]` — exported sentinel error for empty instrument symbol validation.
- KRX Microstructure & Statutory Schedule Functions:
  - `[krx.go:KRXTickSizeWon]` — returns the whole-KRW tick size for `(priceWon, market, date)`, modeling the `2023-01-25` unified KRX tick-table reform as well as pre-reform `KOSDAQ` vs `KOSPI` price brackets.
  - `[krx.go:IsOnKRXTickGrid]` — checks whether a `fixed.Price` is a positive whole-KRW amount aligned to `KRXTickSizeWon`.
  - `[krx.go:KRXPriceLimitBps]` — returns daily KRX price-limit band in basis points (`1500` bps before `2015-06-15`; `3000` bps on and after `2015-06-15`).
  - `[krx.go:KRXSellTaxBps]` — returns historical KRX securities transaction tax on sells in basis points by date (`30` bps through `2019-06-02`, `25` bps from `2019-06-03` through `2020`, `23` bps in `2021`–`2022`, `20` bps in `2023`, `18` bps in `2024`, `15` bps in `2025+`).
- Execution Cost Schedule:
  - `[krx.go:CostSchedule]` — `struct { Explicit bool; Market Market; BuyFeeBps, SellFeeBps, SlippageBps fixed.Bps; SellTaxOverride *fixed.Bps }`.
  - `[krx.go:CostSchedule.Validate]` — verifies `Explicit == true` and non-negative cost parameters.
  - `[krx.go:CostSchedule.SellTaxBpsOn]` — resolves effective sell tax on `date` from `SellTaxOverride`, `0` bps for `MarketUS`, or `KRXSellTaxBps`.
  - `[krx.go:CostSchedule.Scaled]` — returns a copy with `BuyFeeBps`, `SellFeeBps`, and `SlippageBps` multiplied by `multiplier` (used for `2x` friction stress tests).
  - `[krx.go:DefaultKRXSchedule]` — constructs an explicit KRX schedule (`Explicit: true`, `BuyFeeBps: 2`, `SellFeeBps: 2`, `SlippageBps: 10`, `SellTaxOverride: nil`).
- Trading Calendars:
  - `[krx.go:IsKRXTradingDay]`, `[krx.go:AddKRXTradingDays]` — KRX weekday and fixed solar holiday/year-end closing calendar (`01-01`, `03-01`, `05-01`, `05-05`, `06-06`, `08-15`, `10-03`, `10-09`, `12-25`, `12-31`) and signed `n`-trading-day stepping.
  - `[krx.go:IsNYSETradingDay]`, `[krx.go:AddNYSETradingDays]` — NYSE weekday and fixed solar holiday calendar (`01-01`, `07-04`, `12-25`) and signed `n`-trading-day stepping.

## Invariants
- No implicit zero-cost fallback: `[krx.go:CostSchedule.Validate]` rejects zero-initialized schedules (`!c.Explicit`) with `[krx.go:ErrMissingCosts]` and rejects any negative `BuyFeeBps`, `SellFeeBps`, `SlippageBps`, or non-nil `*SellTaxOverride` with `[krx.go:ErrInvalidCost]`.
- Friction scaling preserves statutory tax regime: `[krx.go:CostSchedule.Scaled]` multiplies `BuyFeeBps`, `SellFeeBps`, and `SlippageBps` while leaving `Explicit`, `Market`, and `SellTaxOverride` unchanged.
- Sell-tax resolution precedence: `[krx.go:CostSchedule.SellTaxBpsOn]` returns `*SellTaxOverride` whenever non-nil, otherwise `0` bps for `MarketUS`, otherwise `[krx.go:KRXSellTaxBps]`.
- Strict KRX tick-grid alignment: `[krx.go:KRXTickSizeWon]` always returns a positive step `>= 1` (clamping `priceWon <= 0` to `1` and switching schedules at `2023-01-25`); `[krx.go:IsOnKRXTickGrid]` requires `price.Ticks() > 0`, exact whole-KRW divisibility (`price.Ticks() % fixed.Scale == 0`), and `won % KRXTickSizeWon(...) == 0`.
- Calendar stepping semantics: `[krx.go:AddKRXTradingDays]` and `[krx.go:AddNYSETradingDays]` return `d` unchanged when `n == 0`, and for `n != 0` step backward or forward until `|n|` valid trading days have been counted.

## Side Effects
- None. All functions and methods in `internal/instrument` are pure deterministic value computations with zero I/O, state mutation, or external effects.

## Verification
- Run: `go test -race ./internal/instrument/...`
