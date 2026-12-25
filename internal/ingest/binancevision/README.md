# internal/ingest/binancevision

## Overview
Binance Vision CSV importers for Spot/Perp klines (`LoadKlines`), USD-M Perp funding rates (`LoadFunding`), and joined `markPriceKlines` + `indexPriceKlines` (`LoadMarkIndex`) normalizing 13-digit millisecond and 16-digit microsecond epoch timestamps into `10^12` (`fixed.Int128`) `timeline.Fact` slices.

## Interface
- `type KlineRequest struct`, `func LoadKlines(r io.Reader, req KlineRequest) ([]timeline.Fact, string, error)` (`[kline.go:KlineRequest]`, `[kline.go:LoadKlines]`): Parses Binance Vision kline CSVs, validates `1m`/`5m`/`15m`/`1h`/`1d` intervals (enforcing `00:00 UTC` start on `1d`), chains `PrevClose`, and sets `timeline.FactFlagBarVerifiedRaw` on non-halted raw bars.
- `type FundingRequest struct`, `func LoadFunding(r io.Reader, req FundingRequest) ([]timeline.Fact, error)` (`[funding.go:FundingRequest]`, `[funding.go:LoadFunding]`): Parses Binance Vision funding rate CSVs (supporting signed scientific notation via `fixed.ParseQuantize`) into `timeline.FactFundingRate` facts.
- `type MarkIndexRequest struct`, `func LoadMarkIndex(markReader, indexReader io.Reader, req MarkIndexRequest) ([]timeline.Fact, string, error)` (`[mark_index.go:MarkIndexRequest]`, `[mark_index.go:LoadMarkIndex]`): Joins `markPriceKlines` and `indexPriceKlines` CSVs (`open_time` -> `SourceEvent`, `close_time` -> `SourceAvailable`) into `timeline.FactMarkIndex` facts, failing closed with `ErrTimestampMismatch` on any length, interval, or timestamp mismatch (`[mark_index.go:ErrTimestampMismatch]`).

## Invariants
- Epoch normalization: 13-digit millisecond and 16-digit microsecond timestamps normalize uniformly to UTC microseconds; shorter or out-of-range epochs fail closed (`[funding.go:parseEpochCell]`).
- Raw verification & duplicate rejection: non-halted klines carry `timeline.FactFlagBarVerifiedRaw`; conflicting duplicates at identical timestamps fail closed (`[kline.go:buildKlineFacts]`, `[funding.go:LoadFunding]`, `[mark_index.go:sortAndDedupCloseRows]`).

## Verification
- Run: `go test -race ./internal/ingest/...`
