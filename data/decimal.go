package data

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/fixed"
)

const (
	tickFracDigits  = 8
	maxImportExp10  = 18
	decimalDigitSet = "0123456789"
)

func parseDecimalString(raw string) (int64, error) {
	plain := strings.TrimSpace(raw)
	if expIdx := strings.IndexAny(plain, "eE"); expIdx >= 0 {
		var err error
		plain, err = expandExponent(plain[:expIdx], plain[expIdx+1:])
		if err != nil {
			return 0, err
		}
	}
	ticks, err := roundToTicks(plain)
	if errors.Is(err, fixed.ErrOverflow) {
		return 0, fmt.Errorf("%w: %q is outside the storable range of ±%s", err, raw, fixed.FormatDecimal(math.MaxInt64))
	}
	return ticks, err
}

func expandExponent(mantissa, expText string) (string, error) {
	exp, err := strconv.Atoi(expText)
	if err != nil || exp < -maxImportExp10 || exp > maxImportExp10 {
		return "", fmt.Errorf("%w: invalid exponent %q", fixed.ErrInvalidText, expText)
	}
	sign := ""
	if strings.HasPrefix(mantissa, "-") || strings.HasPrefix(mantissa, "+") {
		sign, mantissa = mantissa[:1], mantissa[1:]
	}
	whole, frac, _ := strings.Cut(mantissa, ".")
	if whole+frac == "" || strings.Contains(mantissa, ",") {
		return "", fmt.Errorf("%w: invalid mantissa %q", fixed.ErrInvalidText, mantissa)
	}
	if exp < 0 {
		whole = strings.Repeat("0", -exp) + whole
		point := len(whole) + exp
		return sign + whole[:point] + "." + whole[point:] + frac, nil
	}
	frac += strings.Repeat("0", exp)
	return sign + whole + frac[:exp] + "." + frac[exp:], nil
}

func roundToTicks(plain string) (int64, error) {
	kept, dropped := plain, ""
	if point := strings.IndexByte(plain, '.'); point >= 0 && len(plain) > point+1+tickFracDigits {
		cut := point + 1 + tickFracDigits
		kept, dropped = plain[:cut], plain[cut:]
	}
	if kept != strings.TrimSpace(kept) || strings.Trim(dropped, decimalDigitSet) != "" {
		return 0, fmt.Errorf("%w: %q", fixed.ErrInvalidText, plain)
	}
	ticks, err := fixed.ParseDecimal(kept)
	if err != nil {
		return 0, err
	}
	if dropped != "" && dropped[0] >= '5' {
		step := int64(1)
		if strings.HasPrefix(plain, "-") {
			step = -1
		}
		return fixed.CheckedAdd(ticks, step)
	}
	if ticks == 0 && strings.Trim(dropped, "0") != "" {
		return 0, fmt.Errorf("%w: nonzero value %q rounds to zero at %d decimals", fixed.ErrInvalidText, plain, tickFracDigits)
	}
	return ticks, nil
}

func parsePriceDecimal(raw string) (fixed.Price, error) {
	ticks, err := parseDecimalString(raw)
	if err != nil {
		return fixed.Price{}, err
	}
	return fixed.NewPrice(ticks)
}

func parseQtyDecimal(raw string) (fixed.Qty, error) {
	ticks, err := parseDecimalString(raw)
	if err != nil {
		return fixed.Qty{}, err
	}
	return fixed.NewQty(ticks)
}
