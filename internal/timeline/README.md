# `internal/timeline`

## Overview
`internal/timeline` provides `parangsae`'s unified bitemporal event-timeline kernel and lookahead-prevention primitives. It separates event occurrence time (`EventTs`), public availability time (`AvailableTs`), ingestion receipt time (`ReceivedTs`), and strategy evaluation time (`DecisionTime`) into distinct microsecond types, gates point-in-time data access behind sealed `Causal[T]` values, and orders immutable `Fact` streams deterministically for replay and prefix/future-mutation causality checks.

## Interface
- Microsecond Timestamp Types & Constructors:
  - `[timeline.go:UtcMicros]` — `type UtcMicros int64` (UTC epoch microseconds).
  - `[timeline.go:EventTs]`, `[timeline.go:NewEventTs]`, `[timeline.go:EventTs.Micros]` — domain occurrence timestamp.
  - `[timeline.go:AvailableTs]`, `[timeline.go:NewAvailableTs]`, `[timeline.go:AvailableTs.Micros]` — point-in-time visibility timestamp.
  - `[timeline.go:ReceivedTs]`, `[timeline.go:NewReceivedTs]`, `[timeline.go:ReceivedTs.Micros]` — system receipt timestamp.
  - `[timeline.go:DecisionTime]`, `[timeline.go:NewDecisionTime]`, `[timeline.go:DecisionTime.Micros]` — causal evaluation cutoff timestamp.
  - `[timeline.go:Timestamps]` — `struct { Event EventTs; Available AvailableTs; Received ReceivedTs }`.
- Calendar Date Value Type & Session Anchors:
  - `[timeline.go:Date]` — immutable UTC calendar date (`year`, `month`, `day` unexported).
  - `[timeline.go:ErrInvalidDate]` — sentinel error returned on malformed date strings.
  - `[timeline.go:ParseDate]`, `[timeline.go:MakeDate]` — parse `"YYYYMMDD"` / `"YYYY-MM-DD"` strings or normalize `(year, month, day)` in UTC.
  - `[timeline.go:Date.IsZero]`, `[timeline.go:Date.Year]`, `[timeline.go:Date.Month]`, `[timeline.go:Date.Day]`, `[timeline.go:Date.TimeUTC]`, `[timeline.go:Date.Weekday]`, `[timeline.go:Date.ISO]`, `[timeline.go:Date.Compact]`, `[timeline.go:Date.Int]`, `[timeline.go:Date.AddDays]`, `[timeline.go:Date.Before]`, `[timeline.go:Date.After]`, `[timeline.go:Date.Compare]`, `[timeline.go:Date.DaysSince]`.
  - `[timeline.go:Date.KSTMarketOpenMicros]`, `[timeline.go:Date.KSTMarketCloseMicros]`, `[timeline.go:Date.USMarketCloseMicros]` — canonical UTC microsecond session timestamps for a trading date.
- Sealed Causal Barrier:
  - `[timeline.go:Observation]`, `[timeline.go:NewObservation]`, `[timeline.go:Observation.Timestamps]`, `[timeline.go:Observation.RawValue]`, `[timeline.go:Observation.CausalAt]` — wraps a bitemporal value `T` and conditionally unboxes a sealed `Causal[T]` at a given `DecisionTime`.
  - `[timeline.go:Causal]`, `[timeline.go:Causal.Available]`, `[timeline.go:Causal.Value]` — sealed capability token proving `Available <= DecisionTime`.
- Bitemporal Fact Stream:
  - `[timeline.go:FactKind]` — `uint8` enum with constants `[timeline.go:FactBar]` (`1`), `[timeline.go:FactDisclosure]` (`2`), `[timeline.go:FactCorpAction]` (`3`), `[timeline.go:FactOrderUpdate]` (`4`), `[timeline.go:FactSettlement]` (`5`), and `[timeline.go:FactRiskHalt]` (`6`).
  - `[timeline.go:Fact]` — `struct { TS Timestamps; Seq uint64; Symbol string; Kind FactKind; Payload any }`.
  - `[timeline.go:Stream]`, `[timeline.go:NewStream]`, `[timeline.go:Stream.Len]`, `[timeline.go:Stream.CausalSlice]`, `[timeline.go:Stream.DecisionTimes]`, `[timeline.go:Stream.FilterBefore]`, `[timeline.go:Stream.MutateAfter]`.
- JSON Codecs:
  - `[json.go:Date.MarshalJSON]`, `[json.go:Date.UnmarshalJSON]` — ISO `"YYYY-MM-DD"` string codec (empty string `""` for zero `Date`).
  - `[json.go:EventTs.MarshalJSON]`, `[json.go:EventTs.UnmarshalJSON]`, `[json.go:AvailableTs.MarshalJSON]`, `[json.go:AvailableTs.UnmarshalJSON]`, `[json.go:ReceivedTs.MarshalJSON]`, `[json.go:ReceivedTs.UnmarshalJSON]`, `[json.go:DecisionTime.MarshalJSON]`, `[json.go:DecisionTime.UnmarshalJSON]` — JSON `int64` microsecond codecs.

## Invariants
- Type-separated bitemporal axes: `EventTs`, `AvailableTs`, `ReceivedTs`, and `DecisionTime` wrap unexported `us UtcMicros` fields (`[timeline.go:EventTs]`, `[timeline.go:AvailableTs]`, `[timeline.go:ReceivedTs]`, `[timeline.go:DecisionTime]`), preventing accidental cross-axis assignment at compile time.
- Sealed lookahead barrier: `Causal[T]` contains only unexported fields (`available`, `value`, `sealed`) and no direct constructor (`[timeline.go:Causal]`). Valid instances (`sealed == true`) are produced exclusively by `[timeline.go:Observation.CausalAt]` and `[timeline.go:Stream.CausalSlice]` when `Available.Micros() <= decision.Micros()`. Calling `[timeline.go:Causal.Available]` or `[timeline.go:Causal.Value]` on a zero-initialized/unsealed `Causal[T]` panics with `"timeline: unsealed Causal value"`.
- Deterministic total ordering & immutability of streams: `[timeline.go:NewStream]` defensively copies input facts and stably sorts them in ascending `(TS.Available.Micros(), TS.Event.Micros(), Seq)` order. `[timeline.go:Stream.DecisionTimes]` emits strictly ascending, deduplicated `DecisionTime` steps for each unique `TS.Available` timestamp.
- Exact prefix and counterfactual cutoff boundaries: `[timeline.go:Stream.CausalSlice]` returns sealed facts with `Available <= decision`; `[timeline.go:Stream.FilterBefore]` returns a copied `*Stream` retaining `Available < cutoff`; `[timeline.go:Stream.MutateAfter]` leaves facts with `Available <= cutoff` untouched, applies `mutate` only to facts with `Available > cutoff`, and re-sorts via `[timeline.go:NewStream]`.
- Strict calendar date parsing & session anchors: `[timeline.go:ParseDate]` accepts only trimmed 8-digit `"20060102"` or 10-character `"2006-01-02"` valid dates (wrapping `[timeline.go:ErrInvalidDate]` otherwise). `[timeline.go:Date.IsZero]` holds iff `year == 0`. Session helpers anchor KST market open at `00:00:00 UTC` (`[timeline.go:Date.KSTMarketOpenMicros]`), KST market close at `06:30:00 UTC` (`[timeline.go:Date.KSTMarketCloseMicros]`), and US market close at `21:00:00 UTC` (`[timeline.go:Date.USMarketCloseMicros]`).

## Side Effects
- No filesystem, network, environment, lock, or global state side effects. `Stream` constructors and transformations return newly allocated copies without mutating caller slices, and pointer-receiver `UnmarshalJSON` methods (`[json.go:Date.UnmarshalJSON]`, `[json.go:EventTs.UnmarshalJSON]`, `[json.go:AvailableTs.UnmarshalJSON]`, `[json.go:ReceivedTs.UnmarshalJSON]`, `[json.go:DecisionTime.UnmarshalJSON]`) mutate only their target struct in memory after decoding succeeds.

## Verification
- Run: `go test -race ./internal/timeline/...`
