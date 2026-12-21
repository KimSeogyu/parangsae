# internal/event/tender

## Overview
Stateless Korean OpenDART tender offer (`공개매수신고서`, `공개매수정정신고서`, `공개매수결과보고서`, `공개매수철회신고서`) disclosure parser and fixed-point offer premium/discount basis-point calculator implementing `event.Parser` for the `tender` event family.

## Interface
- `type ConditionKind string` (`[tender.go:ConditionKind]`): Tender offer purchase condition enum with constants `ConditionUnconditionalFull` (`"UNCONDITIONAL_FULL"`, `[tender.go:ConditionUnconditionalFull]`), `ConditionConditionalMinCancel` (`"CONDITIONAL_MIN_CANCEL"`, `[tender.go:ConditionConditionalMinCancel]`), `ConditionPartialProRata` (`"PARTIAL_PRORATA"`, `[tender.go:ConditionPartialProRata]`), and `ConditionUnknown` (`"UNKNOWN"`, `[tender.go:ConditionUnknown]`).
- `type OfferDoc struct` (`[tender.go:OfferDoc]`): Parsed tender offer / amendment disclosure record carrying `RceptNo`, `RceptDate`, `StockCode`, `CorpName`, `ReportName`, `IsCash`, `IsShareSwap`, `IsPreferred`, `OfferPrice` (`fixed.Price`), `TargetShares` (`fixed.Qty`), `TargetPctBps` (`fixed.Bps`), `Condition` (`ConditionKind`), `StartDate`, `EndDate`, `SettleDate`, and `IsAmendment`.
- `type ResultDoc struct` (`[tender.go:ResultDoc]`): Tender offer outcome / withdrawal record carrying `RceptNo`, `RceptDate`, `StockCode`, `CorpName`, `ReportName`, `OfferPrice` (`fixed.Price`), `TargetShares` (`fixed.Qty`), `TenderedShares` (`fixed.Qty`), `BoughtShares` (`fixed.Qty`), `WasCancelled`, and `IsAmendment`.
- `type Parser struct{}` (`[tender.go:Parser]`): Stateless `event.Parser` implementation providing:
  - `(Parser).Family() event.Family` (`[tender.go:Parser.Family]`): Returns `event.FamilyTender`.
  - `(Parser).Matches(reportName string) bool` (`[tender.go:Parser.Matches]`): Reports whether `reportName` matches `"공개매수신고서"`, `"공개매수정정신고서"`, `"공개매수결과보고서"`, or `"공개매수철회신고서"`.
  - `(Parser).Parse(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (event.ParsedDisclosure, error)` (`[tender.go:Parser.Parse]`): Routes result/withdrawal filings (`"공개매수결과보고서"`, `"공개매수철회신고서"`) to `ParseResultDoc` (`Detail = ResultDoc`) and offer/amendment filings to `ParseOfferDoc` (`Detail = OfferDoc`), and populates `Supersedes` with any cited valid 14-digit parent `rcept_no` (`parent < rceptNo`).
- `func ParseOfferDoc(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (OfferDoc, error)` (`[tender.go:ParseOfferDoc]`): Extracts settlement medium flags, negation-aware preferred-stock classification, footnote-safe anchored fixed-point offer price and target quantity/percentage, strictly validated anchored subscription period and settlement date, amendment flag, and clause-aware purchase condition classification.
- `func ParseResultDoc(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (ResultDoc, error)` (`[tender.go:ParseResultDoc]`): Extracts `OfferPrice`, `TargetShares`, `TenderedShares` (`응모주식수`/`청약주식수`), `BoughtShares` (`매수주식수`/`취득주식수`), `WasCancelled`, and `IsAmendment` from row-wise or multi-column OpenDART result and withdrawal filings.
- `func DiscountBps(offerPrice, marketPrice fixed.Price) (fixed.Bps, error)` (`[tender.go:DiscountBps]`): Computes checked fixed-point basis-point spread `floor((offerPrice - marketPrice) * fixed.BpsDenom / marketPrice)`.

## Invariants
- Pure `10^8` integer fixed-point math (`FloatAllowed` excludes `internal/event`): all prices, share quantities, and basis-point figures use `internal/fixed` (`[tender.go:ParseOfferDoc]`, `[tender.go:ParseResultDoc]`, `[tender.go:DiscountBps]`).
- `(Parser).Parse` always sets `Family` to `event.FamilyTender`, sets `EventDate` to `RceptDate`, enforces `Supersedes < rceptNo` whenever a valid 14-digit parent receipt number is extracted from `plainText` (preferring citation-anchored receipts and selecting the latest prior parent), and sets `Detail` to `ResultDoc` or `OfferDoc` according to `reportName` (`[tender.go:Parser.Parse]`, `[tender.go:extractParentRceptNo]`).
- `IsAmendment` on both `OfferDoc` and `ResultDoc` holds iff `reportName` contains `"기재정정"`, `"첨부정정"`, or `"정정신고서"` (`[tender.go:isTenderAmendment]`).
- Clause-aware `classifyCondition` splits text into clauses (`\n`, `;`, `다.`, `함.`, `음.`, `임.`, `. `) and strips statutory shareholder-withdrawal clauses (`"응모의 취소"`, `"응모를 취소"`, `"청약의 취소"`, `"청약을 취소"`, `"철회권"`, `"언제든지 취소할 수"`) before evaluating purchase conditions with strict precedence `ConditionConditionalMinCancel` > `ConditionPartialProRata` > `ConditionUnconditionalFull` > `ConditionUnknown` (`[tender.go:classifyCondition]`).
- Negation-aware `IsPreferred` holds when `reportName` contains `"우선주"` or `"종류주"`, when `stockCode` carries a 6-character KRX preferred issue-class suffix (`5 digits + [5-9A-Za-z]`), or when non-capital-structure clauses in `plainText` specify `"우선주"`/`"종류주식"` without negation (`"해당사항 없음"`, `"해당 없음"`, `"없음"`, `"미발행"`, standalone `"0주"`, standalone `"-"`) within 40 runes; if `"보통주식"` has a positive target share count while `"종류주식"` is negated/zero, `IsPreferred` is `false` (`[tender.go:detectIsPreferred]`).
- Footnote-safe anchored price, quantity, and date extraction: `OfferPrice` is strictly anchored to `공개매수가격`/`1주당 매수가격`/`매수가격` (skipping `(주1)`/`1주당`/`보통주식`/`(원)`/`금` and never matching unanchored `"1주당 액면가액 500원"`), `TargetShares` is anchored to `공개매수예정수량`/`매수예정수량`/`예정수량`, and `StartDate..EndDate` is strictly anchored to `공개매수기간`/`매수기간` with `time.Date` calendar round-trip validation (`parseStrictYMD`, rejecting `Feb 31`) and `!EndDate.Before(StartDate)` (`[tender.go:extractOfferPrice]`, `[tender.go:extractTenderPeriod]`, `[tender.go:parseStrictYMD]`).
- `DiscountBps` rejects `marketPrice.IsZero()` with `"tender: zero market price"` and evaluates `fixed.CheckedSub` + `fixed.MulDivFloor(diff, fixed.BpsDenom, marketPrice.Ticks())` (`[tender.go:DiscountBps]`).

## Side Effects
- None (pure in-memory parsing and integer fixed-point arithmetic; zero network, filesystem, environment, or process effects).

## Verification
- Run: `go test -race ./internal/event/...`
