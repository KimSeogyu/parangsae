# f1pension

## Overview

`internal/sleeves/f1pension` implements the frozen `F1_PENSION_MONTH_END_REBAL` contrarian month-end pension rebalancing forward-paper sleeve (`package f1pension`). At each market close within the NYSE month-turn active window (last 5 trading days of a month or first 2 trading days of the following month), it measures the month-to-date return spread between an equal-weighted 4-ETF US equity basket (`SPY`, `QQQ`, `IWM`, `MDY`) and an equal-weighted 2-ETF US Treasury bond basket (`TLT`, `IEF`) against 20-day spread volatility, staging dollar-neutral contrarian weights for next-open execution across 4 bps, 10 bps, and 20 bps round-trip friction books.

## Interface

- **Strategy Constants & Universe**:
  - `const StrategyName = "F1_PENSION_MONTH_END_REBAL"`, `TradingDaysYear = 252.0`, `LookbackCalDays = 120`, `IRXSymbol = "^IRX"`, `EquityGrossQtr = 1.0`, `EquityGrossNonQ = 0.80` (`[types.go:StrategyName]`, `[types.go:TradingDaysYear]`, `[types.go:LookbackCalDays]`, `[types.go:IRXSymbol]`, `[types.go:EquityGrossQtr]`, `[types.go:EquityGrossNonQ]`)
  - `var TradeSymbols = []string{"IEF", "IWM", "MDY", "QQQ", "SPY", "TLT"}`, `EquityBasket = []string{"SPY", "QQQ", "IWM", "MDY"}`, `BondBasket = []string{"TLT", "IEF"}` (`[types.go:TradeSymbols]`, `[types.go:EquityBasket]`, `[types.go:BondBasket]`)
  - `var ErrBeforeCalendarBounds` — sentinel error returned when a prior-month-end lookup precedes the 2014 NYSE calendar bound (`[nyse_calendar.go:ErrBeforeCalendarBounds]`)
- **Domain & Ledger Types**:
  - `type Bar struct` — daily raw and split/dividend-adjusted OHLCV bar (`Date`, `Open`, `High`, `Low`, `Close`, `AdjClose`, `AdjOpen`, `Volume`) (`[types.go:Bar]`)
  - `type RatePoint struct` — dated annualized `^IRX` yield percentage (`[types.go:RatePoint]`)
  - `type MarketSeries struct` — common-date aligned multi-asset `AdjOpen`/`AdjClose` matrices and daily risk-free series (`IRXPct`, `RfDaily`) (`[types.go:MarketSeries]`)
  - `type SignalState struct` — close-evaluated F1 signal diagnostics (`ActiveWindow`, `Triggered`, `RebalMonth`, `MTDSpread`, `Sigma20d`, `SignalZ`) and next-open `TargetWeights`, `GrossExposure`, and `CashWeight` (`[types.go:SignalState]`)
  - `type BookState struct` — mark-to-market `Equity`, `Cash`, and per-symbol `Shares` holdings (`[types.go:BookState]`)
  - `type ForwardLedgerRow struct` — serialized forward-paper JSONL row tracking 4bp/10bp/20bp books, `RfCumEquity`, `SPYCumEquity`, turnover, `MaxConserveErr`, and SHA-256 source digests (`[types.go:ForwardLedgerRow]`)
- **NYSE Calendar**:
  - `func IsNYSETradingDay(tm time.Time) bool` and `func IsNYSETradingDate(date string) (bool, error)` (`[nyse_calendar.go:IsNYSETradingDay]`, `[nyse_calendar.go:IsNYSETradingDate]`)
  - `func NextNYSETradingDay(date string) (string, error)`, `func PrevMonthEndTradingDay(date string) (string, error)`, and `func ListNYSETradingDays(startInclusive, endInclusive string) ([]string, error)` (`[nyse_calendar.go:NextNYSETradingDay]`, `[nyse_calendar.go:PrevMonthEndTradingDay]`, `[nyse_calendar.go:ListNYSETradingDays]`)
  - `func TDToMonthEnd(date string) (int, error)` and `func TDFromMonthStart(date string) (int, error)` (`[nyse_calendar.go:TDToMonthEnd]`, `[nyse_calendar.go:TDFromMonthStart]`)
- **Signal Evaluation**:
  - `func EvaluateF1AtClose(ms *MarketSeries, t int) (SignalState, error)` — evaluates the F1 contrarian signal causally on prefix `0..t` for execution on `NextNYSETradingDay(ms.Dates[t])` (`[signal.go:EvaluateF1AtClose]`)
- **Market Data & Source Hashing**:
  - `func NewReadOnlyHTTPClient(timeout time.Duration) *http.Client` (`[data.go:NewReadOnlyHTTPClient]`)
  - `func FetchYahooDaily(client *http.Client, sym string, startUnix, endUnix int64, maxDate string) ([]Bar, []byte, error)` (`[data.go:FetchYahooDaily]`)
  - `func IRXPctToDailyRf(irxPct float64) float64` (`[data.go:IRXPctToDailyRf]`)
  - `func AlignMarketSeries(rawBars map[string][]Bar, irxBars []Bar) (*MarketSeries, error)` and `func CloneMarketSeries(ms *MarketSeries) *MarketSeries` (`[data.go:AlignMarketSeries]`, `[data.go:CloneMarketSeries]`)
  - `func FetchAndCacheLiveLookback(liveCacheDir string, asOfDate string, asOfUTC time.Time) (*MarketSeries, error)` (`[data.go:FetchAndCacheLiveLookback]`)
  - `func ReadBarsCSV(path string) ([]Bar, error)` (`[data.go:ReadBarsCSV]`)
  - `func ComputeSourceHashes(moduleDir string) (map[string]string, string, error)` (`[data.go:ComputeSourceHashes]`)
- **Forward-Paper Engine & Ledger**:
  - `func BuildLiveForwardSnapshot(ms *MarketSeries, asOfDate string, asOfUTC time.Time, moduleDir string, priorRows []ForwardLedgerRow) (ForwardLedgerRow, error)` (`[engine.go:BuildLiveForwardSnapshot]`)
  - `func ReadForwardLedger(ledgerPath string) ([]ForwardLedgerRow, error)` and `func AppendForwardLedgerIdempotent(ledgerPath string, snapshot *ForwardLedgerRow) (bool, error)` (`[engine.go:ReadForwardLedger]`, `[engine.go:AppendForwardLedgerIdempotent]`)
  - `func RunForwardLiveFromMarket(ms *MarketSeries, outDir string, moduleDir string, asOfDate string, asOfUTC time.Time) (ForwardLedgerRow, bool, error)` (`[engine.go:RunForwardLiveFromMarket]`)
  - `func RunForwardLive(outDir, moduleDir, asOfDate string) (ForwardLedgerRow, bool, error)` (`[engine.go:RunForwardLive]`)

## Invariants

- **NYSE Calendar Bounds & Holiday Set**: String-date calendar functions enforce `YYYY-MM-DD` format within `[2014, 2030]`, precomputing observed NYSE holidays (including Juneteenth for `year >= 2022` and special closures `2018-12-05` and `2025-01-09`), whereas `IsNYSETradingDay(tm time.Time)` formats `tm` in `tm`'s location without a `[2014, 2030]` range check; `TDToMonthEnd` and `TDFromMonthStart` reject non-trading input dates (`[nyse_calendar.go:parseDateUTC]`, `[nyse_calendar.go:buildNYSEHolidaySet]`, `[nyse_calendar.go:IsNYSETradingDay]`, `[nyse_calendar.go:TDToMonthEnd]`, `[nyse_calendar.go:TDFromMonthStart]`).
- **Causal Prefix Signal & Contrarian Trigger**: `EvaluateF1AtClose` accesses only indices `0..t`; `ActiveWindow` holds when `NextNYSETradingDay(ms.Dates[t])` has `tdToEnd <= 4 || tdFromStart <= 2` (freezing the spread at prior month-end close during `tdFromStart <= 2` when `tdToEnd > 4`); triggers iff `ActiveWindow`, `endIdx >= 20` with a valid prior month-end anchor `baseIdx < endIdx`, `Sigma20d > 0`, and `|MTDSpread| > Sigma20d` (`|SignalZ| > 1.0`), sizing dollar-neutral `+0.5*gross` / `-0.5*gross` legs with `gross = 1.0` in months `{3, 6, 9, 12}` and `0.80` otherwise, defaulting to 100% cash when untriggered (`[signal.go:EvaluateF1AtClose]`, `[signal.go:computeSpreadAndSigma]`).
- **Strict Common-Date Market Alignment**: `AlignMarketSeries` requires non-empty bars for all 6 `TradeSymbols`, takes their strict date intersection requiring `>= 25` common bars with finite strictly positive `AdjOpen` and `AdjClose`, and causally forward-fills finite non-negative `^IRX` yields (`Date <= d`, `0.0` initial fallback, converted via `IRXPctToDailyRf` which returns `0.0` on non-finite or `<= -100.0` inputs) (`[data.go:AlignMarketSeries]`, `[data.go:IRXPctToDailyRf]`).
- **Close-to-Next-Open Fill & Book Conservation**: `stepBookBar` marks overnight PnL (`AdjClose[t-1] -> AdjOpen[t]`), executes pending close target weights at `AdjOpen[t]` deducting one-way friction `((costBpsRT / 2.0) / 10000.0) * sum(|deltaVal|)`, accrues `RfDaily[t]` on unencumbered cash `max(0, equityPostOpen - grossNotional)`, marks intraday PnL (`AdjOpen[t] -> AdjClose[t]`), enforces finite positive equity at every sub-step, and tracks running maximum flow-vs-equity discrepancy in `MaxConserveErr` (`[engine.go:stepBookBar]`, `[engine.go:cloneBook]`, `[engine.go:BuildLiveForwardSnapshot]`).
- **Bar Monotonicity & Idempotent Ledger Appends**: `BuildLiveForwardSnapshot` rejects market bar date regression (`sig.LastBarDate < prior.LastMarketBarDate`) and freezes books/weights when `sig.LastBarDate == prior.LastMarketBarDate`; `AppendForwardLedgerIdempotent` deduplicates by `AsOfDate` (overwriting `*snapshot` with the existing row and returning `(false, nil)`) and refuses with `ErrForwardLedgerOrder` a new `AsOfDate` that is unparseable or not strictly after every existing row (`[ledger.go:checkAsOfAfterLedger]`), `RunForwardLive` applies the same check before fetching, while `RunForwardLiveFromMarket` and `RunForwardLive` return `(existingRow, false, nil)` after ensuring the dated allocation snapshot exists (`[engine.go:BuildLiveForwardSnapshot]`, `[engine.go:AppendForwardLedgerIdempotent]`, `[engine.go:RunForwardLiveFromMarket]`, `[engine.go:RunForwardLive]`).

## Side Effects

- **Outbound HTTP (`net/http`)**: `FetchYahooDaily` (invoked by `FetchAndCacheLiveLookback` and `RunForwardLive`) issues HTTP `GET` requests (8 MiB response cap) to `https://query1.finance.yahoo.com/v8/finance/chart/<sym>` for `TradeSymbols` and `^IRX`, loading exchange timezone metadata via `time.LoadLocation` (`[data.go:FetchYahooDaily]`, `[data.go:FetchAndCacheLiveLookback]`).
- **Filesystem Cache & Ledger Writes (`os`)**:
  - `FetchAndCacheLiveLookback` creates `<liveCacheDir>` (`0o755`) and writes raw `yf_<sanitized_sym>.json` and normalized `yf_<sanitized_sym>.csv` files (`yahooCacheFileName` maps `^` -> `IDX_` and `-` -> `_`) (`[data.go:yahooCacheFileName]`, `[data.go:FetchAndCacheLiveLookback]`, `[data.go:writeBarsCSV]`).
  - `RunForwardLive` and `RunForwardLiveFromMarket` create `<outDir>` (`0o755`), append newline-delimited JSON records to `<outDir>/forward_ledger.jsonl` by atomically rewriting the unchanged prior bytes plus the new line (`forward.WriteFileAtomic`, `0o600`), and write `<outDir>/latest_allocation_<YYYY_MM_DD>.json` (`forward.WriteFileAtomic`, `0o600`) when newly appended, absent on disk, or not valid JSON (`[engine.go:AppendForwardLedgerIdempotent]`, `[engine.go:writeSnapshotIfNeeded]`, `[engine.go:RunForwardLiveFromMarket]`, `[engine.go:RunForwardLive]`).
  - `ComputeSourceHashes` recursively reads `*.go` files under `moduleDir`, and `ReadForwardLedger` / `ReadBarsCSV` read existing ledger and CSV files (`[data.go:ComputeSourceHashes]`, `[data.go:ReadBarsCSV]`, `[engine.go:ReadForwardLedger]`).
- **Package-Level State & Clock**: `nyseHolidayCache` and `nyseSpecialClosures` initialize at package load (`[nyse_calendar.go:nyseHolidayCache]`), `TradeSymbols`/`EquityBasket`/`BondBasket` are package-level slices (`[types.go:TradeSymbols]`), and `RunForwardLive` reads `time.Now().UTC()` (`[engine.go:RunForwardLive]`).

## Verification

- Run: `go test -race ./internal/sleeves/f1pension/...`
