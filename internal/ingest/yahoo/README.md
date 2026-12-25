# internal/ingest/yahoo

## Overview
Zero-API-key Yahoo Finance daily chart JSON fetcher (`FetchDaily`) and adjusted CSV importer (`LoadCSV`) emitting unverified adjusted `timeline.Fact` bars in `10^12` (`fixed.Int128`) fixed-point precision.

## Interface
- `func LoadCSV(r io.Reader, req csv.BarLoadRequest) ([]timeline.Fact, string, error)` (`[yahoo.go:LoadCSV]`): Delegates to `csv.LoadAdjustedOHLCVCSV` skipping `null` rows and keeping `FactFlagBarVerifiedRaw` unset.
- `type FetchConfig struct`, `func FetchDaily(ctx context.Context, cfg FetchConfig) ([]timeline.Fact, error)` (`[yahoo.go:FetchConfig]`, `[yahoo.go:FetchDaily]`): Fetches daily chart JSON from Yahoo Finance, decodes numbers via `json.NewDecoder.UseNumber()` + `fixed.ParseQuantize` (zero floating-point arithmetic), maps timestamps to `VenueSpec.ExecutionCalendar`, and emits `timeline.FactBar` facts with `PrevClose` chaining.

## Invariants
- Adjusted bar tagging: both `LoadCSV` and `FetchDaily` leave `timeline.FactFlagBarVerifiedRaw` unset (`0`) so split-adjusted prices are never treated as raw execution bars (`[yahoo.go:parseYahooBarRow]`).
- Transport security: `FetchDaily` rejects non-HTTPS non-loopback base URLs (`venuehttp.ErrInsecureScheme`), enforces `venuehttp.RefuseRedirects`, and caps response bodies via `venuehttp.ReadBounded` (`[yahoo.go:validateBaseURL]`, `[yahoo.go:FetchDaily]`).

## Verification
- Run: `go test -race ./internal/ingest/...`
