# internal/event

## Overview
Core corporate-event disclosure taxonomy, `Parser` contract, and bitemporal `timeline.Fact` converter (`ToDisclosureFact`) anchoring parsed Korean exchange disclosures (`initial -> amendment -> result/withdrawal`) onto the point-in-time event timeline.

## Interface
- `type Family string` (`[event.go:Family]`): Event family identifier with constants `FamilyTender` (`"tender"`, `[event.go:FamilyTender]`), `FamilyRights` (`"rights"`, `[event.go:FamilyRights]`), `FamilyBuyback` (`"buyback"`, `[event.go:FamilyBuyback]`), and `FamilyAdmin` (`"admin"`, `[event.go:FamilyAdmin]`).
- `type ParsedDisclosure struct` (`[event.go:ParsedDisclosure]`): Normalized disclosure envelope holding `Family`, `RceptNo`, `Supersedes`, `StockCode`, `ReportName`, `EventDate` (`timeline.Date`), `AvailableTs` (`timeline.AvailableTs`), and family-specific `Detail` (`any`).
- `type Parser interface` (`[event.go:Parser]`): Family disclosure parser contract requiring `Family() Family`, `Matches(reportName string) bool`, and `Parse(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (ParsedDisclosure, error)`.
- `func ToDisclosureFact(d ParsedDisclosure, seq uint64) timeline.Fact` (`[event.go:ToDisclosureFact]`): Converts a `ParsedDisclosure` and monotonic sequence number `seq` into an immutable `timeline.Fact` (`Kind: timeline.FactDisclosure`) carrying a `pit.DisclosureRecord` payload.
- Child event-family parser packages:
  - `rights`: [./rights/README.md](./rights/README.md) - Production Korean OpenDART rights offering (`유상증자결정`, `[기재정정]`/`[발행조건확정]`/`철회`) disclosure parser (`rights.Parser`, `RightsOfferingDoc`), KRX T+2 ex-rights date resolver (`ComputeKRXExRightsDate`), and fixed-point theoretical ex-rights price calculator (`TheoreticalExRightsPrice`).
  - `tender`: [./tender/README.md](./tender/README.md) - Production Korean OpenDART tender offer (`공개매수신고서`, `공개매수정정신고서`, `공개매수결과보고서`, `공개매수철회신고서`) disclosure parser (`tender.Parser`, `OfferDoc`, `ResultDoc`) and fixed-point offer spread calculator (`DiscountBps`).

## Invariants
- Pure fixed-point and effect-free boundary (`[spec/arch/ArchitecturePolicy.tla:FloatAllowed]`, `[spec/arch/ArchitecturePolicy.tla:AllowedEffects]`): `internal/event` and its subpackages forbid `float32`/`float64`, `unsafe`, and all `"env"`, `"fs_write"`, `"net"`, and `"process"` effects, depending only on `internal/fixed`, `internal/timeline`, `internal/instrument`, and `internal/pit`.
- Bitemporal KST market-close anchoring: `ToDisclosureFact` always anchors `EventTs` to `timeline.NewEventTs(d.EventDate.KSTMarketCloseMicros())` and defaults a zero `d.AvailableTs` (`d.AvailableTs.Micros() == 0`) to `timeline.NewAvailableTs(d.EventDate.KSTMarketCloseMicros())` (`[event.go:ToDisclosureFact]`).
- Fact-to-PIT payload consistency: `ToDisclosureFact` sets `Fact.Kind = timeline.FactDisclosure`, `Fact.Symbol = d.StockCode`, `Fact.TS.Received = timeline.NewReceivedTs(avTs.Micros())`, and mirrors `EventTs`, `AvailableTs`, `RceptNo`, `Supersedes`, `StockCode`, `ReportName`, and `Detail` identically into the `pit.DisclosureRecord` payload (`[event.go:ToDisclosureFact]`).

## Side Effects
- None (pure value construction and bitemporal timestamp derivation; zero I/O, network, environment, or filesystem mutations).

## Verification
- Run: `go test -race ./internal/event/...`
