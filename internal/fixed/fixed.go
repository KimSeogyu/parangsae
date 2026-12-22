package fixed

import (
	"errors"
	"math"
	"math/bits"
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
func (q Qty) Signed() SignedQty { return SignedQty(q) }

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
	return Qty(s), nil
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
