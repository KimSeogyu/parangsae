# `internal/event/governance`

## Overview
Korean OpenDART dividend, general-meeting (AGM), and audit-opinion disclosure parser extracting share-class-aware DPS, record dates, cumulative-voting/shareholder-proposal flags, and unnegated audit opinions into typed `Doc` payloads.

## Interface
- `type EventKind string` (`[governance.go:EventKind]`): Constants `EventDividend`, `EventAGM`, and `EventAudit` (`[governance.go:EventDividend]`).
- `type Doc struct` (`[governance.go:Doc]`): Typed disclosure detail holding `Kind`, `RecordDate`, `DPS`, `HasCumulativeVoting`, `HasShareholderProposal`, `AuditOpinion`, and `IsAmendment`; implements `event.DisclosureDetail` via `[governance.go:Doc.DisclosureFamily]` (`event.FamilyGovernance`).
- `type Parser struct` (`[governance.go:Parser]`): Implements `event.Parser` via `[governance.go:Parser.Family]`, `[governance.go:Parser.Matches]`, and `[governance.go:Parser.Parse]`.

## Invariants
- Share-class-aware DPS extraction: `[extract.go:extractDPSForStock]` distinguishes common vs preferred KRX tickers (`[extract.go:isPreferredKRXCode]`, 6th digit `!= '0'`) across pipe-table (`[extract.go:extractTableDPS]`), inline (`[extract.go:extractInlineDPS]`), and unlabeled (`[extract.go:extractUnlabeledDPS]`) dividend sections.
- Negation-safe audit opinion classification: `[extract.go:extractAuditOpinion]` strips negated parenthetical blocks (`[extract.go:stripNegatedParens]`), avoids matching `"적정"` inside `"부적정"`, rejects trailing negation cues (`[extract.go:isOpinionNegated]`), and picks the earliest unnegated opinion (`disclaimer`, `adverse`, `qualified`, `unqualified`).
- Pure fixed-point / effect-free boundary: zero floating-point arithmetic, wall clocks, or external I/O.

## Side Effects
- None (pure string/regex parsing with lazy-compiled `event.LazyPattern` patterns).

## Verification
- Run: `go test -count=1 -race ./internal/event/governance`
