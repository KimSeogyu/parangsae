package ibkr

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

const priceFractionDigits = 8

type averagePrice decimalTicks

func (p *averagePrice) UnmarshalJSON(raw []byte) error {
	decoded, err := decodeDecimalTicks(raw, parseAveragePrice)
	if err != nil {
		return err
	}
	*p = averagePrice(decoded)
	return nil
}

func parseAveragePrice(s string) (int64, error) {
	whole, frac, _ := strings.Cut(s, ".")
	if len(frac) <= priceFractionDigits {
		return fixed.ParseDecimal(s)
	}
	if strings.HasPrefix(whole, "-") {
		return 0, fixed.ErrNegative
	}
	kept, dropped := frac[:priceFractionDigits], frac[priceFractionDigits:]
	if strings.Trim(dropped, "0123456789") != "" {
		return 0, fixed.ErrInvalidText
	}
	ticks, err := fixed.ParseDecimal(whole + "." + kept)
	if err != nil || dropped[0] < '5' {
		return ticks, err
	}
	return fixed.CheckedAdd(ticks, 1)
}
