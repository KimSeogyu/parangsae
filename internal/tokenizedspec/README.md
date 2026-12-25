# `internal/tokenizedspec`

## Overview
`internal/tokenizedspec` is a sibling Tier 0 extension package implementing pre-trade and position-level risk rules for synthetic/CEX tokenized equity perpetuals (`spec.AssetSpecProvider` + `spec.AssetSpecPackageContributor`) over `internal/fixed` ([../fixed/README.md](../fixed/README.md)), `internal/timeline` ([../timeline/README.md](../timeline/README.md)), and `internal/spec` ([../spec/README.md](../spec/README.md)) without modifying `internal/spec` or Phase 1–2 `CourtCodeVersion`.

## Invariants
- Asset and currency isolation: `[rules.go:riskRule.CheckEntry]` and `[rules.go:riskRule.MaxPositionAbsQty]` ignore non-`AssetTokenizedEquity` instruments and reject any tokenized equity listing where `Listing.QuoteAsset != Venue.AccountBaseCurrency` with `[rules.go:ErrQuoteCurrencyMismatch]`.
- Pre-trade entry guards (`CheckEntry`): `[rules.go:riskRule.CheckEntry]` unconditionally permits `ReduceOnly` orders, validates `Side` and positive `OrderQty`, and enforces (1) `[rules.go:ErrUnderlyingClosed]` outside active `UnderlyingReferenceCalendar` trading sessions, (2) `[rules.go:ErrPreCloseRampExceeded]` when the strictest active `[rules.go:RampStep]` leverage or portfolio gross notional cap is exceeded, and (3) `[rules.go:ErrOracleDivergence]` when `MarkPrice <= 0`, `UnderlyingRefClose <= 0`, or `|MarkPrice - UnderlyingRefClose| / UnderlyingRefClose > MaxOracleDivergenceBps / 10000` (via overflow-safe `big.Int` cross-multiplication).
- Position risk & pre-close de-risking (`MaxPositionAbsQty`): `[rules.go:riskRule.MaxPositionAbsQty]` returns `&zero, nil` before dividing by `MarkPrice` whenever `AccountEquity <= 0`, an active `[rules.go:RampStep]` has `MaxLeverageBps == 0 || MaxGrossNotionalBps == 0`, or the underlying market is closed and the deterministic final ramp step (`[rules.go:finalRampStep]`) has `MaxGrossNotionalBps == 0`. Active positive caps compute `min(levCapQty, grossCapQty)` across `OtherPositionsGrossNotional` and floor-quantize to `Listing.LotStep`.
- Run config validation: `[rules.go:provider.ValidateRunConfig]` validates `barInterval` (`"1m"|"5m"|"15m"|"1h"|"1d"`), `fillDelayBars >= 0`, and requires `MinutesBeforeClose >= (fillDelayBars + 1) * barDur` for every zero-gross `[rules.go:RampStep]`.
- Compile-time code identity: `[code_version.go:CodeVersion]` stores the SHA-256 of sorted non-`code_version.go` production sources formatted `"<rel_path>\x00<bytes>\x00"`, exposed via `[rules.go:provider.AssetSpecCodeEntries]` and `[rules.go:provider.AssetSpecCodeSHA256]`.

## Side Effects
- None. `internal/tokenizedspec` is zero-effect, `no_float`, and `no_clock_wall`.

## Verification
- Run: `go test -count=1 -race ./internal/tokenizedspec/...`
