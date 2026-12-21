# `internal/fixed`

## Overview
`internal/fixed` implements pure integer fixed-point domain types, 128-bit checked arithmetic, explicit directional rounding, 8-decimal text parsing/formatting, and JSON serialization for `parangsae`'s float-free money path. Monetary and quantity domain values (`Price`, `Qty`, `SignedQty`, `Notional`, `Cash`, `Ratio`) represent ticks scaled by `10^8` (`Scale = 100_000_000`), while `Bps` represents integer basis points relative to `BpsDenom = 10_000`.

## Interface
- Constants:
  - `[fixed.go:Scale]` — `const Scale int64 = 100_000_000` (`10^8` fixed-point tick scale).
  - `[fixed.go:BpsDenom]` — `const BpsDenom int64 = 10_000` (basis-point denominator, where `10_000` = 100%).
- Sentinel Errors:
  - `[fixed.go:ErrNegative]` — returned when a non-negative domain type or basis-point scaling helper receives a negative value.
  - `[fixed.go:ErrOverflow]` — returned when 64-bit or 128-bit checked arithmetic or decimal scaling exceeds `int64` bounds.
  - `[fixed.go:ErrDivByZero]` — returned when a multiply-divide denominator is `0`.
  - `[fixed.go:ErrInvalidText]` — returned when decimal text is empty, malformed, contains invalid comma grouping or commas in the fractional part, contains non-ASCII digits, or exceeds 8 fractional digits.
- Domain Types & Constructors/Accessors:
  - `[fixed.go:Price]` — non-negative `10^8`-scaled price; `[fixed.go:NewPrice]`, `[fixed.go:PriceFromInt]`, `[fixed.go:Price.Ticks]`, `[fixed.go:Price.IsZero]`.
  - `[fixed.go:Qty]` — non-negative `10^8`-scaled quantity; `[fixed.go:NewQty]`, `[fixed.go:QtyFromInt]`, `[fixed.go:Qty.Ticks]`, `[fixed.go:Qty.IsZero]`, `[fixed.go:Qty.WholeInt]`, `[fixed.go:Qty.Signed]`.
  - `[fixed.go:SignedQty]` — signed `10^8`-scaled quantity; `[fixed.go:NewSignedQty]`, `[fixed.go:SignedQty.Ticks]`, `[fixed.go:SignedQty.IsZero]`, `[fixed.go:SignedQty.Abs]`.
  - `[fixed.go:Notional]` — non-negative `10^8`-scaled notional value; `[fixed.go:NewNotional]`, `[fixed.go:NotionalFromInt]`, `[fixed.go:Notional.Ticks]`, `[fixed.go:Notional.FeeCeil]`, `[fixed.go:Notional.ScaleBpsFloor]`.
  - `[fixed.go:Cash]` — signed `10^8`-scaled cash balance/delta; `[fixed.go:NewCash]`, `[fixed.go:CashFromInt]`, `[fixed.go:Cash.Ticks]`, `[fixed.go:Cash.Add]`, `[fixed.go:Cash.Sub]`.
  - `[fixed.go:Ratio]` — signed `10^8`-scaled ratio; `[fixed.go:NewRatio]`, `[fixed.go:Ratio.Ticks]`.
  - `[fixed.go:Bps]` — signed unscaled basis-point integer; `[fixed.go:NewBps]`, `[fixed.go:Bps.Int64]`.
- Checked Arithmetic & Financial Scaling:
  - `[fixed.go:CheckedAdd]`, `[fixed.go:CheckedSub]`, `[fixed.go:CheckedMul]` — overflow-checked `int64` addition, subtraction, and 128-bit (`bits.Mul64`) multiplication.
  - `[fixed.go:MulDivTrunc]`, `[fixed.go:MulDivFloor]`, `[fixed.go:MulDivCeil]` — 128-bit intermediate `(a * b) / denom` (`bits.Mul64` + `bits.Div64`) with truncation toward zero, floor toward `-infinity`, and ceiling toward `+infinity`.
  - `[fixed.go:CalcNotional]`, `[fixed.go:CalcNotionalCeil]`, `[fixed.go:CalcNotionalFloor]` — compute `(price * qty) / Scale` as `Notional` using truncating, ceiling, or floor rounding.
  - `[fixed.go:ApplySlippage]` — adjusts `Price` adversely by ceiling `MulDivCeil(price, bps, BpsDenom)` (`+delta` when `isBuy == true`, `-delta` when `isBuy == false`).
- Decimal Text & JSON Codecs:
  - `[fixed.go:ParseDecimal]`, `[fixed.go:FormatDecimal]` — exact conversion between decimal strings (up to 8 fractional digits, optional `+/-` sign, and optional standard 3-digit integer comma grouping) and `10^8`-scaled `int64` ticks.
  - `[json.go:Price.MarshalJSON]`, `[json.go:Price.UnmarshalJSON]`, `[json.go:Qty.MarshalJSON]`, `[json.go:Qty.UnmarshalJSON]`, `[json.go:Notional.MarshalJSON]`, `[json.go:Notional.UnmarshalJSON]`, `[json.go:SignedQty.MarshalJSON]`, `[json.go:SignedQty.UnmarshalJSON]`, `[json.go:Cash.MarshalJSON]`, `[json.go:Cash.UnmarshalJSON]`, `[json.go:Ratio.MarshalJSON]`, `[json.go:Ratio.UnmarshalJSON]` — JSON string decimal codecs (`null` is a `nil` no-op).
  - `[json.go:Bps.MarshalJSON]`, `[json.go:Bps.UnmarshalJSON]` — JSON integer `int64` codecs (`null` is a `nil` no-op).

## Invariants
- Zero floating-point arithmetic: every domain type wraps an unexported `ticks int64` field (`[fixed.go:Price]`, `[fixed.go:Qty]`, `[fixed.go:SignedQty]`, `[fixed.go:Notional]`, `[fixed.go:Cash]`, `[fixed.go:Ratio]`, `[fixed.go:Bps]`), preventing external direct mutation and float conversions.
- Non-negative domain enforcement: `Price`, `Qty`, and `Notional` reject `ticks < 0` with `[fixed.go:ErrNegative]` across all constructors (`[fixed.go:NewPrice]`, `[fixed.go:PriceFromInt]`, `[fixed.go:NewQty]`, `[fixed.go:QtyFromInt]`, `[fixed.go:NewNotional]`, `[fixed.go:NotionalFromInt]`) and JSON unmarshalers (`[json.go:Price.UnmarshalJSON]`, `[json.go:Qty.UnmarshalJSON]`, `[json.go:Notional.UnmarshalJSON]`). `SignedQty`, `Cash`, `Ratio`, and `Bps` permit negative `int64` ticks.
- Basis-point friction bounds: `[fixed.go:Notional.FeeCeil]`, `[fixed.go:Notional.ScaleBpsFloor]`, and `[fixed.go:ApplySlippage]` reject negative `Bps` (`bps.Int64() < 0`) with `[fixed.go:ErrNegative]`; sell-side `[fixed.go:ApplySlippage]` also returns `[fixed.go:ErrNegative]` if subtracting slippage would produce a negative `Price`.
- No silent `int64` overflow wrap: `[fixed.go:CheckedAdd]`, `[fixed.go:CheckedSub]`, `[fixed.go:CheckedMul]`, `[fixed.go:SignedQty.Abs]` (on `math.MinInt64`), `[fixed.go:MulDivTrunc]`, `[fixed.go:MulDivFloor]`, `[fixed.go:MulDivCeil]`, and `[fixed.go:ParseDecimal]` return `[fixed.go:ErrOverflow]` whenever an intermediate quotient or final signed value exceeds `[math.MinInt64, math.MaxInt64]`, and `[fixed.go:ErrDivByZero]` when `denom == 0`.
- Exact sub-tick decimal fidelity & strict comma grouping: `[fixed.go:ParseDecimal]` rejects strings with more than 8 fractional digits, any commas in the fractional part, or malformed integer comma grouping (requiring `1..3` leading ASCII digits followed exclusively by `,ddd` 3-digit groups via `[fixed.go:isValidCommaGrouping]`) with `[fixed.go:ErrInvalidText]`; `[fixed.go:FormatDecimal]` strips trailing fractional zeros and omits the decimal point when the fractional part is zero while preserving `-` on negative sub-unit values.
- Distinct JSON wire representations & `null` no-op semantics: `10^8`-scaled types (`Price`, `Qty`, `Notional`, `SignedQty`, `Cash`, `Ratio`) marshal and unmarshal exclusively as quoted decimal JSON strings (`[json.go:Price.MarshalJSON]`, `[json.go:Cash.UnmarshalJSON]`), whereas `Bps` marshals and unmarshals as a raw JSON integer (`[json.go:Bps.MarshalJSON]`, `[json.go:Bps.UnmarshalJSON]`). All seven `UnmarshalJSON` implementations treat JSON `null` (`bytes.TrimSpace(data) == "null"`) as a `nil` no-op matching `encoding/json`, and failed `UnmarshalJSON` calls leave the receiver unmodified.

## Side Effects
- No filesystem, network, environment, lock, or global state side effects. Pointer-receiver `UnmarshalJSON` methods (`[json.go:Price.UnmarshalJSON]`, `[json.go:Qty.UnmarshalJSON]`, `[json.go:Notional.UnmarshalJSON]`, `[json.go:SignedQty.UnmarshalJSON]`, `[json.go:Cash.UnmarshalJSON]`, `[json.go:Ratio.UnmarshalJSON]`, `[json.go:Bps.UnmarshalJSON]`) mutate only their target struct in memory after validation succeeds.

## Verification
- Run: `go test -race ./internal/fixed/...`
