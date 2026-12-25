# internal/ingest/csv

## Overview
Causal CSV importers for raw OHLCV bars (`LoadOHLCVCSV`), adjusted OHLCV bars (`LoadAdjustedOHLCVCSV`), FX spot conversion rates (`LoadFXCSV`), and point-in-time universe listing status transitions (`LoadUniverseStatusCSV`) emitting `10^12` (`fixed.Int128`) `timeline.Fact` slices.

## Interface
- `type BarLoadRequest struct`, `func LoadOHLCVCSV(r io.Reader, req BarLoadRequest) ([]timeline.Fact, string, error)`, `func LoadAdjustedOHLCVCSV(r io.Reader, req BarLoadRequest) ([]timeline.Fact, string, error)` (`[csv.go:BarLoadRequest]`, `[csv.go:LoadOHLCVCSV]`, `[csv.go:LoadAdjustedOHLCVCSV]`): Parse UTF-8/CP949 OHLCV CSVs with `ExpectedInterval` or spacing-inferred interval (`1m`/`5m`/`15m`/`1h`/`1d`), resolving session timestamps against `VenueSpec.ExecutionCalendar` (`KRX`, `NYSE`, `24x7`) and chaining `PrevClose`.
- `func LoadFXCSV(r io.Reader, interner spec.MutableInterner) ([]timeline.Fact, error)` (`[fx.go:LoadFXCSV]`): Parses `ts_utc,from_asset,to_asset,rate` CSV rows (RFC 3339 or Unix ms/us) into `timeline.FactFXRate` facts keyed by `FX:fx:<FROM>/<TO>`.
- `func LoadUniverseStatusCSV(r io.Reader, interner spec.MutableInterner) ([]timeline.Fact, error)` (`[universe_status.go:LoadUniverseStatusCSV]`): Parses `ts_utc,venue,market_type,board,native_symbol,status` CSV rows into `timeline.FactUniverseStatus` facts (`listed` -> `UniverseListed`, `halted` -> `UniverseHalted`, `delisted` -> `UniverseDelisted`).

## Invariants
- Raw vs. adjusted verification flag: `LoadOHLCVCSV` sets `timeline.FactFlagBarVerifiedRaw` on non-halted raw bars (`Open > 0 && Volume > 0`) and `timeline.FactFlagBarHalted` otherwise; `LoadAdjustedOHLCVCSV` skips `"null"` cells and leaves `timeline.FactFlagBarVerifiedRaw` unset (`0`) (`[csv.go:parseRowBarValues]`).
- Bounded reads & duplicate rejection: all readers cap input at `MaxCSVBytes` (`64 MiB`) via `venuehttp.ReadBounded`, reject NUL bytes, and reject conflicting duplicates at identical timestamps (`[fx.go:readBoundedCSVText]`, `[bar_interval.go:rowsToBarFacts]`).

## Verification
- Run: `go test -race ./internal/ingest/...`
