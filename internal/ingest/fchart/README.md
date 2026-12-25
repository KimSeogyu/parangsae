# internal/ingest/fchart

## Overview
Naver Finance `fchart` HTTP client and strict XML parser producing adjusted daily `timeline.BarPayload` slices in pure `10^12` (`fixed.Int128`) fixed-point representation with bounded HTTP reads.

## Invariants
- Pure `10^12` integer fixed-point conversion (`FloatAllowed` excludes `internal/ingest`): all OHLCV fields parse strictly via `strconv.ParseInt` into `fixed.Int128FromInt` with zero floating-point operations (`[fchart.go:ParseFChartXMLReport]`).
- Strict fail-closed XML and row validation: `ParseFChartXMLReport` rejects HTML block/error pages lacking `<chartdata` with `ErrInvalidFChartXML`, and rejects any `<item>` missing `data="..."`, not having 6 pipe-delimited fields, failing date/integer/fixed-point conversion, or violating `Low <= Open,Close <= High` bounds with `ErrMalformedItem` unless the breach is adjusted rounding drift: a row whose four prices all sit on a KRX tick grid coarser than `1` KRW (`spec.KRXTickSize` / `spec.IsOnKRXTickGrid`) is provably unadjusted and is never clamped, and any other row clamps `High` up to `max(Open, Close)` and `Low` down to `min(Open, Close)` only when the breach is within `max(1 tick, 2 KRW)` of that edge, reporting each clamp as a `NormalizedRow`; rows after `window.Through` are skipped before any bounds check, and of the rows before `window.From` only the latest one with a non-zero close is kept, bounds-checked, and emitted as the `PrevClose` baseline (an invalid baseline fails closed instead of falling back to an older row) (`[fchart.go:ParseFChartXMLReport]`, `[bounds.go:normalizeAdjustedOHLC]`).
- Unverified adjusted bar tagging, duplicate-date conflict rejection & chronological `PrevClose`: every emitted bar leaves `timeline.FactFlagBarVerifiedRaw` unset (`0`) and sets `timeline.FactFlagBarHalted` when `Open.IsZero() || Volume.IsZero()`; duplicate `Date` rows inside the window or on the baseline date with identical OHLC and `Volume` are deduplicated, while any differing OHLC or `Volume` on the same `Date` fails closed with `ErrConflictingDuplicateBar` (`"fchart: conflicting duplicate bar on YYYY-MM-DD"`); `prevClose` advances chronologically on non-zero `Close` (`[fchart.go:ParseFChartXMLReport]`).

## Side Effects
- Network (`market_net`): `(c *Client).FetchDailyAdjustedReport` performs a read-only outbound `GET` request (`http.NewRequestWithContext(ctx, http.MethodGet, ..., nil)`) bounded by `MaxXMLResponseBytes` (`16 MiB`) via `venuehttp.ReadBounded`, refusing HTTP redirects (`venuehttp.RefuseRedirects`) and allowing only HTTPS or loopback HTTP base URLs (`[fchart.go:(*Client).FetchDailyAdjustedReport]`).

## Verification
- Run: `go test -race ./internal/ingest/...`
- Out-of-order safety: parsed bars are sorted ascending by `Date` before `PrevClose` is assigned from the preceding non-zero `Close`; rows after `window.Through` never contribute to `PrevClose` (`[fchart.go:ParseFChartXMLReport]`).
