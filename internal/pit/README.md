# `internal/pit`

## Overview
`internal/pit` enforces point-in-time (PIT) data hygiene, causal disclosure amendment resolution, KRX market bar tradability checks, SEC filing restatement selection, split-adjusted share normalization, and yield sanity bounds across [internal/fixed](../fixed/README.md), [internal/timeline](../timeline/README.md), and [internal/instrument](../instrument/README.md).

## Interface
- Sentinel Errors:
  - `[pit.go:ErrExtremeYield]` — returned when a yield in basis points falls outside `[0, maxYieldBps]`.
  - `[pit.go:ErrFutureLeak]` — exported sentinel error for future observation leak detection.
- Causal Disclosure Resolution:
  - `[pit.go:DisclosureRecord]` — `struct { RceptNo, Supersedes, StockCode, ReportName string; EventTs timeline.EventTs; AvailableTs timeline.AvailableTs; Payload any }`.
  - `[pit.go:ResolveDisclosuresAt]` — filters `records` visible at `decision` (`AvailableTs <= decision`), removes disclosures superseded by visible amendments, and returns active records sorted by `(AvailableTs, RceptNo)`.
- Market Bar Hygiene:
  - `[pit.go:BarHygiene]` — `uint8` status enum with `[pit.go:BarHygiene.String]` and constants `[pit.go:HygieneOK]` (`"ok"`), `[pit.go:HygieneZeroPrice]` (`"zero_price"`), `[pit.go:HygieneHalted]` (`"halted"`), `[pit.go:HygieneLimitUpLock]` (`"limit_up_lock"`), `[pit.go:HygieneUnverifiedRaw]` (`"unverified_raw_price"`), and `[pit.go:HygieneTickGridDistorted]` (`"tick_grid_distorted"`).
  - `[pit.go:MarketBar]` — `struct { Date timeline.Date; Symbol string; Market instrument.Market; RawOpen, RawHigh, RawLow, RawClose, PrevClose, AdjClose fixed.Price; Volume fixed.Qty; IsHalted, IsDelisted, VerifiedRaw bool }`.
  - `[pit.go:CheckKRXBarHygiene]` — evaluates tradability and raw-price integrity of `bar` for buy/sell side (`isBuy`).
- SEC Point-in-Time Filings, Split Adjustments & Yield Checks:
  - `[pit.go:SECFiling]` — `struct { StartDate, EndDate, FiledDate timeline.Date; ValueTicks int64 }`.
  - `[pit.go:SelectLatestSECPIT]` — selects the latest filing visible on or before `asOf` for each `(StartDate, EndDate)` reporting period, sorted by `(EndDate, StartDate)`.
  - `[pit.go:SplitEvent]` — `struct { Date timeline.Date; Num, Den int64 }`.
  - `[pit.go:AdjustSharesForSplits]` — scales `shares` across splits occurring in `(sharesEnd, asOf]` using integer floor division.
  - `[pit.go:CheckYieldSanity]` — validates `0 <= yieldBps <= maxYieldBps`.

## Invariants
- Causal disclosure supersession: `[pit.go:ResolveDisclosuresAt]` ignores any record with `AvailableTs.Micros() > decision.Micros()` before building the `Supersedes` set, guaranteeing that a future amendment or retraction never hides an initial disclosure prior to the amendment's own `AvailableTs`. Active records are stably ordered by ascending `(AvailableTs.Micros(), RceptNo)`.
- Deterministic bar-hygiene precedence: `[pit.go:CheckKRXBarHygiene]` evaluates failures in strict order using pure fixed-point math:
  1. `RawOpen.IsZero() || RawClose.IsZero()` -> `[pit.go:HygieneZeroPrice]`
  2. `IsHalted || Volume.IsZero()` -> `[pit.go:HygieneHalted]`
  3. `!VerifiedRaw` -> `[pit.go:HygieneUnverifiedRaw]` (blocks backtest/execution fills on backward-adjusted or unverified prices)
  4. For `MarketKRXKOSPI` / `MarketKRXKOSDAQ`: off-grid `RawOpen` or `RawClose` via `instrument.IsOnKRXTickGrid` -> `[pit.go:HygieneTickGridDistorted]`; when `isBuy && RawOpen == RawHigh == RawLow == RawClose && !PrevClose.IsZero()` with positive floored return `>= KRXPriceLimitBps(Date) - 100` bps -> `[pit.go:HygieneLimitUpLock]`
  5. Otherwise `[pit.go:HygieneOK]`.
- Point-in-time SEC period deduplication: `[pit.go:SelectLatestSECPIT]` discards filings where `FiledDate.After(asOf)`, keeps the filing with strictly later `FiledDate` per `(StartDate.Int(), EndDate.Int())` key (preserving first-seen on same-day ties), and sorts output ascending by `(EndDate.Int(), StartDate.Int())`.
- Half-open split adjustment window: `[pit.go:AdjustSharesForSplits]` applies only `SplitEvent` entries with `sp.Date.After(sharesEnd) && !sp.Date.After(asOf)` via `fixed.MulDivFloor(cur, sp.Num, sp.Den)` and validates non-negativity via `fixed.NewQty`.
- Bounded non-negative yield sanity: `[pit.go:CheckYieldSanity]` wraps `[pit.go:ErrExtremeYield]` whenever `yieldBps.Int64() < 0` or `yieldBps.Int64() > maxYieldBps.Int64()`.

## Side Effects
- None. All functions in `internal/pit` are pure deterministic computations that allocate fresh return slices without mutating input slices or performing external I/O.

## Verification
- Run: `go test -race ./internal/pit/...`
