package fixed

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"strings"
)

const (
	Scale    int64 = 100_000_000
	BpsDenom int64 = 10_000
)

var (
	ErrNegative    = errors.New("fixed: negative value")
	ErrOverflow    = errors.New("fixed: integer overflow")
	ErrDivByZero   = errors.New("fixed: division by zero")
	ErrInvalidText = errors.New("fixed: invalid decimal string")
	ErrInvalidBps  = errors.New("fixed: bps out of valid range")
)

type Price struct{ ticks int64 }
type Qty struct{ ticks int64 }
type SignedQty struct{ ticks int64 }
type Notional struct{ ticks int64 }
type Cash struct{ ticks int64 }
type Ratio struct{ ticks int64 }
type Bps struct{ ticks int64 }

func NewPrice(ticks int64) (Price, error) {
	if ticks < 0 {
		return Price{}, ErrNegative
	}
	return Price{ticks: ticks}, nil
}

func PriceFromInt(whole int64) (Price, error) {
	if whole < 0 {
		return Price{}, ErrNegative
	}
	t, err := CheckedMul(whole, Scale)
	if err != nil {
		return Price{}, err
	}
	return Price{ticks: t}, nil
}

func (p Price) Ticks() int64 { return p.ticks }
func (p Price) IsZero() bool { return p.ticks == 0 }

func NewQty(ticks int64) (Qty, error) {
	if ticks < 0 {
		return Qty{}, ErrNegative
	}
	return Qty{ticks: ticks}, nil
}

func QtyFromInt(whole int64) (Qty, error) {
	if whole < 0 {
		return Qty{}, ErrNegative
	}
	t, err := CheckedMul(whole, Scale)
	if err != nil {
		return Qty{}, err
	}
	return Qty{ticks: t}, nil
}

func (q Qty) Ticks() int64      { return q.ticks }
func (q Qty) IsZero() bool      { return q.ticks == 0 }
func (q Qty) WholeInt() int64   { return q.ticks / Scale }
func (q Qty) Signed() SignedQty { return SignedQty{ticks: q.ticks} }

func NewSignedQty(ticks int64) SignedQty { return SignedQty{ticks: ticks} }
func (s SignedQty) Ticks() int64         { return s.ticks }
func (s SignedQty) IsZero() bool         { return s.ticks == 0 }
func (s SignedQty) Abs() (Qty, error) {
	if s.ticks == math.MinInt64 {
		return Qty{}, ErrOverflow
	}
	if s.ticks < 0 {
		return Qty{ticks: -s.ticks}, nil
	}
	return Qty{ticks: s.ticks}, nil
}

func NewNotional(ticks int64) (Notional, error) {
	if ticks < 0 {
		return Notional{}, ErrNegative
	}
	return Notional{ticks: ticks}, nil
}

func NotionalFromInt(whole int64) (Notional, error) {
	if whole < 0 {
		return Notional{}, ErrNegative
	}
	t, err := CheckedMul(whole, Scale)
	if err != nil {
		return Notional{}, err
	}
	return Notional{ticks: t}, nil
}

func (n Notional) Ticks() int64 { return n.ticks }

func NewCash(ticks int64) Cash { return Cash{ticks: ticks} }

func CashFromInt(whole int64) (Cash, error) {
	t, err := CheckedMul(whole, Scale)
	if err != nil {
		return Cash{}, err
	}
	return Cash{ticks: t}, nil
}

func (c Cash) Ticks() int64 { return c.ticks }

func (c Cash) Add(other Cash) (Cash, error) {
	v, err := CheckedAdd(c.ticks, other.ticks)
	if err != nil {
		return Cash{}, err
	}
	return Cash{ticks: v}, nil
}

func (c Cash) Sub(other Cash) (Cash, error) {
	v, err := CheckedSub(c.ticks, other.ticks)
	if err != nil {
		return Cash{}, err
	}
	return Cash{ticks: v}, nil
}

func NewRatio(ticks int64) Ratio { return Ratio{ticks: ticks} }
func (r Ratio) Ticks() int64     { return r.ticks }

func NewBps(bps int64) Bps { return Bps{ticks: bps} }
func (b Bps) Int64() int64 { return b.ticks }

func CheckedAdd(a, b int64) (int64, error) {
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, ErrOverflow
	}
	return a + b, nil
}

func CheckedSub(a, b int64) (int64, error) {
	if (b < 0 && a > math.MaxInt64+b) || (b > 0 && a < math.MinInt64+b) {
		return 0, ErrOverflow
	}
	return a - b, nil
}

func CheckedMul(a, b int64) (int64, error) {
	if a == 0 || b == 0 {
		return 0, nil
	}
	if (a == math.MinInt64 && b == -1) || (b == math.MinInt64 && a == -1) {
		return 0, ErrOverflow
	}
	neg := (a < 0) != (b < 0)
	ua := absUint64(a)
	ub := absUint64(b)
	hi, lo := bits.Mul64(ua, ub)
	if hi != 0 {
		return 0, ErrOverflow
	}
	return signedFromMag(lo, neg)
}

func absUint64(v int64) uint64 {
	if v < 0 {
		return uint64(-(v + 1)) + 1
	}
	return uint64(v)
}

func signedFromMag(mag uint64, neg bool) (int64, error) {
	if neg {
		if mag > uint64(math.MaxInt64)+1 {
			return 0, ErrOverflow
		}
		if mag == uint64(math.MaxInt64)+1 {
			return math.MinInt64, nil
		}
		return -int64(mag), nil
	}
	if mag > uint64(math.MaxInt64) {
		return 0, ErrOverflow
	}
	return int64(mag), nil
}

func mulDivMag(ua, ub, ud uint64) (uint64, uint64, error) {
	if ud == 0 {
		return 0, 0, ErrDivByZero
	}
	hi, lo := bits.Mul64(ua, ub)
	if hi >= ud {
		return 0, 0, ErrOverflow
	}
	q, r := bits.Div64(hi, lo, ud)
	return q, r, nil
}

func MulDivTrunc(a, b, denom int64) (int64, error) {
	if denom == 0 {
		return 0, ErrDivByZero
	}
	if a == 0 || b == 0 {
		return 0, nil
	}
	neg := ((a < 0) != (b < 0)) != (denom < 0)
	q, _, err := mulDivMag(absUint64(a), absUint64(b), absUint64(denom))
	if err != nil {
		return 0, err
	}
	return signedFromMag(q, neg)
}

func MulDivFloor(a, b, denom int64) (int64, error) {
	if denom == 0 {
		return 0, ErrDivByZero
	}
	if a == 0 || b == 0 {
		return 0, nil
	}
	neg := ((a < 0) != (b < 0)) != (denom < 0)
	q, r, err := mulDivMag(absUint64(a), absUint64(b), absUint64(denom))
	if err != nil {
		return 0, err
	}
	if neg && r != 0 {
		if q == math.MaxUint64 {
			return 0, ErrOverflow
		}
		q++
	}
	return signedFromMag(q, neg)
}

func MulDivCeil(a, b, denom int64) (int64, error) {
	if denom == 0 {
		return 0, ErrDivByZero
	}
	if a == 0 || b == 0 {
		return 0, nil
	}
	neg := ((a < 0) != (b < 0)) != (denom < 0)
	q, r, err := mulDivMag(absUint64(a), absUint64(b), absUint64(denom))
	if err != nil {
		return 0, err
	}
	if !neg && r != 0 {
		if q == math.MaxUint64 {
			return 0, ErrOverflow
		}
		q++
	}
	return signedFromMag(q, neg)
}

func CalcNotional(price Price, qty Qty) (Notional, error) {
	t, err := MulDivTrunc(price.ticks, qty.ticks, Scale)
	if err != nil {
		return Notional{}, err
	}
	return Notional{ticks: t}, nil
}

func CalcNotionalCeil(price Price, qty Qty) (Notional, error) {
	t, err := MulDivCeil(price.ticks, qty.ticks, Scale)
	if err != nil {
		return Notional{}, err
	}
	return Notional{ticks: t}, nil
}

func CalcNotionalFloor(price Price, qty Qty) (Notional, error) {
	t, err := MulDivFloor(price.ticks, qty.ticks, Scale)
	if err != nil {
		return Notional{}, err
	}
	return Notional{ticks: t}, nil
}

func (n Notional) FeeCeil(bps Bps) (Notional, error) {
	if bps.ticks < 0 {
		return Notional{}, ErrNegative
	}
	if bps.ticks > BpsDenom {
		return Notional{}, ErrInvalidBps
	}
	t, err := MulDivCeil(n.ticks, bps.ticks, BpsDenom)
	if err != nil {
		return Notional{}, err
	}
	return Notional{ticks: t}, nil
}

func (n Notional) ScaleBpsFloor(bps Bps) (Notional, error) {
	if bps.ticks < 0 {
		return Notional{}, ErrNegative
	}
	t, err := MulDivFloor(n.ticks, bps.ticks, BpsDenom)
	if err != nil {
		return Notional{}, err
	}
	return Notional{ticks: t}, nil
}

func ApplySlippage(price Price, bps Bps, isBuy bool) (Price, error) {
	if bps.ticks < 0 {
		return Price{}, ErrNegative
	}
	if bps.ticks >= BpsDenom {
		return Price{}, ErrInvalidBps
	}
	if price.ticks == 0 {
		return Price{}, nil
	}
	if isBuy {
		delta, err := MulDivCeil(price.ticks, bps.ticks, BpsDenom)
		if err != nil {
			return Price{}, err
		}
		v, err := CheckedAdd(price.ticks, delta)
		if err != nil {
			return Price{}, err
		}
		return Price{ticks: v}, nil
	}
	delta, err := MulDivCeil(price.ticks, bps.ticks, BpsDenom)
	if err != nil {
		return Price{}, err
	}
	v, err := CheckedSub(price.ticks, delta)
	if err != nil {
		return Price{}, err
	}
	if v < 1 {
		v = 1
	}
	return Price{ticks: v}, nil
}

func isValidCommaGrouping(s string) bool {
	firstComma := strings.IndexByte(s, ',')
	if firstComma < 1 || firstComma > 3 || len(s) <= firstComma || (len(s)-firstComma)%4 != 0 {
		return false
	}
	for i := 0; i < firstComma; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	for pos := firstComma; pos < len(s); pos += 4 {
		if s[pos] != ',' {
			return false
		}
		for j := 1; j <= 3; j++ {
			c := s[pos+j]
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	return true
}

func ParseDecimal(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, ErrInvalidText
	}
	neg := false
	if s[0] == '-' {
		neg = true
		s = s[1:]
	} else if s[0] == '+' {
		s = s[1:]
	}
	if s == "" {
		return 0, ErrInvalidText
	}
	parts := strings.Split(s, ".")
	if len(parts) > 2 {
		return 0, ErrInvalidText
	}
	intPart := parts[0]
	fracPart := ""
	if len(parts) == 2 {
		fracPart = parts[1]
	}
	if strings.Contains(fracPart, ",") {
		return 0, ErrInvalidText
	}
	if strings.Contains(intPart, ",") {
		if !isValidCommaGrouping(intPart) {
			return 0, ErrInvalidText
		}
		intPart = strings.ReplaceAll(intPart, ",", "")
	}
	if intPart == "" && fracPart == "" {
		return 0, ErrInvalidText
	}
	if len(fracPart) > 8 {
		return 0, ErrInvalidText
	}
	var whole uint64
	for i := 0; i < len(intPart); i++ {
		c := intPart[i]
		if c < '0' || c > '9' {
			return 0, ErrInvalidText
		}
		d := uint64(c - '0')
		if whole > (math.MaxUint64-d)/10 {
			return 0, ErrOverflow
		}
		whole = whole*10 + d
	}
	var frac uint64
	for i := 0; i < 8; i++ {
		frac *= 10
		if i < len(fracPart) {
			c := fracPart[i]
			if c < '0' || c > '9' {
				return 0, ErrInvalidText
			}
			frac += uint64(c - '0')
		}
	}
	hi, lo := bits.Mul64(whole, uint64(Scale))
	if hi != 0 {
		return 0, ErrOverflow
	}
	sum, carry := bits.Add64(lo, frac, 0)
	if carry != 0 {
		return 0, ErrOverflow
	}
	return signedFromMag(sum, neg)
}

func FormatDecimal(ticks int64) string {
	neg := ticks < 0
	mag := absUint64(ticks)
	whole := mag / uint64(Scale)
	frac := mag % uint64(Scale)
	sign := ""
	if neg {
		sign = "-"
	}
	if frac == 0 {
		return fmt.Sprintf("%s%d", sign, whole)
	}
	fracStr := strings.TrimRight(fmt.Sprintf("%08d", frac), "0")
	return fmt.Sprintf("%s%d.%s", sign, whole, fracStr)
}
