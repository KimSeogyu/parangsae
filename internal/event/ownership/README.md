# `internal/event/ownership`

## Overview
Korean OpenDART major-shareholder (`대량보유`, 5% rule) and insider/executive (`임원·주요주주 소유상황`) disclosure parser extracting holding ratios, investment purpose tiers, and checked share deltas into typed `Doc` payloads.

## Interface
- `type ReportKind string` (`[ownership.go:ReportKind]`): Constants `KindMajor5` and `KindInsider` (`[ownership.go:KindMajor5]`).
- `type PurposeTier string` (`[ownership.go:PurposeTier]`): Constants `PurposeUnknown`, `PurposeSimple`, `PurposeGeneral`, and `PurposeManagement` (`[ownership.go:PurposeUnknown]`).
- `type Doc struct` (`[ownership.go:Doc]`): Typed disclosure detail holding `Kind`, `Purpose`, `HolderName`, `PrevRatioBps` (`fixed.Bps`), `CurrRatioBps` (`fixed.Bps`), `DeltaShares`, `IsOnMarketBuy`, and `IsAmendment`; implements `event.DisclosureDetail` via `[ownership.go:Doc.DisclosureFamily]` (`event.FamilyOwnership`).
- `type Parser struct` (`[ownership.go:Parser]`): Implements `event.Parser` via `[ownership.go:Parser.Family]`, `[ownership.go:Parser.Matches]`, and `[ownership.go:Parser.Parse]`.

## Invariants
- Checked integer accumulation and sign normalization: `[ownership.go:parseTxLine]` negates positive share quantities on `"장내매도"`/`"장외매도"` (rejecting `math.MinInt64` with `fixed.ErrOverflow`), and `[ownership.go:parseTxShares]` accumulates multi-row share deltas using `fixed.CheckedAddInt64`, falling back to `증감주식수`/`변동주식수` only when no transaction rows appear.
- Purpose scoping: `[ownership.go:Parser.Parse]` classifies `Purpose` (`[ownership.go:detectPurpose]`) exclusively for `KindMajor5` filings and leaves `KindInsider` as `PurposeUnknown`.
- Pure fixed-point / effect-free boundary: zero floating-point arithmetic, wall clocks, or external I/O.

## Side Effects
- None (pure string/regex parsing with lazy-compiled `event.LazyPattern` patterns).

## Verification
- Run: `go test -count=1 -race ./internal/event/ownership`
