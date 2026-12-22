package fixed

import (
	"fmt"
	"math"
	"math/bits"
	"strings"
)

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
	delta, err := MulDivCeil(price.ticks, bps.ticks, BpsDenom)
	if err != nil {
		return Price{}, err
	}
	if isBuy {
		v, err := CheckedAdd(price.ticks, delta)
		if err != nil {
			return Price{}, err
		}
		return Price{ticks: v}, nil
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

func stripDecimalSign(s string) (string, bool) {
	switch s[0] {
	case '-':
		return s[1:], true
	case '+':
		return s[1:], false
	default:
		return s, false
	}
}

func splitDecimalParts(s string) (string, string, error) {
	parts := strings.Split(s, ".")
	if len(parts) > 2 {
		return "", "", ErrInvalidText
	}
	intPart := parts[0]
	fracPart := ""
	if len(parts) == 2 {
		fracPart = parts[1]
	}
	if strings.Contains(fracPart, ",") {
		return "", "", ErrInvalidText
	}
	if strings.Contains(intPart, ",") {
		if !isValidCommaGrouping(intPart) {
			return "", "", ErrInvalidText
		}
		intPart = strings.ReplaceAll(intPart, ",", "")
	}
	if (intPart == "" && fracPart == "") || len(fracPart) > 8 {
		return "", "", ErrInvalidText
	}
	return intPart, fracPart, nil
}

func parseWholeDigits(intPart string) (uint64, error) {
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
	return whole, nil
}

func parseFracDigits(fracPart string) (uint64, error) {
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
	return frac, nil
}

func ParseDecimal(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, ErrInvalidText
	}
	s, neg := stripDecimalSign(s)
	if s == "" {
		return 0, ErrInvalidText
	}
	intPart, fracPart, err := splitDecimalParts(s)
	if err != nil {
		return 0, err
	}
	whole, err := parseWholeDigits(intPart)
	if err != nil {
		return 0, err
	}
	frac, err := parseFracDigits(fracPart)
	if err != nil {
		return 0, err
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
