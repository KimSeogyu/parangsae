// Package fixed provides 10^8 fixed-point arithmetic types and checked math.
package fixed

import intfixed "github.com/KimSeogyu/parangsae/internal/fixed"

const (
	// Scale is the number of integer ticks per whole unit (10^8).
	Scale int64 = intfixed.Scale

	// BpsDenom is the basis-point denominator (10,000).
	BpsDenom int64 = intfixed.BpsDenom
)

var (
	// ErrNegative indicates a negative value where only non-negative values are valid.
	ErrNegative = intfixed.ErrNegative

	// ErrOverflow indicates integer arithmetic exceeded int64 bounds.
	ErrOverflow = intfixed.ErrOverflow

	// ErrDivByZero indicates division by zero.
	ErrDivByZero = intfixed.ErrDivByZero

	// ErrInvalidText indicates a malformed decimal text representation.
	ErrInvalidText = intfixed.ErrInvalidText

	// ErrInvalidBps indicates a basis-point value outside valid bounds.
	ErrInvalidBps = intfixed.ErrInvalidBps
)

// Price represents a non-negative 10^8 fixed-point price.
type Price = intfixed.Price

// Qty represents a non-negative 10^8 fixed-point quantity.
type Qty = intfixed.Qty

// SignedQty represents a signed 10^8 fixed-point quantity.
type SignedQty = intfixed.SignedQty

// Notional represents a non-negative 10^8 fixed-point notional amount.
type Notional = intfixed.Notional

// Cash represents a signed 10^8 fixed-point cash balance or PnL amount.
type Cash = intfixed.Cash

// Ratio represents a signed 10^8 fixed-point ratio.
type Ratio = intfixed.Ratio

// Bps represents an integer basis-point value.
type Bps = intfixed.Bps

// NewPrice constructs a non-negative Price from raw 10^8 ticks.
func NewPrice(ticks int64) (Price, error) {
	return intfixed.NewPrice(ticks)
}

// PriceFromInt constructs a non-negative Price from a whole integer amount.
func PriceFromInt(whole int64) (Price, error) {
	return intfixed.PriceFromInt(whole)
}

// ParsePrice parses a decimal string into a non-negative Price.
func ParsePrice(raw string) (Price, error) {
	ticks, err := intfixed.ParseDecimal(raw)
	if err != nil {
		return Price{}, err
	}
	return intfixed.NewPrice(ticks)
}

// NewQty constructs a non-negative Qty from raw 10^8 ticks.
func NewQty(ticks int64) (Qty, error) {
	return intfixed.NewQty(ticks)
}

// QtyFromInt constructs a non-negative Qty from a whole integer quantity.
func QtyFromInt(whole int64) (Qty, error) {
	return intfixed.QtyFromInt(whole)
}

// ParseQty parses a decimal string into a non-negative Qty.
func ParseQty(raw string) (Qty, error) {
	ticks, err := intfixed.ParseDecimal(raw)
	if err != nil {
		return Qty{}, err
	}
	return intfixed.NewQty(ticks)
}

// NewSignedQty constructs a SignedQty from raw 10^8 ticks.
func NewSignedQty(ticks int64) SignedQty {
	return intfixed.NewSignedQty(ticks)
}

// NewCash constructs a Cash balance from raw 10^8 ticks.
func NewCash(ticks int64) Cash {
	return intfixed.NewCash(ticks)
}

// CashFromInt constructs a Cash balance from a whole integer amount.
func CashFromInt(whole int64) (Cash, error) {
	return intfixed.CashFromInt(whole)
}

// ParseCash parses a signed decimal string into a Cash balance.
func ParseCash(raw string) (Cash, error) {
	ticks, err := intfixed.ParseDecimal(raw)
	if err != nil {
		return Cash{}, err
	}
	return intfixed.NewCash(ticks), nil
}

// NewNotional constructs a non-negative Notional from raw 10^8 ticks.
func NewNotional(ticks int64) (Notional, error) {
	return intfixed.NewNotional(ticks)
}

// NewRatio constructs a Ratio from raw 10^8 ticks.
func NewRatio(ticks int64) Ratio {
	return intfixed.NewRatio(ticks)
}

// NewBps constructs a Bps value from integer basis points.
func NewBps(bps int64) Bps {
	return intfixed.NewBps(bps)
}

// ParseDecimal parses a decimal string into raw 10^8 integer ticks.
func ParseDecimal(raw string) (int64, error) {
	return intfixed.ParseDecimal(raw)
}

// FormatDecimal formats raw 10^8 integer ticks as a canonical decimal string.
func FormatDecimal(ticks int64) string {
	return intfixed.FormatDecimal(ticks)
}

// CalcNotional multiplies price and qty in 128-bit arithmetic and truncates to 10^8 ticks.
func CalcNotional(price Price, qty Qty) (Notional, error) {
	return intfixed.CalcNotional(price, qty)
}

// CheckedAdd returns a + b or ErrOverflow if int64 bounds are exceeded.
func CheckedAdd(a, b int64) (int64, error) {
	return intfixed.CheckedAdd(a, b)
}

// CheckedSub returns a - b or ErrOverflow if int64 bounds are exceeded.
func CheckedSub(a, b int64) (int64, error) {
	return intfixed.CheckedSub(a, b)
}

// CheckedMul returns a * b or ErrOverflow if int64 bounds are exceeded.
func CheckedMul(a, b int64) (int64, error) {
	return intfixed.CheckedMul(a, b)
}

// MulDivFloor computes floor(a * b / denom) using 128-bit intermediate arithmetic.
func MulDivFloor(a, b, denom int64) (int64, error) {
	return intfixed.MulDivFloor(a, b, denom)
}

// MulDivCeil computes ceil(a * b / denom) using 128-bit intermediate arithmetic.
func MulDivCeil(a, b, denom int64) (int64, error) {
	return intfixed.MulDivCeil(a, b, denom)
}
