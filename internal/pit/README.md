# `internal/pit`

## Overview
`internal/pit` enforces point-in-time (PIT) data hygiene, incremental `O(1)`-amortized causal disclosure amendment resolution with cycle/duplicate detection, complete KRX market bar tradability and raw-price checks, same-day amendment-aware SEC filing selection, split-adjusted share normalization, and yield sanity bounds across [internal/fixed](../fixed/README.md), [internal/timeline](../timeline/README.md), and [internal/instrument](../instrument/README.md).

## Invariants
- Acyclic causal disclosure supersession: `[disclosure.go:DisclosureIndex.Add]` rejects empty `RceptNo` (`ErrEmptyRceptNo`), duplicate `RceptNo` (`ErrSupersedesCycle`), self-loops, and `k`-hop `Supersedes` cycles (`ErrSupersedesCycle`) before mutating index state. Active records are maintained in strict ascending `(AvailableTs.Micros(), RceptNo)` order via an `O(1)` tail-append fast path (or `O(log D)` binary-searched insertion/removal), and `[disclosure.go:DisclosureIndex.Active]` returns a defensive slice copy with zero sorting. `[disclosure.go:ResolveDisclosuresAt]` filters `AvailableTs <= decision` before feeding `NewDisclosureIndex()`, ensuring future amendments never hide prior filings prematurely.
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
- No filesystem, network, process, environment, or global state side effects. `[disclosure.go:DisclosureIndex.Add]` mutates only the receiver `DisclosureIndex` in memory; all other functions are pure deterministic computations returning fresh slices.

## Verification
- Run: `go test -race ./internal/pit/...`
