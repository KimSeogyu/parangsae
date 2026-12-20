# internal/ingest/fchart

## Overview
Naver Finance `fchart` HTTP client and XML parser producing adjusted daily `pit.MarketBar` slices in pure `10^8` fixed-point representation.

## Interface
- `type Client struct` (`[fchart.go:Client]`): HTTP client encapsulating `baseURL` and an internal `*http.Client`.
- `func New(baseURL string) *Client` (`[fchart.go:New]`): Constructs a `Client` defaulting empty `baseURL` to `"https://fchart.stock.naver.com"`, trimming trailing `"/"`, and setting a `20s` HTTP timeout.
- `func (c *Client) FetchDailyAdjusted(ctx context.Context, symbol string, market instrument.Market, count int, maxDate timeline.Date) ([]pit.MarketBar, error)` (`[fchart.go:(*Client).FetchDailyAdjusted]`): Fetches up to `count` daily adjusted bars (defaulting `count <= 0` to `4000`) from `/sise.nhn` and parses the response via `ParseFChartXML`.
- `func ParseFChartXML(xmlBody, symbol string, market instrument.Market, maxDate timeline.Date) ([]pit.MarketBar, error)` (`[fchart.go:ParseFChartXML]`): Extracts `<item data="YYYYMMDD|open|high|low|close|volume">` entries into `[]pit.MarketBar`.

## Invariants
- Pure `10^8` integer fixed-point conversion (`FloatAllowed` excludes `internal/ingest`): OHLCV fields parse via `strconv.ParseInt` into `fixed.PriceFromInt` and `fixed.QtyFromInt` with zero floating-point operations (`[fchart.go:ParseFChartXML]`).
- Every bar emitted by `ParseFChartXML` sets `VerifiedRaw = false` (Naver `fchart` supplies adjusted series rather than dual verified raw/adjusted prices), `AdjClose = RawClose`, `IsHalted = (o == 0 || v == 0)`, and `PrevClose` to the preceding accepted bar's `RawClose` (zero `fixed.Price` on the first accepted bar) (`[fchart.go:ParseFChartXML]`).
- Date ceiling enforcement: when `!maxDate.IsZero()`, any item with `dt.After(maxDate)` is omitted (`[fchart.go:ParseFChartXML]`).
- Malformed `<item>` rows (not 6 pipe-delimited fields, invalid `timeline.ParseDate`, non-integer OHLCV fields, or failing `fixed.PriceFromInt(o)`) are skipped without aborting the slice (`[fchart.go:ParseFChartXML]`).
- `FetchDailyAdjusted` returns an error on any HTTP status code other than `200 OK` (`[fchart.go:(*Client).FetchDailyAdjusted]`).

## Side Effects
- Network (`net`): `(c *Client).FetchDailyAdjusted` performs an outbound HTTP/HTTPS `GET` request to `<baseURL>/sise.nhn?symbol=<symbol>&timeframe=day&count=<count>&requestType=0` with a `20s` client timeout and reads the full body into memory (`[fchart.go:New]`, `[fchart.go:(*Client).FetchDailyAdjusted]`).

## Verification
- Run: `go test -race ./internal/ingest/...`
