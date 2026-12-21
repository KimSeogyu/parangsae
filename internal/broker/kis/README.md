# internal/broker/kis

## Overview
Korea Investment & Securities (KIS) OpenAPI paper/live broker adapter and dual raw/adjusted daily market-data client implementing OAuth2 token caching, per-endpoint rate pacing, read-only `EGW00201` retry backoff, bounded `16 MiB` HTTP reads, backward multi-page daily OHLCV pagination, symbol market/delisting metadata lookup, and integer fixed-point cash order submission and balance reconciliation.

## Interface
- `BaseURLLive` (`"https://openapi.koreainvestment.com:9443"`), `BaseURLPaper` (`"https://openapivts.koreainvestment.com:29443"`), and `MaxResponseBytes` (`16 MiB`) (`[kis.go:BaseURLLive]`, `[kis.go:BaseURLPaper]`, `[kis.go:MaxResponseBytes]`): Canonical KIS endpoints and HTTP response byte ceiling.
- `ErrMissingCreds`, `ErrAPIRejected`, `ErrResponseTooLarge` (`[kis.go:ErrMissingCreds]`, `[kis.go:ErrAPIRejected]`, `[kis.go:ErrResponseTooLarge]`): Sentinel errors for missing credentials, HTTP/RT_CD broker rejections, and oversized responses.
- `type Config struct` (`[kis.go:Config]`): Client configuration (`Mode`, `BaseURL`, `AppKey`, `AppSecret`, `AccountNo`, `ProdCode`, `TokenCachePath`).
- `type SymbolMeta struct` (`[kis.go:SymbolMeta]`): Active exchange market and delisting status metadata (`Symbol`, `Market`, `StatusCode`, `IsDelisted`).
- `func CredentialStatus(store *secrets.Store, mode execution.Mode) []secrets.FieldStatus`, `func LoadConfigFromEnv(mode execution.Mode) (Config, error)`, `func LoadConfigFromStore(store *secrets.Store, mode execution.Mode) (Config, error)` (`[kis.go:CredentialStatus]`, `[kis.go:LoadConfigFromEnv]`, `[kis.go:LoadConfigFromStore]`): Resolve mode-specific KIS credentials strictly through `secrets.Store`.
- `type Client struct`, `func NewClient(cfg Config) (*Client, error)`, `func (c *Client) Mode() execution.Mode` (`[kis.go:Client]`, `[kis.go:NewClient]`, `[kis.go:(*Client).Mode]`): Construct a thread-safe KIS client with canonical-URL rate pacing and token cache initialization.
- `func (c *Client) FetchDailyDualOHLCV(ctx context.Context, symbol string, market instrument.Market, fromDate, toDate timeline.Date) ([]pit.MarketBar, error)` (`[kis.go:(*Client).FetchDailyDualOHLCV]`): Paginates backward across 100-row KIS chart windows (`tr_id: FHKST03010100`) down to `AddKRXTradingDays(fromDate, -5)` for both raw (`adjFlag="1"`) and adjusted (`adjFlag="0"`) series, seeds Day-1 `PrevClose`, validates OHLC bounds, and emits ascending `pit.MarketBar` slices.
- `func (c *Client) FetchSymbolMeta(ctx context.Context, symbol string) (SymbolMeta, error)` (`[kis.go:(*Client).FetchSymbolMeta]`): Queries `/uapi/domestic-stock/v1/quotations/inquire-price` (`tr_id: FHKST01010100`), mapping `rprs_mrkt_kor_name` to `MarketKRXKOSPI` or `MarketKRXKOSDAQ` (rejecting KONEX/ETN/ETF/ELW/unknown) and `iscd_stat_cls_code == "58"` to `IsDelisted: true`.
- `func (c *Client) FetchCurrentPrice(ctx context.Context, symbol string) (fixed.Price, error)` (`[kis.go:(*Client).FetchCurrentPrice]`): Queries spot `stck_prpr` as `fixed.Price`.
- `func (c *Client) SubmitOrder(reqOrder execution.OrderRequest) (execution.OrderReport, error)`, `func (c *Client) CancelOrder(clientOrderID string) error`, `func (c *Client) FetchAccountState() (execution.AccountState, error)` (`[kis.go:(*Client).SubmitOrder]`, `[kis.go:(*Client).CancelOrder]`, `[kis.go:(*Client).FetchAccountState]`): Order dispatch and balance reconciliation adapters.

## Invariants
- Pure `10^8` integer fixed-point money path & bounded reads: all HTTP responses are bounded by `readBounded(..., MaxResponseBytes)`, and all OHLCV fields parse strictly as base-10 integers without `float32`/`float64` or silent error discarding (`[kis.go:readBounded]`, `[kis.go:(*Client).fetchDailySeries]`).
- Backward pagination & single-page efficiency: `fetchDailySeries` terminates immediately when non-empty rows `< 100` or `!minBatchDate.After(queryFrom)` (preserving exact 1 raw + 1 adj HTTP calls on `< 100`-bar ranges), rejects conflicting duplicate dates, and aborts if `minBatchDate.AddDays(-1)` fails to advance before `curEnd` (`[kis.go:(*Client).fetchDailySeries]`).
- Dual-chart `VerifiedRaw` discipline: `FetchDailyDualOHLCV` seeds `PrevClose` from pre-`fromDate` lookback rows without emitting them, rejects non-halted bars violating `Low <= Open,Close <= High`, sets `Market: market`, and sets `VerifiedRaw = (hasAdj && !adjRow.Close.IsZero() && !isHalted && ohlcValid)` (`[kis.go:(*Client).FetchDailyDualOHLCV]`).
- Mode & retry isolation: `KIS_LIVE_*` (`TTTC*`) is strictly partitioned from virtual/paper (`VTTC*`), and `EGW00201` automatic retries apply exclusively to `doReadOnly`, never `SubmitOrder` (`[kis.go:(*Client).doReadOnly]`, `[kis.go:(*Client).SubmitOrder]`).

## Side Effects
- Credential resolution: `LoadConfigFromEnv` / `LoadConfigFromStore` delegate strictly to `secrets.Store`.
- Token cache disk I/O: Reads `<cacheDir>/kis_token_<mode>_<sha256_6b>.json` and writes atomically (`0600`) via `forward.WriteFileAtomic`.
- Network (`net`) & live order capability (`live_order_submit`): Outbound HTTPS requests to `/oauth2/tokenP`, `/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice`, `/uapi/domestic-stock/v1/quotations/inquire-price`, `/uapi/domestic-stock/v1/trading/inquire-balance`, and `/uapi/domestic-stock/v1/trading/order-cash`.

## Verification
- Run: `go test -race ./internal/broker/...`
