# internal/event/rights

## Overview
Stateless Korean OpenDART rights offering (`유상증자결정`) disclosure parser, KRX T+2 ex-rights date resolver, and fixed-point theoretical ex-rights price calculator implementing `event.Parser` for the `rights` event family.

## Interface
- `type MethodKind string` (`[rights.go:MethodKind]`): Rights offering allotment classification enum with constants `MethodShareholderAllotment` (`"SHAREHOLDER_ALLOTMENT"`, `[rights.go:MethodShareholderAllotment]`), `MethodThirdParty` (`"THIRD_PARTY"`, `[rights.go:MethodThirdParty]`), `MethodGeneralPublic` (`"GENERAL_PUBLIC"`, `[rights.go:MethodGeneralPublic]`), and `MethodUnknown` (`"UNKNOWN"`, `[rights.go:MethodUnknown]`).
- `type RightsOfferingDoc struct` (`[rights.go:RightsOfferingDoc]`): Parsed rights offering disclosure record carrying `RceptNo`, `RceptDate`, `StockCode`, `CorpName`, `ReportName`, `Method`, `NewShares` (`fixed.Qty`), `IssuePrice` (`fixed.Price`), `RecordDate`, `ExRightsDate`, `AllotRatioTicks` (`int64`), `DiscountBps` (`fixed.Bps`), `IsPreferred`, `IsAmendment`, and `IsWithdrawn`.
- `type Parser struct{}` (`[rights.go:Parser]`): Stateless `event.Parser` implementation providing:
  - `(Parser).Family() event.Family` (`[rights.go:Parser.Family]`): Returns `event.FamilyRights`.
  - `(Parser).Matches(reportName string) bool` (`[rights.go:Parser.Matches]`): Reports whether `reportName` contains `"유상증자결정"` while excluding attachment-only amendments (`"[첨부정정]"`).
  - `(Parser).Parse(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (event.ParsedDisclosure, error)` (`[rights.go:Parser.Parse]`): Wraps `ParseRightsDoc` output into an `event.ParsedDisclosure` and populates `Supersedes` when a valid 14-digit parent `rcept_no` (`parent < rceptNo`) is cited in `plainText`.
- `func ParseRightsDoc(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (RightsOfferingDoc, error)` (`[rights.go:ParseRightsDoc]`): Extracts section-anchored allotment method, multi-row/two-column OpenDART table quantities and confirmed-first issue prices, `<= 8`-decimal truncated fixed-point allotment ratio ticks, amendment/preferred/withdrawn flags, and KRX record/ex-rights dates.
- `func ComputeKRXExRightsDate(recordDate timeline.Date) timeline.Date` (`[rights.go:ComputeKRXExRightsDate]`): Delegates to `instrument.KRXExRightsDate(recordDate)` (`AddKRXTradingDays(PrevOrSameKRXTradingDay(recordDate), -1)`).
- `func TheoreticalExRightsPrice(cumPrice, issuePrice fixed.Price, allotRatioTicks int64) (fixed.Price, error)` (`[rights.go:TheoreticalExRightsPrice]`): Computes fixed-point theoretical ex-rights price from cum-rights price, subscription issue price, and `10^8`-scaled allotment ratio ticks.

## Invariants
- Pure `10^8` integer fixed-point math (`FloatAllowed` excludes `internal/event`): all quantities, prices, ratios, and basis-point discounts use `internal/fixed` (`[rights.go:ParseRightsDoc]`, `[rights.go:TheoreticalExRightsPrice]`).
- `(Parser).Parse` always sets `Family` to `event.FamilyRights`, `EventDate` to `doc.RceptDate`, `Supersedes < rceptNo` when a valid 14-digit parent receipt is cited, and `Detail` to the `RightsOfferingDoc` value (`[rights.go:Parser.Parse]`).
- `IsAmendment` holds iff `reportName` contains `"기재정정"`, `"발행조건확정"`, or `"첨부정정"`; `IsWithdrawn` holds iff `reportName` contains `"철회"` or an amendment cites `"유상증자 철회"` / `"유상증자결정을 철회"` / `"유상증자를 철회"` (`[rights.go:ParseRightsDoc]`).
- Section-anchored `classifyMethod` inspects the 80-rune window immediately following `증자방식` first (and falls back to the earliest match position in `plainText` when `증자방식` is absent), evaluating `주주배정 후 실권주 일반공모` / `주주배정(증자)` / `주주우선공모` (`MethodShareholderAllotment`) ahead of `일반공모` (`MethodGeneralPublic`) and keeping top-level `제3자배정` (`MethodThirdParty`) immune to trailing historical notes (`[rights.go:classifyMethod]`).
- Bounded multi-row & two-column OpenDART table extraction: `NewShares` parses `보통주식` under `신주의 종류와 수` / `신주의 수` (stopping before `액면가액` / `증자전 발행주식총수`) and sets `IsPreferred = true` when `보통주식` is `0`/`-` while `기타주식`/`종류주식`/`우선주식 > 0` or when `stockCode` carries a KRX preferred issue-class suffix (`5 digits + [5-9A-Za-z]`); `IssuePrice` prioritizes finalized `확정발행가액` over `예정발행가액` and `신주발행가액` while never matching `액면가액` or `기준주가` (`[rights.go:extractNewSharesAndPreferred]`, `[rights.go:extractIssuePrice]`).
- `AllotRatioTicks` skips `(주1)` footnote markers after `1주당 신주배정주식수` and truncates fractional digits beyond 8 decimal places via `truncateDecimal8` before `fixed.ParseDecimal` (`[rights.go:ParseRightsDoc]`, `[rights.go:truncateDecimal8]`).
- `RecordDate` is validated via `time.Date` calendar round-trip (`parseStrictYMD`, rejecting invalid dates such as `Feb 31`), and `ExRightsDate` is derived via `ComputeKRXExRightsDate(doc.RecordDate)` (`instrument.KRXExRightsDate`) so weekend and year-end holiday record dates resolve to the exact KRX T+2 ex-rights session (`[rights.go:ParseRightsDoc]`, `[rights.go:ComputeKRXExRightsDate]`).
- `TheoreticalExRightsPrice` rejects `cumPrice.IsZero() || allotRatioTicks <= 0` with an error and evaluates `floor((cumPrice + floor(issuePrice * allotRatioTicks / fixed.Scale)) * fixed.Scale / (fixed.Scale + allotRatioTicks))` via checked `fixed.MulDivFloor`, `fixed.CheckedAdd`, and `fixed.NewPrice` (`[rights.go:TheoreticalExRightsPrice]`).

## Side Effects
- None (pure in-memory parsing and integer fixed-point arithmetic; zero network, filesystem, environment, or process effects).

## Verification
- Run: `go test -race ./internal/event/...`
