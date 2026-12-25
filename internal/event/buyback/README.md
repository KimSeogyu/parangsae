# `internal/event/buyback`

## Overview
Korean OpenDART treasury-share (`자기주식`) disclosure parser extracting acquisition, trust contract, trust extension/termination, disposal, cancellation, and result filings into typed `Doc` payloads for `internal/event/codec`.

## Interface
- `type ActionKind string` (`[buyback.go:ActionKind]`): Constants `ActionAcquire`, `ActionTrust`, `ActionTrustExtend`, `ActionTrustTerminate`, `ActionDispose`, `ActionCancel`, and `ActionResult` (`[buyback.go:ActionAcquire]`).
- `type DisposalShares struct` (`[disposal.go:DisposalShares]`): Structured disposal share counts split into `Market`, `Block`, `OffMarket`, and `Other`.
- `type Doc struct` (`[buyback.go:Doc]`): Typed disclosure detail implementing `event.DisclosureDetail` via `[buyback.go:Doc.DisclosureFamily]` (`event.FamilyBuyback`).
- `type Parser struct` (`[buyback.go:Parser]`): Implements `event.Parser` via `[buyback.go:Parser.Family]`, `[buyback.go:Parser.Matches]`, and `[buyback.go:Parser.Parse]`.

## Invariants
- Filing classification and amendment preservation: `[buyback.go:Parser.Matches]` requires `"자기주식"` and rejects attachment-only amendments (`event.IsAttachmentOnlyAmendment`). For corrected trust extensions where DART replaces `[연장결정]` with `[기재정정]`, `[buyback.go:amendedTrustAction]` inspects `event.AmendedFilingTitle` to preserve `ActionTrustExtend`.
- Outsider disposal detection: `[disposal.go:movesSharesToOutsider]` flags `IsThirdPartyOrEB` when `DisposalShares.Block > 0`, when off-market/other counterparty rows (`[counterparty.go:disposalCounterparties]`) name any non-employee/non-officer outsider (`[counterparty.go:counterparty.isOutsider]`), or when stated disposal purpose matches `outsideTransferCues` (`교환사채`, `제3자`, `상호지분`, `타법인주식`).
- Quarantine unread tracking: `[buyback.go:unreadTerms]` marks `shares`/`amount` unread on `ActionAcquire`/`ActionDispose`/`ActionCancel` when neither reads a positive value, and `amount` unread on `ActionTrust`, causing `ParsedDisclosure.StreamPayload()` to quarantine incomplete filings.
- Pure fixed-point / effect-free boundary: zero floating-point arithmetic, wall clocks, or external I/O.

## Side Effects
- None (pure string/regex parsing with lazy-compiled `event.LazyPattern` patterns).

## Verification
- Run: `go test -count=1 -race ./internal/event/buyback`
