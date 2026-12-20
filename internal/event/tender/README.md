# internal/event/tender

## Overview
Stateless Korean tender offer (`공개매수신고서`) disclosure parser and fixed-point offer premium/discount basis-point calculator implementing `event.Parser` for the `tender` event family.

## Interface
- `type ConditionKind string` (`[tender.go:ConditionKind]`): Tender offer purchase condition enum with constants `ConditionUnconditionalFull` (`"UNCONDITIONAL_FULL"`, `[tender.go:ConditionUnconditionalFull]`), `ConditionConditionalMinCancel` (`"CONDITIONAL_MIN_CANCEL"`, `[tender.go:ConditionConditionalMinCancel]`), `ConditionPartialProRata` (`"PARTIAL_PRORATA"`, `[tender.go:ConditionPartialProRata]`), and `ConditionUnknown` (`"UNKNOWN"`, `[tender.go:ConditionUnknown]`).
- `type OfferDoc struct` (`[tender.go:OfferDoc]`): Parsed tender offer disclosure record carrying `RceptNo`, `RceptDate`, `StockCode`, `CorpName`, `ReportName`, `IsCash`, `IsShareSwap`, `IsPreferred`, `OfferPrice` (`fixed.Price`), `TargetShares` (`fixed.Qty`), `TargetPctBps` (`fixed.Bps`), `Condition` (`ConditionKind`), `StartDate`, `EndDate`, `SettleDate`, and `IsAmendment`.
- `type ResultDoc struct` (`[tender.go:ResultDoc]`): Tender offer outcome record carrying `RceptNo`, `RceptDate`, `StockCode`, `OfferPrice` (`fixed.Price`), `TargetShares` (`fixed.Qty`), `TenderedShares` (`fixed.Qty`), `BoughtShares` (`fixed.Qty`), and `WasCancelled`.
- `type Parser struct{}` (`[tender.go:Parser]`): Stateless `event.Parser` implementation providing:
  - `(Parser).Family() event.Family` (`[tender.go:Parser.Family]`): Returns `event.FamilyTender`.
  - `(Parser).Matches(reportName string) bool` (`[tender.go:Parser.Matches]`): Reports whether `reportName` contains `"공개매수신고서"`.
  - `(Parser).Parse(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (event.ParsedDisclosure, error)` (`[tender.go:Parser.Parse]`): Wraps `ParseOfferDoc` output into an `event.ParsedDisclosure`.
- `func ParseOfferDoc(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (OfferDoc, error)` (`[tender.go:ParseOfferDoc]`): Extracts settlement medium flags, fixed-point offer price/target quantity/percentage, subscription date range, settlement date, and condition classification from normalized disclosure text.
- `func DiscountBps(offerPrice, marketPrice fixed.Price) (fixed.Bps, error)` (`[tender.go:DiscountBps]`): Computes fixed-point basis-point spread `floor((offerPrice - marketPrice) * fixed.BpsDenom / marketPrice)`.

## Invariants
- Pure `10^8` integer fixed-point math (`FloatAllowed` excludes `internal/event`): all prices, share quantities, and basis-point figures use `internal/fixed` (`[tender.go:ParseOfferDoc]`, `[tender.go:DiscountBps]`).
- `(Parser).Parse` always sets `Family` to `event.FamilyTender`, `EventDate` to `doc.RceptDate`, and `Detail` to the `OfferDoc` value (`[tender.go:Parser.Parse]`).
- `ParseOfferDoc` fails only when `timeline.ParseDate(rceptDt)` fails; `IsShareSwap` and `IsCash` are mutually exclusive (`IsCash` requires `!doc.IsShareSwap` and `"현금"` or `"원"` in `plainText`), `IsPreferred` holds when `reportName` contains `"우선주"` or `plainText` contains `"종류주식"`, and `IsAmendment` holds iff `reportName` contains `"기재정정"` (`[tender.go:ParseOfferDoc]`).
- `OfferPrice` (matched by `reOfferPrice` with fallback to `rePerShare`) and `TargetShares` (`reTargetQty`) are populated only when strictly positive (`> 0`), and `TargetPctBps` converts decimal percent ticks via `fixed.MulDivFloor(ticks, 100, fixed.Scale)` (`[tender.go:ParseOfferDoc]`).
- Purchase condition precedence in `classifyCondition` is strictly `ConditionConditionalMinCancel` > `ConditionUnconditionalFull` (without pro-rata) > `ConditionPartialProRata` > `ConditionUnconditionalFull` > `ConditionUnknown` (`[tender.go:classifyCondition]`).
- `parseYMD` returns a zero `timeline.Date{}` if `year < 2000`, `month < 1 || month > 12`, or `day < 1 || day > 31` (`[tender.go:parseYMD]`).
- `DiscountBps` rejects `marketPrice.IsZero()` with `"tender: zero market price"` and evaluates `fixed.MulDivFloor(offerPrice.Ticks() - marketPrice.Ticks(), fixed.BpsDenom, marketPrice.Ticks())` (`[tender.go:DiscountBps]`).

## Side Effects
- None (pure in-memory parsing and integer fixed-point arithmetic; zero network, filesystem, environment, or process effects).

## Verification
- Run: `go test -race ./internal/event/...`
