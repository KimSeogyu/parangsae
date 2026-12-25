# `internal/event/contract`

## Overview
Korean OpenDART single-sale and supply-contract (`단일판매·공급계약`) disclosure parser extracting contract value, recent annual sales, sales-ratio basis points, contract period, and termination status into typed `Doc` payloads.

## Interface
- `type Doc struct` (`[contract.go:Doc]`): Typed disclosure detail holding `ContractAmountKRW`, `PrevSalesKRW`, `HasPrevSales`, `SalesRatioBps` (`fixed.SignedBps`), `StartDate`, `EndDate`, `IsTerminated`, and `IsAmendment`; implements `event.DisclosureDetail` via `[contract.go:Doc.DisclosureFamily]` (`event.FamilyContract`).
- `type Parser struct` (`[contract.go:Parser]`): Implements `event.Parser` via `[contract.go:Parser.Family]`, `[contract.go:Parser.Matches]`, and `[contract.go:Parser.Parse]`.

## Invariants
- Exact fixed-point sales ratio calculation: `[contract.go:parseSalesRatio]` parses explicit percentage ratios first and otherwise computes `floor(amt * BpsDenom / prevSales)` using `fixed.Int128.MulDivFloor` with zero floating-point arithmetic.
- Termination and quarantine semantics: `[contract.go:Parser.Parse]` sets `IsTerminated` from title `"해지"` or unnegated body cues (`계약해지`, `공급계약해지`), and marks `Unread = "contract_amount"` whenever `amt == 0 && !isTerm`.
- Anchored amendment linking: when `event.IsAmendmentTitle(in.ReportName)` holds, `Supersedes` is resolved strictly through `event.ExtractParentRceptNo`.

## Side Effects
- None (pure string/regex parsing with lazy-compiled `event.LazyPattern` patterns).

## Verification
- Run: `go test -count=1 -race ./internal/event/contract`
