# internal/event/rights

## Overview
Stateless Korean rights offering (`유상증자결정`) disclosure parser and fixed-point theoretical ex-rights price calculator implementing `event.Parser` for the `rights` event family.

## Interface
- `type MethodKind string` (`[rights.go:MethodKind]`): Rights offering allotment classification enum with constants `MethodShareholderAllotment` (`"SHAREHOLDER_ALLOTMENT"`, `[rights.go:MethodShareholderAllotment]`), `MethodThirdParty` (`"THIRD_PARTY"`, `[rights.go:MethodThirdParty]`), `MethodGeneralPublic` (`"GENERAL_PUBLIC"`, `[rights.go:MethodGeneralPublic]`), and `MethodUnknown` (`"UNKNOWN"`, `[rights.go:MethodUnknown]`).
- `type RightsOfferingDoc struct` (`[rights.go:RightsOfferingDoc]`): Parsed rights offering disclosure record carrying `RceptNo`, `RceptDate`, `StockCode`, `CorpName`, `ReportName`, `Method`, `NewShares` (`fixed.Qty`), `IssuePrice` (`fixed.Price`), `RecordDate`, `ExRightsDate`, `AllotRatioTicks` (`int64`), `DiscountBps` (`fixed.Bps`), and `IsAmendment`.
- `type Parser struct{}` (`[rights.go:Parser]`): Stateless `event.Parser` implementation providing:
  - `(Parser).Family() event.Family` (`[rights.go:Parser.Family]`): Returns `event.FamilyRights`.
  - `(Parser).Matches(reportName string) bool` (`[rights.go:Parser.Matches]`): Reports whether `reportName` contains `"유상증자결정"`.
  - `(Parser).Parse(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (event.ParsedDisclosure, error)` (`[rights.go:Parser.Parse]`): Wraps `ParseRightsDoc` output into an `event.ParsedDisclosure`.
- `func ParseRightsDoc(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (RightsOfferingDoc, error)` (`[rights.go:ParseRightsDoc]`): Extracts structured rights offering terms, fixed-point quantities/prices/ratios, and KRX record/ex-rights dates from normalized disclosure text.
- `func TheoreticalExRightsPrice(cumPrice, issuePrice fixed.Price, allotRatioTicks int64) (fixed.Price, error)` (`[rights.go:TheoreticalExRightsPrice]`): Computes fixed-point theoretical ex-rights price from cum-rights price, subscription issue price, and `10^8`-scaled allotment ratio ticks.

## Invariants
- Pure `10^8` integer fixed-point math (`FloatAllowed` excludes `internal/event`): all quantities, prices, ratios, and basis-point discounts use `internal/fixed` (`[rights.go:ParseRightsDoc]`, `[rights.go:TheoreticalExRightsPrice]`).
- `(Parser).Parse` always sets `Family` to `event.FamilyRights`, `EventDate` to `doc.RceptDate`, and `Detail` to the `RightsOfferingDoc` value (`[rights.go:Parser.Parse]`).
- `ParseRightsDoc` fails only when `timeline.ParseDate(rceptDt)` fails; unparsed optional regex fields remain zero-valued, `IsAmendment` holds iff `reportName` contains `"기재정정"`, and `NewShares`, `IssuePrice`, and `AllotRatioTicks` are populated only when strictly positive (`> 0`) (`[rights.go:ParseRightsDoc]`).
- `DiscountBps` converts parsed percentage decimal ticks via `fixed.MulDivFloor(ticks, 100, fixed.Scale)` (`[rights.go:ParseRightsDoc]`).
- `RecordDate` is populated only when `year >= 2000`, `1 <= month <= 12`, and `1 <= day <= 31`; whenever `RecordDate` is set, `ExRightsDate` is derived as `instrument.AddKRXTradingDays(doc.RecordDate, -1)` (`[rights.go:ParseRightsDoc]`).
- Allotment method precedence in `classifyMethod` is strictly `MethodShareholderAllotment` (`"주주배정후 실권주 일반공모"`, `"주주배정증자"`, `"주주우선공모"`) > `MethodThirdParty` (`"제3자배정"`) > `MethodGeneralPublic` (`"일반공모증자"`) > `MethodUnknown` (`[rights.go:classifyMethod]`).
- `TheoreticalExRightsPrice` rejects `cumPrice.IsZero() || allotRatioTicks <= 0` with an error and evaluates `floor((cumPrice + floor(issuePrice * allotRatioTicks / fixed.Scale)) * fixed.Scale / (fixed.Scale + allotRatioTicks))` via checked `fixed.MulDivFloor`, `fixed.CheckedAdd`, and `fixed.NewPrice` (`[rights.go:TheoreticalExRightsPrice]`).

## Side Effects
- None (pure in-memory parsing and integer fixed-point arithmetic; zero network, filesystem, environment, or process effects).

## Verification
- Run: `go test -race ./internal/event/...`
