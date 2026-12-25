package fixed

import (
	"errors"
	"math"
	"math/bits"
)

const (
	Scale    int64 = 1_000_000_000_000
	BpsDenom int64 = 10_000
)

var (
	ErrNegative      = errors.New("fixed: negative value")
	ErrOverflow      = errors.New("fixed: integer overflow")
	ErrDivByZero     = errors.New("fixed: division by zero")
	ErrInvalidText   = errors.New("fixed: invalid decimal string")
	ErrInvalidBps    = errors.New("fixed: bps out of valid range")
	ErrPrecisionLoss = errors.New("fixed: precision exceeds 12 fractional digits")
)

type Bps struct{ ticks int64 }

func NewBps(v int64) (Bps, error) {
	if v < 0 || v > BpsDenom {
		return Bps{}, ErrInvalidBps
	}
	return Bps{ticks: v}, nil
}

func MustBps(v int64) Bps {
	b, err := NewBps(v)
	if err != nil {
		panic(err)
	}
	return b
}

func (b Bps) Int64() int64 { return b.ticks }

func CheckedAddInt64(a, b int64) (int64, error) {
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, ErrOverflow
	}
	return a + b, nil
}

func CheckedSubInt64(a, b int64) (int64, error) {
	if (b < 0 && a > math.MaxInt64+b) || (b > 0 && a < math.MinInt64+b) {
		return 0, ErrOverflow
	}
	return a - b, nil
}

func CheckedMulInt64(a, b int64) (int64, error) {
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
