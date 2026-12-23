# `internal/pit`

## Overview
`internal/pit` enforces point-in-time (PIT) data hygiene, incremental `O(1)`-amortized causal disclosure amendment resolution with cycle/duplicate detection, complete KRX market bar tradability and raw-price checks, same-day amendment-aware SEC filing selection, split-adjusted share normalization, and yield sanity bounds across [internal/fixed](../fixed/README.md), [internal/timeline](../timeline/README.md), and [internal/instrument](../instrument/README.md).

## Interface
- Sentinel Errors:
  - `[pit.go:ErrExtremeYield]` — returned when a yield in basis points falls outside `[0, maxYieldBps]`.
  - `[pit.go:ErrFutureLeak]` — exported sentinel error for future observation leak detection.
  - `[pit.go:ErrEmptyRceptNo]` — returned when a `DisclosureRecord` has an empty `RceptNo`.
  - `[pit.go:ErrSupersedesCycle]` — returned on duplicate `RceptNo`, self-loop, or `k`-cycle in `Supersedes`.
  - `[pit.go:ErrInvalidSplitRatio]` — returned by `AdjustSharesForSplits` when an applicable split has `Num <= 0` or `Den <= 0`.
- Causal Disclosure Resolution:
  - `[pit.go:DisclosureRecord]` — `struct { RceptNo, Supersedes, StockCode, ReportName string; EventTs timeline.EventTs; AvailableTs timeline.AvailableTs; Payload any }`.
  - `[pit.go:DisclosureIndex]`, `[pit.go:NewDisclosureIndex]`, `[pit.go:DisclosureIndex.Add]`, `[pit.go:DisclosureIndex.Active]`, `[pit.go:DisclosureIndex.HasRcept]` — incremental point-in-time disclosure index maintaining active (non-superseded) filings in ascending `(AvailableTs.Micros(), RceptNo)` order with zero per-step sorting.
  - `[pit.go:ResolveDisclosuresAt]` — `func ResolveDisclosuresAt(records []DisclosureRecord, decision timeline.DecisionTime) ([]DisclosureRecord, error)` delegating causal records (`AvailableTs <= decision`) to `NewDisclosureIndex()`.
- Market Bar Hygiene:
  - `[pit.go:BarHygiene]` — `uint8` status enum with `[pit.go:BarHygiene.String]` and constants `[pit.go:HygieneOK]` (`"ok"`), `[pit.go:HygieneDelisted]` (`"delisted"`), `[pit.go:HygieneZeroPrice]` (`"zero_price"`), `[pit.go:HygieneInvalidOHLC]` (`"invalid_ohlc"`), `[pit.go:HygieneHalted]` (`"halted"`), `[pit.go:HygieneUnverifiedRaw]` (`"unverified_raw_price"`), `[pit.go:HygieneTickGridDistorted]` (`"tick_grid_distorted"`), `[pit.go:HygieneMissingPrevClose]` (`"missing_prev_close"`), `[pit.go:HygieneLimitUpLock]` (`"limit_up_lock"`), and `[pit.go:HygieneLimitDownLock]` (`"limit_down_lock"`).
  - `[pit.go:MarketBar]` — `struct { Date timeline.Date; Symbol string; Market instrument.Market; RawOpen, RawHigh, RawLow, RawClose, PrevClose fixed.Price; Volume fixed.Qty; IsHalted, IsDelisted, VerifiedRaw bool }` (pure unadjusted PIT OHLCV; zero backward-adjusted price fields).
  - `[pit.go:CheckKRXBarHygiene]` — evaluates tradability, OHLC validity, tick-grid integrity, and limit-up/limit-down locks of `bar` for buy/sell side (`isBuy`).
  - `[close_auction.go:CheckKRXClosingAuctionLock]` — reports whether a KRX closing-auction (MOC) order on `bar` would trade at the day's tick-rounded price limit for buy/sell side (`isBuy`).
- SEC Point-in-Time Filings, Split Adjustments & Yield Checks:
  - `[pit.go:SECFiling]` — `struct { StartDate, EndDate, FiledDate timeline.Date; Form, Accn string; ValueTicks int64 }`.
  - `[pit.go:SelectLatestSECPIT]` — selects the latest filing visible on or before `asOf` per `(StartDate, EndDate)` period with deterministic same-day amendment tie-breaking, sorted by `(EndDate, StartDate)`.
  - `[pit.go:SplitEvent]` — `struct { Date timeline.Date; Num, Den int64 }`.
  - `[pit.go:AdjustSharesForSplits]` — scales `shares` across splits occurring in `(sharesEnd, asOf]` using integer floor division.
  - `[pit.go:CheckYieldSanity]` — validates `0 <= yieldBps <= maxYieldBps`.

## Invariants
- Acyclic causal disclosure supersession: `[pit.go:DisclosureIndex.Add]` rejects empty `RceptNo` (`ErrEmptyRceptNo`), duplicate `RceptNo` (`ErrSupersedesCycle`), self-loops, and `k`-hop `Supersedes` cycles (`ErrSupersedesCycle`) before mutating index state. Active records are maintained in strict ascending `(AvailableTs.Micros(), RceptNo)` order via an `O(1)` tail-append fast path (or `O(log D)` binary-searched insertion/removal), and `[pit.go:DisclosureIndex.Active]` returns a defensive slice copy with zero sorting. `[pit.go:ResolveDisclosuresAt]` filters `AvailableTs <= decision` before feeding `NewDisclosureIndex()`, ensuring future amendments never hide prior filings prematurely.
- Complete deterministic bar-hygiene precedence: `[pit.go:CheckKRXBarHygiene]` evaluates failures in strict order using pure fixed-point math:
  1. `bar.IsDelisted` -> `[pit.go:HygieneDelisted]`
  2. Any of `RawOpen`, `RawHigh`, `RawLow`, `RawClose` `IsZero()` -> `[pit.go:HygieneZeroPrice]`
  3. `RawLow > RawOpen || RawLow > RawClose || RawOpen > RawHigh || RawClose > RawHigh` -> `[pit.go:HygieneInvalidOHLC]`
  4. `bar.IsHalted || bar.Volume.IsZero()` -> `[pit.go:HygieneHalted]`
  5. `!bar.VerifiedRaw` -> `[pit.go:HygieneUnverifiedRaw]`
  6. For `MarketKRXKOSPI` / `MarketKRXKOSDAQ`: any of the four OHLC prices failing `instrument.IsOnKRXTickGrid(px, bar.Market, bar.Date)` -> `[pit.go:HygieneTickGridDistorted]`; when 4-price flat (`RawOpen == RawHigh == RawLow == RawClose`), `PrevClose.IsZero()` -> `[pit.go:HygieneMissingPrevClose]`, `isBuy` positive gain returning `fixed.ErrOverflow` or floored gain `>= KRXPriceLimitBps(Date) - 100` -> `[pit.go:HygieneLimitUpLock]`, and `!isBuy` positive loss returning `fixed.ErrOverflow` or floored loss `>= KRXPriceLimitBps(Date) - 100` -> `[pit.go:HygieneLimitDownLock]`
  7. Otherwise `[pit.go:HygieneOK]`.
- Closing-auction price-limit lock: `[close_auction.go:CheckKRXClosingAuctionLock]` returns `[pit.go:HygieneOK]` for non-KRX markets. With `PrevClose` set, limit-up is `PrevClose * (1 + KRXPriceLimitBps(Date))` floored to whole won and then to the tick of that price, and limit-down is `PrevClose` minus the `KRXPriceLimitBps(Date)` width truncated to whole won and then to the tick of `PrevClose`; a buy closing at or above limit-up returns `[pit.go:HygieneLimitUpLock]` and a sell closing at or below limit-down returns `[pit.go:HygieneLimitDownLock]` (an arithmetic error is treated as locked). Without `PrevClose`, a buy whose `RawClose == RawHigh` or a sell whose `RawClose == RawLow` returns `[pit.go:HygieneMissingPrevClose]`; any other close cannot be at a limit and returns `[pit.go:HygieneOK]`.
- Same-day SEC amendment tie-breaking: `[pit.go:SelectLatestSECPIT]` ignores filings with `FiledDate.After(asOf)`, prefers strictly later `FiledDate` per `(StartDate, EndDate)` period, and breaks equal-`FiledDate` ties by `/A` suffix priority on `Form` (case-insensitive, trimmed), then `f.Accn > cur.Accn` when both are non-empty, then later slice index.
- Half-open split window & yield bounds: `[pit.go:AdjustSharesForSplits]` applies only splits in `(sharesEnd, asOf]`, rejects `Num <= 0 || Den <= 0` with `ErrInvalidSplitRatio`, and scales via `fixed.MulDivFloor`; `[pit.go:CheckYieldSanity]` wraps `ErrExtremeYield` outside `[0, maxYieldBps]`.

## Side Effects
- No filesystem, network, process, environment, or global state side effects. `[pit.go:DisclosureIndex.Add]` mutates only the receiver `DisclosureIndex` in memory; all other functions are pure deterministic computations returning fresh slices.

## Verification
- Run: `go test -race ./internal/pit/...`
