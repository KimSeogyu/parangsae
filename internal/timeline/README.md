# `internal/timeline`

## Overview
`internal/timeline` provides `parangsae`'s unified bitemporal event-timeline kernel and lookahead-prevention primitives. It separates event occurrence time (`EventTs`), public availability time (`AvailableTs`), ingestion receipt time (`ReceivedTs`), and strategy evaluation time (`DecisionTime`) into distinct microsecond types, gates point-in-time data access behind sealed `Causal[T]` tokens (with zero ungated observation accessors), validates causal timestamp ordering on immutable `Fact` streams, exposes a zero-allocation `StreamCursor` for linear `O(F)` replay, and supports binary-searched window splits and sort-skipping counterfactual future mutations.

## Interface
- Microsecond Timestamp Types & Constructors:
  - `[timeline.go:UtcMicros]` — `type UtcMicros int64` (UTC epoch microseconds).
  - `[timeline.go:EventTs]`, `[timeline.go:NewEventTs]`, `[timeline.go:EventTs.Micros]` — domain occurrence timestamp.
  - `[timeline.go:AvailableTs]`, `[timeline.go:NewAvailableTs]`, `[timeline.go:AvailableTs.Micros]` — point-in-time visibility timestamp.
  - `[timeline.go:ReceivedTs]`, `[timeline.go:NewReceivedTs]`, `[timeline.go:ReceivedTs.Micros]` — system receipt timestamp.
  - `[timeline.go:DecisionTime]`, `[timeline.go:NewDecisionTime]`, `[timeline.go:DecisionTime.Micros]` — causal evaluation cutoff timestamp.
  - `[timeline.go:Timestamps]` — `struct { Event EventTs; Available AvailableTs; Received ReceivedTs }`.
- Sentinel Errors:
  - `[timeline.go:ErrInvalidDate]` — returned on malformed date strings.
  - `[timeline.go:ErrInvalidTimestamp]` — returned when `Event <= 0` or `Available <= 0`.
  - `[timeline.go:ErrAcausalTimestamp]` — returned when `Available < Event`.
  - `[timeline.go:ErrInvalidMutation]` — returned by `FutureMutation.After` when a mutated future fact crosses `Available <= cutoff`.
- Calendar Date Value Type & Session Anchors:
  - `[timeline.go:Date]` — immutable calendar date (`year`, `month`, `day` unexported).
  - `[timeline.go:ParseDate]`, `[timeline.go:MakeDate]`, `[timeline.go:DateFromKSTMicros]`, `[timeline.go:DateFromNYMicros]` — parse `"YYYYMMDD"` / `"YYYY-MM-DD"` strings, normalize `(year, month, day)` in UTC, or derive the KST (`UTC+9`) or pure-arithmetic `America/New_York` (`EDT`/`EST`) calendar date from `UtcMicros` with zero `time.LoadLocation`.
  - `[timeline.go:Date.IsZero]`, `[timeline.go:Date.Year]`, `[timeline.go:Date.Month]`, `[timeline.go:Date.Day]`, `[timeline.go:Date.TimeUTC]`, `[timeline.go:Date.Weekday]`, `[timeline.go:Date.ISO]`, `[timeline.go:Date.Compact]`, `[timeline.go:Date.Int]`, `[timeline.go:Date.AddDays]`, `[timeline.go:Date.Before]`, `[timeline.go:Date.After]`, `[timeline.go:Date.Compare]`, `[timeline.go:Date.DaysSince]`.
  - `[timeline.go:Date.KSTDayStartMicros]`, `[timeline.go:Date.KSTMarketOpenMicros]`, `[timeline.go:Date.KSTMarketCloseMicros]`, `[timeline.go:Date.USMarketOpenMicros]`, `[timeline.go:Date.USMarketCloseMicros]` — canonical UTC microsecond day-start and market session anchors (`00:00:00 KST`, `09:00:00 KST` / `00:00:00 UTC`, `15:30:00 KST` / `06:30:00 UTC`, and DST-aware US regular sessions `09:30..16:00 America/New_York`: `13:30:00..20:00:00 UTC` in EDT `UTC-4` vs `14:30:00..21:00:00 UTC` in EST `UTC-5`).
- Sealed Causal Barrier:
  - `[timeline.go:Observation]`, `[timeline.go:NewObservation]`, `[timeline.go:Observation.Timestamps]`, `[timeline.go:Observation.CausalAt]` — wraps a bitemporal value `T` and conditionally unboxes a sealed `Causal[T]` only when `Available <= decision`.
  - `[timeline.go:Causal]`, `[timeline.go:Causal.Available]`, `[timeline.go:Causal.Value]` — sealed capability token proving `Available <= DecisionTime`.
- Bitemporal Fact Stream & Cursor:
  - `[timeline.go:FactKind]` — `uint8` enum with constants `[timeline.go:FactBar]` (`1`), `[timeline.go:FactDisclosure]` (`2`), `[timeline.go:FactCorpAction]` (`3`), `[timeline.go:FactOrderUpdate]` (`4`), `[timeline.go:FactSettlement]` (`5`), and `[timeline.go:FactRiskHalt]` (`6`).
  - `[timeline.go:Fact]` — `struct { TS Timestamps; Seq uint64; Symbol string; Kind FactKind; Payload any }`.
  - `[timeline.go:Stream]`, `[timeline.go:NewStream]`, `[timeline.go:Stream.Len]`, `[timeline.go:Stream.FirstAvailable]`, `[timeline.go:Stream.LastAvailable]`, `[timeline.go:Stream.Cursor]`, `[timeline.go:Stream.CausalSlice]`, `[timeline.go:Stream.DecisionTimes]`, `[timeline.go:Stream.FilterBefore]`, `[timeline.go:Stream.FilterFrom]`, `[future_mutation.go:Stream.MutateFuture]`, `[future_mutation.go:FutureMutation.After]`.
  - `[timeline.go:StreamCursor]`, `[timeline.go:StreamCursor.NextAt]` — monotonic zero-allocation cursor yielding sealed `Causal[Fact]` items with `Available <= decision`.
- JSON Codecs:
  - `[json.go:Date.MarshalJSON]`, `[json.go:Date.UnmarshalJSON]` — ISO `"YYYY-MM-DD"` string codec (`""` for zero `Date`).
  - `[json.go:EventTs.MarshalJSON]`, `[json.go:EventTs.UnmarshalJSON]`, `[json.go:AvailableTs.MarshalJSON]`, `[json.go:AvailableTs.UnmarshalJSON]`, `[json.go:ReceivedTs.MarshalJSON]`, `[json.go:ReceivedTs.UnmarshalJSON]`, `[json.go:DecisionTime.MarshalJSON]`, `[json.go:DecisionTime.UnmarshalJSON]` — JSON `int64` microsecond codecs.

## Invariants
- Type-separated bitemporal axes: `EventTs`, `AvailableTs`, `ReceivedTs`, and `DecisionTime` wrap unexported `us UtcMicros` fields, preventing cross-axis assignment at compile time.
- Sealed lookahead barrier: `Observation[T]` exposes no raw value accessor, and `Causal[T]` contains only unexported fields (`available`, `value`, `sealed`). Valid `Causal` tokens (`sealed == true`) are constructed exclusively inside `internal/timeline` by `[timeline.go:Observation.CausalAt]`, `[timeline.go:StreamCursor.NextAt]`, and `[timeline.go:Stream.CausalSlice]` when `Available <= decision`. Calling `Available()` or `Value()` on a zero-initialized `Causal[T]` panics with `"timeline: unsealed Causal value"`.
- Validated bitemporal ordering: `[timeline.go:NewStream]` rejects any fact with `Event <= 0 || Available <= 0` (`ErrInvalidTimestamp`) or `Available < Event` (`ErrAcausalTimestamp`), defensively copies input facts, and stably sorts them in ascending `(Available.Micros(), Event.Micros(), Seq)` order.
- Linear zero-allocation replay: `[timeline.go:StreamCursor.NextAt]` checks the next unconsumed fact and advances `idx` only while `Available <= decision`, traversing `F` facts in `O(F)` total time with `0` heap allocations across an entire simulation run.
- Exact window & mutation boundaries: `[timeline.go:Stream.FilterBefore]` (`Available < cutoff`) and `[timeline.go:Stream.FilterFrom]` (`Available >= start`) perform binary-searched slice copies without re-sorting. `[future_mutation.go:Stream.MutateFuture]` applies the mutation once to every fact, and `[future_mutation.go:FutureMutation.After]` returns, for any cutoff, a stream of the original facts with `Available <= cutoff` followed by the mutated version of every later fact. It validates each mutated tail fact (returning `ErrInvalidTimestamp`, `ErrAcausalTimestamp`, or `ErrInvalidMutation` if `mf.TS.Available <= cutoff`), copies and re-sorts the tail only when the mutation changed its `(Available, Event, Seq)` order, and otherwise shares both segments, which stay immutable because every accessor clones mutable payloads.
- KST & pure-arithmetic US DST boundary consistency: `[timeline.go:Date.KSTDayStartMicros]` anchors `00:00:00 KST` (`KSTMarketOpenMicros() - 9h`), and `[timeline.go:DateFromKSTMicros]` converts UTC microseconds in `UTC+09:00` so pre-market (`00:00..08:59 KST`) disclosures map to their exact KST calendar date. `[timeline.go:isUSDST]`, `[timeline.go:Date.USMarketOpenMicros]`, `[timeline.go:Date.USMarketCloseMicros]`, and `[timeline.go:DateFromNYMicros]` evaluate US DST purely arithmetically (`2007+`: 2nd Sunday of March to 1st Sunday of November; `1987..2006`: 1st Sunday of April to last Sunday of October; `<1987`: last Sunday of April to last Sunday of October; exact `07:00 UTC` spring-forward and `06:00 UTC` fall-back UTC instants) without calling `time.LoadLocation`.

## Side Effects
- No filesystem, network, environment, lock, or global state side effects. `Stream` constructors and window/mutation methods return fresh copies without mutating caller slices; `[timeline.go:StreamCursor.NextAt]` mutates only its local cursor index, and pointer-receiver `UnmarshalJSON` methods mutate only their target value after decoding succeeds.

## Verification
- Run: `go test -race ./internal/timeline/...`
