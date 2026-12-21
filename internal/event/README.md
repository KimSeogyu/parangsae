# internal/event

## Overview
Core corporate-event disclosure taxonomy, `Parser` contract, and bitemporal `timeline.Fact` converter (`ToDisclosureFact`) anchoring parsed Korean exchange disclosures (`initial -> amendment -> result/withdrawal`) onto the point-in-time event timeline.

## Interface
- `type Family string` (`[event.go:Family]`): Event family identifier with constants `FamilyTender` (`"tender"`, `[event.go:FamilyTender]`), `FamilyRights` (`"rights"`, `[event.go:FamilyRights]`), `FamilyBuyback` (`"buyback"`, `[event.go:FamilyBuyback]`), and `FamilyAdmin` (`"admin"`, `[event.go:FamilyAdmin]`).
- `type ParsedDisclosure struct` (`[event.go:ParsedDisclosure]`): Normalized disclosure envelope holding `Family`, `RceptNo`, `Supersedes`, `StockCode`, `ReportName`, `EventDate` (`timeline.Date`), `AvailableTs` (`timeline.AvailableTs`), and family-specific `Detail` (`any`).
- `type Parser interface` (`[event.go:Parser]`): Family disclosure parser contract requiring `Family() Family`, `Matches(reportName string) bool`, and `Parse(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (ParsedDisclosure, error)`.
- `func ToDisclosureFact(d ParsedDisclosure, seq uint64) timeline.Fact` (`[event.go:ToDisclosureFact]`): Converts a `ParsedDisclosure` and monotonic sequence number `seq` into an immutable `timeline.Fact` (`Kind: timeline.FactDisclosure`) carrying a `pit.DisclosureRecord` payload.
- `func IsValidRceptNoDigits(cand string) bool` (`[event.go:IsValidRceptNoDigits]`): Validates 14-digit ASCII OpenDART `rcept_no` tokens with a valid calendar `YYYYMMDD` prefix in `1990..2100`.
- `func IsAmendmentTitle(reportName string) bool` (`[event.go:IsAmendmentTitle]`): Reports whether a disclosure report title marks an amendment or finalization (`"정정"` or `"발행조건확정"`).
- `func ExtractParentRceptNo(plainText, selfRceptNo string) string` (`[event.go:ExtractParentRceptNo]`): Single authoritative parent `rcept_no` extractor shared across `internal/event/*` and `internal/ingest/opendart`, requiring explicit parent-citation anchors (`최초`, `접수번호`, `기제출`, `정정대상`, `원신고서`, `원공시`, `직전`, `관련공시`, `차정정`), enforcing `cand < selfRceptNo`, rejecting 30-rune rival cues (`대항`, `경쟁`, `상대방`), and performing zero unanchored fallback.
- Child event-family parser packages:
  - `rights`: [./rights/README.md](./rights/README.md) - Production Korean OpenDART rights offering (`유상증자결정`, `[기재정정]`/`[발행조건확정]`/`철회`) disclosure parser (`rights.Parser`, `RightsOfferingDoc`), KRX T+2 ex-rights date resolver (`ComputeKRXExRightsDate`), and fixed-point theoretical ex-rights price calculator (`TheoreticalExRightsPrice`).
  - `tender`: [./tender/README.md](./tender/README.md) - Production Korean OpenDART tender offer (`공개매수신고서`, `공개매수정정신고서`, `공개매수결과보고서`, `공개매수철회신고서`) disclosure parser (`tender.Parser`, `OfferDoc`, `ResultDoc`) and fixed-point offer spread calculator (`DiscountBps`).

## Invariants
- Pure fixed-point and effect-free boundary (`[spec/arch/ArchitecturePolicy.tla:FloatAllowed]`, `[spec/arch/ArchitecturePolicy.tla:AllowedEffects]`): `internal/event` and its subpackages forbid `float32`/`float64`, `unsafe`, and all `"env"`, `"fs_write"`, `"net"`, and `"process"` effects, depending only on `internal/fixed`, `internal/timeline`, `internal/instrument`, and `internal/pit`.
- Bitemporal KST market-close anchoring: `ToDisclosureFact` always anchors `EventTs` to `timeline.NewEventTs(d.EventDate.KSTMarketCloseMicros())` and defaults a zero `d.AvailableTs` (`d.AvailableTs.Micros() == 0`) to `timeline.NewAvailableTs(d.EventDate.KSTMarketCloseMicros())` (`[event.go:ToDisclosureFact]`).
- Fact-to-PIT payload consistency: `ToDisclosureFact` sets `Fact.Kind = timeline.FactDisclosure`, `Fact.Symbol = d.StockCode`, `Fact.TS.Received = timeline.NewReceivedTs(avTs.Micros())`, and mirrors `EventTs`, `AvailableTs`, `RceptNo`, `Supersedes`, `StockCode`, `ReportName`, and `Detail` identically into the `pit.DisclosureRecord` payload (`[event.go:ToDisclosureFact]`).
- Strict anchored parent `rcept_no` extraction without rival bleed: `ExtractParentRceptNo` never falls back to unanchored 14-digit prose numbers, excludes any token preceded within 30 runes by rival cues (`대항`, `경쟁`, `상대방`), and enforces `Supersedes < selfRceptNo` (`[event.go:ExtractParentRceptNo]`).

## Side Effects
- None (pure value construction and bitemporal timestamp derivation; zero I/O, network, environment, or filesystem mutations).

## Verification
- Run: `go test -race ./internal/event/...`
- `ExtractParentRceptNo` checks rival cues across the full 80-rune current line and rejects 14-digit timestamps preceded by time cues (`일시`, `시각`, `시간`) unless `접수번호` is attached to the token (`[event.go:ExtractParentRceptNo]`). Shared amendment-table helpers: `IsAmendmentReasonHeading`, `IsAmendmentValueOnlyLine`, `NextAmendmentValueLine`, `SplitTwoClauseCells`.
