package forward

import (
	"math/big"
	"strings"
)

const (
	maxCanonicalJSONDepth = 512
	maxCanonicalNumDigits = 4096
)

type jsonNumParts struct {
	neg        bool
	intDigits  string
	fracDigits string
	expPart    string
}

func splitJSONNumber(numStr string) (jsonNumParts, error) {
	if numStr == "" {
		return jsonNumParts{}, ErrInvalidEntry
	}
	s := numStr
	neg := false
	if s[0] == '-' {
		neg = true
		s = s[1:]
	}
	if s == "" {
		return jsonNumParts{}, ErrInvalidEntry
	}
	mant := s
	expPart := ""
	if eIdx := strings.IndexAny(s, "eE"); eIdx >= 0 {
		mant = s[:eIdx]
		expPart = s[eIdx+1:]
		if expPart == "" {
			return jsonNumParts{}, ErrInvalidEntry
		}
	}
	intDigits := mant
	fracDigits := ""
	if dotIdx := strings.IndexByte(mant, '.'); dotIdx >= 0 {
		intDigits = mant[:dotIdx]
		fracDigits = mant[dotIdx+1:]
	}
	if intDigits == "" {
		return jsonNumParts{}, ErrInvalidEntry
	}
	return jsonNumParts{
		neg:        neg,
		intDigits:  intDigits,
		fracDigits: fracDigits,
		expPart:    expPart,
	}, nil
}

func scanDigits(allDigits string) (int, int, error) {
	firstNZ := -1
	lastNZ := -1
	for i := 0; i < len(allDigits); i++ {
		c := allDigits[i]
		if c < '0' || c > '9' {
			return 0, 0, ErrInvalidEntry
		}
		if c == '0' {
			continue
		}
		if firstNZ < 0 {
			firstNZ = i
		}
		lastNZ = i
	}
	return firstNZ, lastNZ, nil
}

func parseJSONExponent(expPart string) (*big.Int, error) {
	expVal := big.NewInt(0)
	if expPart == "" {
		return expVal, nil
	}
	expSign := 1
	ep := expPart
	switch ep[0] {
	case '+':
		ep = ep[1:]
	case '-':
		expSign = -1
		ep = ep[1:]
	}
	if ep == "" {
		return nil, ErrInvalidEntry
	}
	for i := 0; i < len(ep); i++ {
		if ep[i] < '0' || ep[i] > '9' {
			return nil, ErrInvalidEntry
		}
	}
	if _, ok := expVal.SetString(ep, 10); !ok {
		return nil, ErrInvalidEntry
	}
	if expSign < 0 {
		expVal.Neg(expVal)
	}
	return expVal, nil
}

func canExpandDecimal(sigDigits string, totalExp *big.Int) bool {
	if len(sigDigits) > maxCanonicalNumDigits || !totalExp.IsInt64() {
		return false
	}
	te := totalExp.Int64()
	return te >= -maxCanonicalNumDigits && te < maxCanonicalNumDigits
}

func formatSciNumber(neg bool, sigDigits string, totalExp *big.Int) string {
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	b.WriteByte(sigDigits[0])
	if len(sigDigits) > 1 {
		b.WriteByte('.')
		b.WriteString(sigDigits[1:])
	}
	b.WriteByte('e')
	b.WriteString(totalExp.String())
	return b.String()
}

func countFactorsOfFive(remDen *big.Int) (int, error) {
	five := big.NewInt(5)
	one := big.NewInt(1)
	rem := new(big.Int)
	bCount := 0
	for remDen.Cmp(one) > 0 {
		remDen.QuoRem(remDen, five, rem)
		if rem.Sign() != 0 {
			return 0, ErrInvalidEntry
		}
		bCount++
		if bCount > maxCanonicalNumDigits*2 {
			return 0, ErrInvalidEntry
		}
	}
	return bCount, nil
}

func formatScaledDecimal(isNeg bool, digits string, k int) string {
	var out strings.Builder
	if isNeg {
		out.WriteByte('-')
	}
	if len(digits) <= k {
		out.WriteString("0.")
		out.WriteString(strings.Repeat("0", k-len(digits)))
		out.WriteString(digits)
		return out.String()
	}
	split := len(digits) - k
	out.WriteString(digits[:split])
	out.WriteByte('.')
	out.WriteString(digits[split:])
	return out.String()
}

func formatFixedDecimal(numStr string) (string, error) {
	r, ok := new(big.Rat).SetString(numStr)
	if !ok {
		return "", ErrInvalidEntry
	}
	if r.Sign() == 0 {
		return "0", nil
	}
	isNeg := r.Sign() < 0
	num := new(big.Int).Abs(r.Num())
	den := new(big.Int).Set(r.Denom())
	if den.Cmp(big.NewInt(1)) == 0 {
		ds := num.String()
		if isNeg {
			return "-" + ds, nil
		}
		return ds, nil
	}
	a := int(den.TrailingZeroBits())
	remDen := new(big.Int).Rsh(den, uint(a))
	bCount, err := countFactorsOfFive(remDen)
	if err != nil {
		return "", err
	}
	k := max(a, bCount)
	scaledNum := new(big.Int).Set(num)
	if a > bCount {
		pow5 := new(big.Int).Exp(big.NewInt(5), big.NewInt(int64(a-bCount)), nil)
		scaledNum.Mul(scaledNum, pow5)
	} else if bCount > a {
		scaledNum.Lsh(scaledNum, uint(bCount-a))
	}
	return formatScaledDecimal(isNeg, scaledNum.String(), k), nil
}

func canonicalizeJSONNumber(numStr string) (string, error) {
	parts, err := splitJSONNumber(numStr)
	if err != nil {
		return "", err
	}
	allDigits := parts.intDigits + parts.fracDigits
	firstNZ, lastNZ, err := scanDigits(allDigits)
	if err != nil {
		return "", err
	}
	expVal, err := parseJSONExponent(parts.expPart)
	if err != nil {
		return "", err
	}
	if firstNZ < 0 {
		return "0", nil
	}
	sigDigits := allDigits[firstNZ : lastNZ+1]
	baseExp := int64(len(parts.intDigits) - firstNZ - 1)
	totalExp := new(big.Int).Add(big.NewInt(baseExp), expVal)
	if !canExpandDecimal(sigDigits, totalExp) {
		return formatSciNumber(parts.neg, sigDigits, totalExp), nil
	}
	return formatFixedDecimal(numStr)
}
