# `internal/ingest/series`

## Overview
Causal CSV parser and decimal metric decoder for daily regime, macro, and KRX flow/credit/short-interest series, emitting validated `[]timeline.SeriesPayload` values in `10^12` (`fixed.Int128`) precision.

## Interface
- `const MaxCSVBytes` (`[series.go:MaxCSVBytes]`): `64 MiB` upper bound enforced on CSV inputs (`[series.go:readBoundedCSV]`).
- `func ParseDecimalMetric(raw string) (fixed.Int128, error)` (`[series.go:ParseDecimalMetric]`): Parses plain signed decimal strings (rejecting scientific notation, commas, whitespace, trailing dots, and `> 12` fractional digits) into `fixed.Int128`.
- `func ParseCSV(r io.Reader) ([]timeline.SeriesPayload, error)` (`[series.go:ParseCSV]`): Parses bounded UTF-8 CSV streams (stripping optional UTF-8 BOM, rejecting NUL bytes) with required columns `date`, `series`, `unit`, `value`, `available_ts` (and optional `symbol`, `revision_id`) into deduplicated `[]timeline.SeriesPayload`.
- `func LoadCSVFile(path string) ([]timeline.SeriesPayload, error)` (`[series.go:LoadCSVFile]`): Opens `path` read-only and delegates to `[series.go:ParseCSV]`.

## Invariants
- Strict fixed-point and unit validation: `[series.go:validateDecimalSyntax]` rejects `> 12` fractional digits with `fixed.ErrPrecisionLoss`; `[series.go:validateSeriesUnit]` enforces suffix-to-unit agreement (`_KRW`, `_USD`, `_SHARES`, `_BPS`, `_RATIO`, `_INDEX`, `_COUNT`); `[series.go:parseCSVRow]` validates `timeline.ValidateSeriesPayload` on every row.
- Causality and KRX symbol hygiene: `[series.go:parseCSVRow]` requires `available_ts >= krxCal.DayStartMicros(dt)` (using `spec.CalendarByName("KRX")`), rejects microsecond integers `< 1_000_000_000_000` in `[series.go:parseAvailableTs]`, and validates KRX symbols via `opendart.ValidateKRXSymbol` for `FLOW_`/`CREDIT_`/`SHORT_`/`LENDING_` series (`[series.go:requiresKRXSymbol]`).
- Conflict-free deduplication: `[series.go:recordUniqueSeries]` deduplicates identical `(date, series, symbol, revision_id)` rows and fails closed on conflicting duplicates with different `Value`, `Unit`, or `AvailableTs`.

## Side Effects
- `[series.go:LoadCSVFile]` performs read-only filesystem access (`os.Open`); zero writes, network calls, or environment reads.

## Verification
- Run: `go test -count=1 -race ./internal/ingest/series`
