# internal/ingest/fchart

## Overview
Naver Finance `fchart` HTTP client and strict XML parser producing adjusted daily `pit.MarketBar` slices in pure `10^8` fixed-point representation with bounded HTTP reads.

## Interface
- `MaxXMLResponseBytes` (`16 MiB`, `[fchart.go:MaxXMLResponseBytes]`): Maximum allowed HTTP XML response size.
- `ErrInvalidFChartXML`, `ErrMalformedItem`, `ErrResponseTooLarge` (`[fchart.go:ErrInvalidFChartXML]`, `[fchart.go:ErrMalformedItem]`, `[fchart.go:ErrResponseTooLarge]`): Sentinel errors for missing `<chartdata>` roots, malformed `<item>` entries, and oversized HTTP responses.
- `type Client struct` (`[fchart.go:Client]`) and `func New(baseURL string) *Client` (`[fchart.go:New]`): Constructs a `Client` defaulting empty `baseURL` to `"https://fchart.stock.naver.com"`, trimming trailing `"/"`, and setting a `20s` HTTP timeout.
- `func (c *Client) FetchDailyAdjusted(ctx context.Context, symbol string, market instrument.Market, count int, maxDate timeline.Date) ([]pit.MarketBar, error)` (`[fchart.go:(*Client).FetchDailyAdjusted]`): Validates 6-char uppercase alphanumeric KRX `symbol`, URL-escapes `symbol`, fetches up to `count` daily adjusted bars (defaulting `count <= 0` to `4000`) via bounded `GET /sise.nhn`, and parses via `ParseFChartXML`.
- `func ParseFChartXML(xmlBody, symbol string, market instrument.Market, maxDate timeline.Date) ([]pit.MarketBar, error)` (`[fchart.go:ParseFChartXML]`): Validates `<chartdata` root presence and parses `<item data="YYYYMMDD|open|high|low|close|volume">` entries into `[]pit.MarketBar`.

## Invariants
- Pure `10^8` integer fixed-point conversion (`FloatAllowed` excludes `internal/ingest`): all OHLCV fields parse strictly via `strconv.ParseInt` into `fixed.PriceFromInt` and `fixed.QtyFromInt` with zero floating-point operations (`[fchart.go:ParseFChartXML]`).
- Strict fail-closed XML and row validation: `ParseFChartXML` rejects HTML block/error pages lacking `<chartdata` with `ErrInvalidFChartXML`, and rejects any `<item>` missing `data="..."`, not having 6 pipe-delimited fields, failing date/integer/fixed-point conversion, or violating non-halted `Low <= Open,Close <= High` bounds with `ErrMalformedItem` (`[fchart.go:ParseFChartXML]`).
- Unverified adjusted bar tagging & chronological `PrevClose`: every emitted bar sets `VerifiedRaw = false`, `AdjClose = RawClose`, and `IsHalted = (RawOpen.IsZero() || Volume.IsZero())`; `prevClose` advances chronologically on non-zero `RawClose` prior to `maxDate` filtering (`[fchart.go:ParseFChartXML]`).

## Side Effects
- Network (`net`): `(c *Client).FetchDailyAdjusted` performs a read-only outbound `GET` request (`http.NewRequestWithContext(ctx, http.MethodGet, ...)`) bounded by `MaxXMLResponseBytes` (`16 MiB`) (`[fchart.go:(*Client).FetchDailyAdjusted]`).

## Verification
- Run: `go test -race ./internal/ingest/...`
