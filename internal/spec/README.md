# `internal/spec`

## Overview
`internal/spec` defines the orthogonal 3-layer market specification model (`InstrumentSpec`, `VenueSpec`, `ListingSpec`), Tier 0 domain identifiers and order enums (`Realm`, `InstrumentID`, `CorrelationEnvelope`, `OrderState`), deterministic market calendars (`KRX`, `NYSE`, `24x7`), KRX market rules, and the Phase 3a `AssetSpecProvider` composition seam using pure fixed-point ([internal/fixed](../fixed/README.md)) and calendar ([internal/timeline](../timeline/README.md)) primitives.

## Invariants
- Zero-default fail-closed loading: `[registry.go:LoadRegistry]`, `[registry.go:LoadRegistryFS]`, and `[registry.go:NewRegistry]` decode `spec/markets/*.json` with `DisallowUnknownFields()`, validate `schema_version == 2`, explicitly enforce `[0, 10000]` on every `fixed.Bps` field (including map entries and `MarginTiers`), require positive durations or session counts, reject reverse/overlapping effective spans and immutable asset drift, enforce `MarginAsset == QuoteAsset` on `perp` listings, and enforce `ShortMaintenanceCollateralBps >= 10000` when `AllowShort == true`.
- Explicit collateral haircuts: `[venue.go:HaircutOrDefault]` returns `fixed.BpsFull` (`10000`) for any asset absent from `MarginCollateralHaircutBps`; eligible cash and stablecoins (`KRW`, `USDT`, `USD`, `USDC`) are registered explicitly as `0` in `spec/markets/venues.json`.
- Orthogonal `(InstrumentID, Board)` indexing and synthesis: `[registry.go:Registry.Instrument]`, `[registry.go:Registry.ListingAt]`, and `[registry.go:Registry.ListingsInRange]` resolve unique static non-`*` instruments with empty or matching `Board`, require an explicit `Board` (`ErrBoardRequired`) for multi-board static instruments and 6-character dynamic KRX symbols (`[0-9A-Z]{6}` against `KRX:equity:*` / `KRX:etf:*`), and synthesize read-only `.RT` entitlement specs (`MarginMode = MarginCashOnly`, `AllowShort = false`).
- Deterministic calendars and KRX rules: `[calendar_24x7.go:CalendarByName]` selects `"KRX"`, `"NYSE"` (pure-arithmetic US DST and 13:00 ET early closes), or `"24x7"`; `[calendar_krx.go:KRXEOD1800OffsetMicros]` anchors KRX 18:00 KST relative to `SessionOpenMicros`; `[krx_rules.go:KRXTickSize]`, `[krx_rules.go:KRXPriceLimitBps]`, `[krx_rules.go:KRXExRightsBasePrice]`, `[krx_rules.go:KRXSellTaxBps]`, `[krx_rules.go:BarHygiene]`, `[krx_rules.go:CheckKRXBarHygiene]`, and `[krx_rules.go:CheckKRXClosingAuctionLock]` encode exact historical cutovers, statutory sell-tax rates, bar hygiene checks, and closing-auction price-limit locks.
- Phase 3a sibling composition seam: `[rules.go:CombineAssetSpecProviders]` and `[rules.go:AssetSpecPackageContributor]` merge per-venue `MarginRule`, `PreTradeRiskRule`, `PositionRiskRule`, `ValidateRunConfig`, and sorted package SHA-256 hashes without mutating `internal/spec`.

## Side Effects
- `[registry.go:LoadRegistry]` reads `venues.json`, `instruments.json`, and `listings.json` via `os.DirFS`. All other computations, calendars, and `krxClosures2013To2030` lookups are pure and read-only (`no_clock_wall`, `no_float`).

## Verification
- Run: `go test -race ./internal/spec/...`
