package fixed

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/big"
	"math/bits"
	"strconv"
	"strings"
)

func (s SignedBps) MarshalJSON() ([]byte, error) { return json.Marshal(s.ticks) }

func (s *SignedBps) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	var v int64
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	s.ticks = v
	return nil
}

func FormatInt128(a Int128) string {
	if a.IsZero() {
		return "0"
	}
	neg := a.hi < 0
	mag := mag128(a)
	qHi, rHi := bits.Div64(0, mag[1], uint64(ScaleInt128Val))
	qLo, frac := bits.Div64(rHi, mag[0], uint64(ScaleInt128Val))
	wholeStr := formatWhole128([2]uint64{qLo, qHi})
	sign := ""
	if neg {
		sign = "-"
	}
	if frac == 0 {
		return sign + wholeStr
	}
	fracStr := strings.TrimRight(fmt.Sprintf("%012d", frac), "0")
	return sign + wholeStr + "." + fracStr
}

func formatWhole128(w [2]uint64) string {
	if w[1] == 0 {
		return strconv.FormatUint(w[0], 10)
	}
	const chunk18 = uint64(1_000_000_000_000_000_000)
	q0, r0 := bits.Div64(w[1], w[0], chunk18)
	return fmt.Sprintf("%d%018d", q0, r0)
}

func (a Int128) String() string { return FormatInt128(a) }

func (a Int128) MarshalJSON() ([]byte, error) {
	return json.Marshal(FormatInt128(a))
}

func (a *Int128) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	raw, err := UnquoteJSON(data)
	if err != nil {
		return err
	}
	v, err := ParseInt128(raw)
	if err != nil {
		return err
	}
	*a = v
	return nil
}

func ParseInt128(raw string) (Int128, error) {
	s := strings.TrimSpace(raw)
	if s == "" || s[0] == '+' || strings.ContainsAny(s, "eE") {
		return Int128{}, ErrInvalidText
	}
	neg := false
	if s[0] == '-' {
		neg = true
		s = s[1:]
	}
	if s == "" {
		return Int128{}, ErrInvalidText
	}
	intPart, fracPart, err := cleanDecimalParts(s)
	if err != nil {
		return Int128{}, err
	}
	if len(fracPart) > 12 {
		return Int128{}, ErrPrecisionLoss
	}
	whole, err := parseWhole128(intPart)
	if err != nil {
		return Int128{}, err
	}
	return scaleWhole128(whole, parseFrac128(fracPart), neg)
}

func cleanDecimalParts(s string) (string, string, error) {
	intPart, fracPart, _ := strings.Cut(s, ".")
	if strings.ContainsAny(fracPart, ".,") {
		return "", "", ErrInvalidText
	}
	if strings.Contains(intPart, ",") {
		if !isValidCommaGrouping(intPart) {
			return "", "", ErrInvalidText
		}
		intPart = strings.ReplaceAll(intPart, ",", "")
	}
	if (intPart == "" && fracPart == "") || !allASCII(intPart) || !allASCII(fracPart) {
		return "", "", ErrInvalidText
	}
	return intPart, fracPart, nil
}

func allASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func parseWhole128(intPart string) ([2]uint64, error) {
	var w [2]uint64
	for i := 0; i < len(intPart); i++ {
		var err error
		w, err = mulAdd10(w, uint64(intPart[i]-'0'))
		if err != nil {
			return [2]uint64{}, err
		}
	}
	return w, nil
}

func mulAdd10(w [2]uint64, d uint64) ([2]uint64, error) {
	h0, l0 := bits.Mul64(w[0], 10)
	h1, l1 := bits.Mul64(w[1], 10)
	if h1 != 0 {
		return [2]uint64{}, ErrOverflow
	}
	lo, c1 := bits.Add64(l0, d, 0)
	hi, c2 := bits.Add64(h0, l1, c1)
	if c2 != 0 {
		return [2]uint64{}, ErrOverflow
	}
	return [2]uint64{lo, hi}, nil
}

func parseFrac128(fracPart string) uint64 {
	var frac uint64
	for i := range 12 {
		frac *= 10
		if i < len(fracPart) {
			frac += uint64(fracPart[i] - '0')
		}
	}
	return frac
}

func scaleWhole128(whole [2]uint64, frac uint64, neg bool) (Int128, error) {
	h0, l0 := bits.Mul64(whole[0], uint64(ScaleInt128Val))
	h1, l1 := bits.Mul64(whole[1], uint64(ScaleInt128Val))
	if h1 != 0 {
		return Int128{}, ErrOverflow
	}
	hi, c1 := bits.Add64(h0, l1, 0)
	if c1 != 0 {
		return Int128{}, ErrOverflow
	}
	lo, c2 := bits.Add64(l0, frac, 0)
	hi, c3 := bits.Add64(hi, 0, c2)
	if c3 != 0 {
		return Int128{}, ErrOverflow
	}
	return int128FromMag(hi, lo, neg)
}

type parsedSci struct {
	neg    bool
	digits string
	exp    int
}

func ParseQuantize(raw string, step Int128, mode RoundMode) (Int128, error) {
	if step.Sign() < 0 {
		return Int128{}, ErrNegative
	}
	if mode > RoundCeil {
		return Int128{}, ErrInvalidText
	}
	p, err := parseScientificParts(raw)
	if err != nil {
		return Int128{}, err
	}
	if p.digits == "" {
		return Int128{}, nil
	}
	if p.exp > 40-len(p.digits) {
		return Int128{}, ErrOverflow
	}
	return quantizeDigits(p, step, mode)
}

func parseScientificParts(raw string) (parsedSci, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return parsedSci{}, ErrInvalidText
	}
	s, neg := stripDecimalSign(s)
	if s == "" {
		return parsedSci{}, ErrInvalidText
	}
	mantStr, exp := s, 0
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		mantStr = s[:idx]
		var err error
		exp, err = parseExponent(s[idx+1:])
		if err != nil {
			return parsedSci{}, err
		}
	}
	intPart, fracPart, err := cleanDecimalParts(mantStr)
	if err != nil {
		return parsedSci{}, err
	}
	combined := strings.TrimLeft(intPart+fracPart, "0")
	if combined == "" {
		return parsedSci{}, nil
	}
	trimmed := strings.TrimRight(combined, "0")
	tz := len(combined) - len(trimmed)
	return parsedSci{neg: neg, digits: trimmed, exp: exp - len(fracPart) + tz}, nil
}

func parseExponent(s string) (int, error) {
	if s == "" {
		return 0, ErrInvalidText
	}
	rest, neg := stripDecimalSign(s)
	if rest == "" || !allASCII(rest) {
		return 0, ErrInvalidText
	}
	val := 0
	for i := 0; i < len(rest); i++ {
		val = val*10 + int(rest[i]-'0')
		if val > 1_000_000 {
			if neg {
				return -1_000_000, nil
			}
			return 1_000_000, nil
		}
	}
	if neg {
		return -val, nil
	}
	return val, nil
}

func quantizeDigits(p parsedSci, step Int128, mode RoundMode) (Int128, error) {
	stepBig := big.NewInt(1)
	if step.Sign() > 0 {
		stepBig = step.BigInt()
	}
	q, remNonZero := divQuantizeRatio(p.digits, p.exp+12, stepBig)
	if remNonZero && ((mode == RoundFloor && p.neg) || (mode == RoundCeil && !p.neg)) {
		q.Add(q, big.NewInt(1))
	}
	if step.Sign() > 0 {
		q.Mul(q, stepBig)
	}
	if p.neg {
		q.Neg(q)
	}
	return bigIntToInt128(q)
}

func divQuantizeRatio(digits string, shift int, stepBig *big.Int) (*big.Int, bool) {
	if len(digits)+shift <= 0 {
		return big.NewInt(0), true
	}
	m, _ := new(big.Int).SetString(digits, 10)
	ten := big.NewInt(10)
	if shift >= 0 {
		pow := new(big.Int).Exp(ten, big.NewInt(int64(shift)), nil)
		num := new(big.Int).Mul(m, pow)
		q, r := new(big.Int).QuoRem(num, stepBig, new(big.Int))
		return q, r.Sign() != 0
	}
	pow := new(big.Int).Exp(ten, big.NewInt(int64(-shift)), nil)
	den := new(big.Int).Mul(stepBig, pow)
	q, r := new(big.Int).QuoRem(m, den, new(big.Int))
	return q, r.Sign() != 0
}

func bigIntToInt128(v *big.Int) (Int128, error) {
	if v.Sign() == 0 {
		return Int128{}, nil
	}
	neg := v.Sign() < 0
	mag := new(big.Int).Abs(v)
	if mag.BitLen() > 128 {
		return Int128{}, ErrOverflow
	}
	var buf [16]byte
	mag.FillBytes(buf[:])
	return int128FromMag(binary.BigEndian.Uint64(buf[0:8]), binary.BigEndian.Uint64(buf[8:16]), neg)
}
