# `internal/hlmargin`

## Overview
`internal/hlmargin` is a sibling Tier 0 extension package implementing Hyperliquid L1 cross and HIP-3 isolated perpetual margin rules (`spec.AssetSpecProvider` + `spec.AssetSpecPackageContributor`) over `internal/fixed` ([../fixed/README.md](../fixed/README.md)) and `internal/spec` ([../spec/README.md](../spec/README.md)) without modifying `internal/spec` or Phase 1–2 `CourtCodeVersion`.

## Invariants
- Venue isolation: `[margin.go:NewProvider]` returns a provider whose `[margin.go:provider.MarginRules]` map registers only `spec.VenueIDHyperliquid`, leaving Binance, KRX, and US margin rules untouched when combined via `[../spec/rules.go:CombineAssetSpecProviders]`.
- Cross margin (`MarginCross`): `[margin.go:marginRule.InitialMargin]` computes `ceil(|PositionQty + OrderDeltaQty| * MarkPrice / MaxLeverage)` and `[margin.go:marginRule.MaintenanceMargin]` computes `ceil(IM / 2)` (`MulDivCeil` with `1` and `2` raw), falling back to `ctx.Listing.MarginMode` when `ctx.MarginMode` is empty.
- HIP-3 isolated margin (`MarginIsolated`): `[margin.go:marginRule.InitialMargin]` and `[margin.go:marginRule.MaintenanceMargin]` evaluate `max(0, ceil(notional * IMRBps / 10000) - imDeduction)` and `max(0, ceil(notional * MMRBps / 10000) - MaintenanceAmount)`, deriving continuous multi-tier `imDeduction` via `[margin.go:stepDeduction]` when tier `IMDeduction == 0`.
- Fail-closed validation: `[margin.go:resolveMarginSelection]` returns zero when `PositionQty + OrderDeltaQty == 0` and otherwise rejects non-positive `MarkPrice`, empty `MarginTiers`, or unsupported `MarginMode` with `[margin.go:ErrInvalidMarginInput]`.
- Compile-time code identity: `[code_version.go:CodeVersion]` stores the SHA-256 of sorted non-`code_version.go` production sources formatted `"<rel_path>\x00<bytes>\x00"`, exposed via `[margin.go:provider.AssetSpecCodeEntries]` and `[margin.go:provider.AssetSpecCodeSHA256]`.

## Side Effects
- None. `internal/hlmargin` is zero-effect, `no_float`, and `no_clock_wall`.

## Verification
- Run: `go test -count=1 -race ./internal/hlmargin/...`
