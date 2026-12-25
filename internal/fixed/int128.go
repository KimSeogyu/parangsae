package fixed

import (
	"encoding/binary"
	"errors"
	"math"
	"math/big"
	"math/bits"
)

const ScaleInt128Val int64 = 1_000_000_000_000

var (
	ScaleInt128      = Int128{hi: 0, lo: uint64(ScaleInt128Val)}
	ErrPrecisionLoss = errors.New("fixed: precision exceeds 12 fractional digits")
	BpsZero          = Bps{ticks: 0}
	BpsFull          = Bps{ticks: BpsDenom}
)

func MustBps(v int64) Bps {
	if v < 0 || v > BpsDenom {
		panic(ErrInvalidBps)
	}
	return Bps{ticks: v}
}

type RoundMode uint8

const (
	RoundTrunc RoundMode = iota
	RoundFloor
	RoundCeil
)

type SignedBps struct{ ticks int64 }

func NewSignedBps(bps int64) SignedBps { return SignedBps{ticks: bps} }
func (s SignedBps) Int64() int64       { return s.ticks }

type Int128 struct {
	hi int64
	lo uint64
}

func Int128FromRaw(raw int64) Int128 {
	if raw < 0 {
		return Int128{hi: -1, lo: uint64(raw)}
	}
	return Int128{hi: 0, lo: uint64(raw)}
}

func Int128FromInt(n int64) (Int128, error) {
	if n == 0 {
		return Int128{}, nil
	}
	hi, lo := bits.Mul64(absUint64(n), uint64(ScaleInt128Val))
	return int128FromMag(hi, lo, n < 0)
}

func (a Int128) RawToInt64() (int64, error) {
	if (a.hi == 0 && a.lo <= math.MaxInt64) || (a.hi == -1 && a.lo >= uint64(1)<<63) {
		return int64(a.lo), nil
	}
	return 0, ErrOverflow
}

func (a Int128) WholeInt64() (int64, error) {
	mag := mag128(a)
	qHi, remHi := bits.Div64(0, mag[1], uint64(ScaleInt128Val))
	if qHi != 0 {
		return 0, ErrOverflow
	}
	qLo, _ := bits.Div64(remHi, mag[0], uint64(ScaleInt128Val))
	return signedFromMag(qLo, a.hi < 0)
}

func (a Int128) Cmp(b Int128) int {
	if a.hi < b.hi || (a.hi == b.hi && a.lo < b.lo) {
		return -1
	}
	if a.hi > b.hi || a.lo > b.lo {
		return 1
	}
	return 0
}

func (a Int128) Sign() int {
	if a.hi < 0 {
		return -1
	}
	if a.hi > 0 || a.lo > 0 {
		return 1
	}
	return 0
}

func (a Int128) IsZero() bool { return a.hi == 0 && a.lo == 0 }

func (a Int128) Neg() (Int128, error) {
	if a.hi == math.MinInt64 && a.lo == 0 {
		return Int128{}, ErrOverflow
	}
	lo, borrow := bits.Sub64(0, a.lo, 0)
	hi, _ := bits.Sub64(0, uint64(a.hi), borrow)
	return Int128{hi: int64(hi), lo: lo}, nil
}

func (a Int128) Abs() (Int128, error) {
	if a.hi < 0 {
		return a.Neg()
	}
	return a, nil
}

func (a Int128) Add(b Int128) (Int128, error) {
	lo, carry := bits.Add64(a.lo, b.lo, 0)
	hi := int64(uint64(a.hi) + uint64(b.hi) + carry)
	if (a.hi >= 0 && b.hi >= 0 && hi < 0) || (a.hi < 0 && b.hi < 0 && hi >= 0) {
		return Int128{}, ErrOverflow
	}
	return Int128{hi: hi, lo: lo}, nil
}

func (a Int128) Sub(b Int128) (Int128, error) {
	lo, borrow := bits.Sub64(a.lo, b.lo, 0)
	hi := int64(uint64(a.hi) - uint64(b.hi) - borrow)
	if (a.hi >= 0 && b.hi < 0 && hi < 0) || (a.hi < 0 && b.hi >= 0 && hi >= 0) {
		return Int128{}, ErrOverflow
	}
	return Int128{hi: hi, lo: lo}, nil
}

func (a Int128) MulDivTrunc(b, denom Int128) (Int128, error) {
	return mulDiv128(a, b, denom, RoundTrunc)
}

func (a Int128) MulDivFloor(b, denom Int128) (Int128, error) {
	return mulDiv128(a, b, denom, RoundFloor)
}

func (a Int128) MulDivCeil(b, denom Int128) (Int128, error) {
	return mulDiv128(a, b, denom, RoundCeil)
}

func validateFeeBps(bps Bps) error {
	if bps.ticks < 0 {
		return ErrNegative
	}
	if bps.ticks > BpsDenom {
		return ErrInvalidBps
	}
	return nil
}

func (a Int128) FeeCeil(bps Bps) (Int128, error) {
	if err := validateFeeBps(bps); err != nil {
		return Int128{}, err
	}
	return a.MulDivCeil(Int128FromRaw(bps.ticks), Int128FromRaw(BpsDenom))
}

func (a Int128) ScaleBpsFloor(bps Bps) (Int128, error) {
	if err := validateFeeBps(bps); err != nil {
		return Int128{}, err
	}
	return a.MulDivFloor(Int128FromRaw(bps.ticks), Int128FromRaw(BpsDenom))
}

func (a Int128) ApplySlippage(bps Bps, isBuy bool) (Int128, error) {
	if a.Sign() < 0 || bps.ticks < 0 {
		return Int128{}, ErrNegative
	}
	if bps.ticks >= BpsDenom {
		return Int128{}, ErrInvalidBps
	}
	if a.IsZero() {
		return Int128{}, nil
	}
	delta, err := a.MulDivCeil(Int128FromRaw(bps.ticks), Int128FromRaw(BpsDenom))
	if err != nil {
		return Int128{}, err
	}
	if isBuy {
		return a.Add(delta)
	}
	res, err := a.Sub(delta)
	if err != nil {
		return Int128{}, err
	}
	oneULP := Int128{hi: 0, lo: 1}
	if res.Cmp(oneULP) < 0 {
		res = oneULP
	}
	return res, nil
}

func (a Int128) Bytes16() [16]byte {
	var out [16]byte
	binary.BigEndian.PutUint64(out[0:8], uint64(a.hi))
	binary.BigEndian.PutUint64(out[8:16], a.lo)
	return out
}

func Int128FromBytes16(b [16]byte) Int128 {
	return Int128{
		hi: int64(binary.BigEndian.Uint64(b[0:8])),
		lo: binary.BigEndian.Uint64(b[8:16]),
	}
}

func (a Int128) BigInt() *big.Int {
	res := new(big.Int).SetInt64(a.hi)
	res.Lsh(res, 64)
	res.Add(res, new(big.Int).SetUint64(a.lo))
	return res
}

func mag128(a Int128) [2]uint64 {
	if a.hi >= 0 {
		return [2]uint64{a.lo, uint64(a.hi)}
	}
	lo, borrow := bits.Sub64(0, a.lo, 0)
	hi, _ := bits.Sub64(0, uint64(a.hi), borrow)
	return [2]uint64{lo, hi}
}

func int128FromMag(hi, lo uint64, neg bool) (Int128, error) {
	if hi == 0 && lo == 0 {
		return Int128{}, nil
	}
	if neg {
		limit := uint64(1) << 63
		if hi > limit || (hi == limit && lo != 0) {
			return Int128{}, ErrOverflow
		}
		nLo, borrow := bits.Sub64(0, lo, 0)
		nHi, _ := bits.Sub64(0, hi, borrow)
		return Int128{hi: int64(nHi), lo: nLo}, nil
	}
	if hi > math.MaxInt64 {
		return Int128{}, ErrOverflow
	}
	return Int128{hi: int64(hi), lo: lo}, nil
}

func mulDiv128(a, b, denom Int128, mode RoundMode) (Int128, error) {
	if denom.IsZero() {
		return Int128{}, ErrDivByZero
	}
	if a.IsZero() || b.IsZero() {
		return Int128{}, nil
	}
	neg := ((a.hi < 0) != (b.hi < 0)) != (denom.hi < 0)
	prod := mul128Mag(mag128(a), mag128(b))
	q, rem, err := div256by128(prod, mag128(denom))
	if err != nil {
		return Int128{}, err
	}
	if (mode == RoundFloor && neg && rem) || (mode == RoundCeil && !neg && rem) {
		lo, c := bits.Add64(q[0], 1, 0)
		hi, c2 := bits.Add64(q[1], 0, c)
		if c2 != 0 {
			return Int128{}, ErrOverflow
		}
		q = [2]uint64{lo, hi}
	}
	return int128FromMag(q[1], q[0], neg)
}

func mul128Mag(a, b [2]uint64) [4]uint64 {
	h00, l00 := bits.Mul64(a[0], b[0])
	h01, l01 := bits.Mul64(a[0], b[1])
	h10, l10 := bits.Mul64(a[1], b[0])
	h11, l11 := bits.Mul64(a[1], b[1])

	w1, c1a := bits.Add64(h00, l01, 0)
	w1, c1b := bits.Add64(w1, l10, 0)

	w2, c2a := bits.Add64(h01, h10, c1a)
	w2, c2b := bits.Add64(w2, l11, c1b)

	w3 := h11 + c2a + c2b
	return [4]uint64{l00, w1, w2, w3}
}

func div256by128(u [4]uint64, v [2]uint64) ([2]uint64, bool, error) {
	if v[1] == 0 {
		if u[3] != 0 || u[2] >= v[0] {
			return [2]uint64{}, false, ErrOverflow
		}
		q1, r1 := bits.Div64(u[2], u[1], v[0])
		q0, r0 := bits.Div64(r1, u[0], v[0])
		return [2]uint64{q0, q1}, r0 != 0, nil
	}
	if u[3] > v[1] || (u[3] == v[1] && u[2] >= v[0]) {
		return [2]uint64{}, false, ErrOverflow
	}
	rem := [2]uint64{u[2], u[3]}
	rem, q1 := divStep128(rem, v, u[1])
	rem, q0 := divStep128(rem, v, u[0])
	return [2]uint64{q0, q1}, rem[0] != 0 || rem[1] != 0, nil
}

func divStep128(rem, v [2]uint64, word uint64) ([2]uint64, uint64) {
	var q uint64
	for range 64 {
		topBit := word >> 63
		word <<= 1
		carry := rem[1] >> 63
		rem[1] = (rem[1] << 1) | (rem[0] >> 63)
		rem[0] = (rem[0] << 1) | topBit
		q <<= 1
		if carry != 0 || ge128(rem, v) {
			lo, borrow := bits.Sub64(rem[0], v[0], 0)
			hi, _ := bits.Sub64(rem[1], v[1], borrow)
			rem = [2]uint64{lo, hi}
			q |= 1
		}
	}
	return rem, q
}

func ge128(a, b [2]uint64) bool {
	return a[1] > b[1] || (a[1] == b[1] && a[0] >= b[0])
}
