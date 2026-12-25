# `internal/event/mezzanine`

## Overview
Korean OpenDART mezzanine bond (`전환사채` CB, `신주인수권부사채` BW, `교환사채` EB) disclosure parser extracting issuance, conversion-price refixing, conversion/exercise, retirement, and resale filings into typed `Doc` payloads.

## Interface
- `type BondKind string` (`[mezzanine.go:BondKind]`): Constants `BondCB`, `BondBW`, and `BondEB` (`[mezzanine.go:BondCB]`).
- `type EventKind string` (`[mezzanine.go:EventKind]`): Constants `EventIssue`, `EventRefix`, `EventConvert`, `EventRetire`, and `EventResale` (`[mezzanine.go:EventIssue]`).
- `type Doc struct` (`[mezzanine.go:Doc]`): Typed disclosure detail holding `Bond`, `Kind`, `PrincipalKRW`, `ConversionPrice`, `PrevPrice`, `FloorPrice`, `FloorRefixBps` (`fixed.Bps`), `NewShares`, `ListingDate`, `IsUpwardRefix`, and `IsAmendment`; implements `event.DisclosureDetail` via `[mezzanine.go:Doc.DisclosureFamily]` (`event.FamilyMezzanine`).
- `type Parser struct` (`[mezzanine.go:Parser]`): Implements `event.Parser` via `[mezzanine.go:Parser.Family]`, `[mezzanine.go:Parser.Matches]`, and `[mezzanine.go:Parser.Parse]`.

## Invariants
- Dual-source refix price extraction: `[refix.go:readRefixPrices]` reads labeled before/after prices first and falls back to pipe-delimited `조정전`/`조정후` tables (`[refix.go:extractRefixTablePrices]`); `[mezzanine.go:Parser.Parse]` sets `IsUpwardRefix` iff `kind == EventRefix && prevPx > 0 && convPx > prevPx`.
- Core-field quarantine tracking: `[mezzanine.go:bondTerms.unread]` reports missing `principal`/`conversion_price`/`new_shares` for `EventIssue`, `prev_price`/`conversion_price` for `EventRefix`, `principal` for `EventResale`, and `new_shares` for `EventConvert`.
- Clock-wall and effect-free initialization: `[mezzanine.go:buildNewSharesLabel]` constructs `newSharesLabel` via a pure package-local builder with zero runtime mutation or external I/O.

## Side Effects
- None (pure string/regex parsing with lazy-compiled `event.LazyPattern` patterns).

## Verification
- Run: `go test -count=1 -race ./internal/event/mezzanine`
