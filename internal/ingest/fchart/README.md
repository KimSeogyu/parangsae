# internal/ingest/fchart

## Overview
Naver Finance `fchart` HTTP client and strict XML parser producing adjusted daily `pit.MarketBar` slices in pure `10^8` fixed-point representation with bounded HTTP reads.

## Interface
- `MaxXMLResponseBytes` (`16 MiB`, `[fchart.go:MaxXMLResponseBytes]`): Maximum allowed HTTP XML response size.
- `ErrInvalidFChartXML`, `ErrMalformedItem`, `ErrResponseTooLarge`, `ErrConflictingDuplicateBar` (`[fchart.go:ErrInvalidFChartXML]`, `[fchart.go:ErrMalformedItem]`, `[fchart.go:ErrResponseTooLarge]`, `[fchart.go:ErrConflictingDuplicateBar]`): Sentinel errors for missing `<chartdata>` roots, malformed `<item>` entries, oversized HTTP responses, and conflicting duplicate dates.
- `type Client struct` (`[fchart.go:Client]`) and `func New(baseURL string) *Client` (`[fchart.go:New]`): Constructs a `Client` defaulting empty `baseURL` to `"https://fchart.stock.naver.com"`, trimming trailing `"/"`, and setting a `20s` HTTP timeout.
- `func (c *Client) FetchDailyAdjustedReport(ctx context.Context, in DailyFetchRequest) ([]pit.MarketBar, []NormalizedRow, error)` (`[fchart.go:(*Client).FetchDailyAdjustedReport]`): Validates 6-char uppercase alphanumeric KRX `in.Symbol`, URL-escapes it, fetches up to `in.Count` daily adjusted bars (defaulting `Count <= 0` to `4000`) via bounded `GET /sise.nhn`, and parses via `ParseFChartXMLReport`; `FetchDailyAdjusted` returns only the bars (`[fchart.go:(*Client).FetchDailyAdjusted]`).
- `func ParseFChartXMLReport(xmlBody, symbol string, market instrument.Market, maxDate timeline.Date) ([]pit.MarketBar, []NormalizedRow, error)` (`[fchart.go:ParseFChartXMLReport]`): Validates `<chartdata` root presence, parses `<item data="YYYYMMDD|open|high|low|close|volume">` entries into `[]pit.MarketBar`, and returns every clamped `High`/`Low` as a date-sorted `NormalizedRow{Date, Field, From, To}` (`[bounds.go:NormalizedRow]`); `ParseFChartXML` returns only the bars (`[fchart.go:ParseFChartXML]`).

## Invariants
- Pure `10^8` integer fixed-point conversion (`FloatAllowed` excludes `internal/ingest`): all OHLCV fields parse strictly via `strconv.ParseInt` into `fixed.PriceFromInt` and `fixed.QtyFromInt` with zero floating-point operations (`[fchart.go:ParseFChartXML]`).
- Strict fail-closed XML and row validation: `ParseFChartXML` rejects HTML block/error pages lacking `<chartdata` with `ErrInvalidFChartXML`, and rejects any `<item>` missing `data="..."`, not having 6 pipe-delimited fields, failing date/integer/fixed-point conversion, or violating `Low <= Open,Close <= High` bounds with `ErrMalformedItem` unless the breach is adjusted rounding drift: a row whose four prices all sit on a KRX tick grid coarser than `1` KRW is provably unadjusted and is never clamped, and any other row clamps `High` up to `max(Open, Close)` and `Low` down to `min(Open, Close)` only when the breach is within `max(1 tick, 2 KRW)` of that edge, reporting each clamp as a `NormalizedRow`; rows after `maxDate` are skipped before any bounds check (`[fchart.go:ParseFChartXMLReport]`, `[bounds.go:normalizeAdjustedOHLC]`).
- Unverified adjusted bar tagging, duplicate-date conflict rejection & chronological `PrevClose`: every emitted bar sets `VerifiedRaw = false` (carrying zero `AdjClose` field on `pit.MarketBar`) and `IsHalted = (RawOpen.IsZero() || Volume.IsZero())`; duplicate `Date` rows (`<= maxDate`) with identical OHLC and `Volume` are deduplicated, while any differing OHLC or `Volume` on the same `Date` fails closed with `ErrConflictingDuplicateBar` (`"fchart: conflicting duplicate bar on YYYY-MM-DD"`); `prevClose` advances chronologically on non-zero `RawClose` (`[fchart.go:ParseFChartXML]`).

## Side Effects
- Network (`net`): `(c *Client).FetchDailyAdjusted` performs a read-only outbound `GET` request (`http.NewRequestWithContext(ctx, http.MethodGet, ...)`) bounded by `MaxXMLResponseBytes` (`16 MiB`) (`[fchart.go:(*Client).FetchDailyAdjusted]`).

## Verification
- Run: `go test -race ./internal/ingest/...`
- Out-of-order safety: parsed bars are sorted ascending by `Date` before `PrevClose` is assigned from the preceding non-zero `RawClose`; rows after `maxDate` never contribute to `PrevClose` (`[fchart.go:ParseFChartXML]`).
