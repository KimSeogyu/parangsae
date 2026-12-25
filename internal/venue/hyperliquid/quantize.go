package hyperliquid

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func pow10Int128(exp int) (fixed.Int128, error) {
	if exp < -12 || exp > 18 {
		return fixed.Int128{}, fmt.Errorf("hyperliquid: exponent %d out of range", exp)
	}
	if exp < 0 {
		v := int64(1)
		for range 12 + exp {
			v *= 10
		}
		return fixed.Int128FromRaw(v), nil
	}
	v := int64(1)
	for range exp {
		v *= 10
	}
	return fixed.Int128FromInt(v)
}

func BuildTickTable(szDecimals int, isSpot bool) []spec.TickBand {
	maxDec := 6 - szDecimals
	if isSpot {
		maxDec = 8 - szDecimals
	}
	if maxDec < 0 {
		maxDec = 0
	}
	if maxDec > 8 {
		maxDec = 8
	}
	minTick, err := pow10Int128(-maxDec)
	if err != nil {
		return nil
	}
	bands := []spec.TickBand{{MinPrice: fixed.Int128{}, TickSize: minTick}}
	for k := 0; k <= 8; k++ {
		tick, err := pow10Int128(k - 4)
		if err != nil || tick.Cmp(minTick) <= 0 {
			continue
		}
		minPx, err := pow10Int128(k)
		if err != nil {
			continue
		}
		bands = append(bands, spec.TickBand{MinPrice: minPx, TickSize: tick})
	}
	return bands
}

func tickForPrice(px fixed.Int128, szDecimals int, isSpot bool) (fixed.Int128, error) {
	bands := BuildTickTable(szDecimals, isSpot)
	if len(bands) == 0 {
		return fixed.Int128{}, fmt.Errorf("%w: empty tick table", ErrInvalidConfig)
	}
	tick := bands[0].TickSize
	for _, b := range bands {
		if px.Cmp(b.MinPrice) >= 0 {
			tick = b.TickSize
		}
	}
	if sig := sigFigTick(px); sig.Cmp(tick) > 0 {
		tick = sig
	}
	return tick, nil
}

func sigFigTick(px fixed.Int128) fixed.Int128 {
	if px.Cmp(fixed.ScaleInt128) < 0 {
		return subUnitSigFigTick(px)
	}
	whole, err := px.WholeInt64()
	if err != nil || whole < 100_000 {
		return fixed.Int128{}
	}
	digits := 0
	for v := whole; v > 0; v /= 10 {
		digits++
	}
	if digits <= 5 {
		return fixed.Int128{}
	}
	t, err := pow10Int128(digits - 5)
	if err != nil {
		return fixed.Int128{}
	}
	return t
}

func subUnitSigFigTick(px fixed.Int128) fixed.Int128 {
	for k := -1; k >= -12; k-- {
		p10, err := pow10Int128(k)
		if err != nil {
			continue
		}
		if px.Cmp(p10) >= 0 {
			exp := k - 4
			if exp < -12 {
				return fixed.Int128{}
			}
			t, err := pow10Int128(exp)
			if err != nil {
				return fixed.Int128{}
			}
			return t
		}
	}
	return fixed.Int128{}
}

func QuantizeWirePrice(px fixed.Int128, szDecimals int, isBuy, isSpot bool) (fixed.Int128, error) {
	if px.Sign() <= 0 {
		return fixed.Int128{}, &execution.VenueRejectError{Code: "invalid_price", Message: "price must be positive", Base: execution.ErrOrderRejected}
	}
	tick, err := tickForPrice(px, szDecimals, isSpot)
	if err != nil {
		return fixed.Int128{}, err
	}
	rounded, err := quantizeToTick(px, tick, isBuy)
	if err != nil {
		return fixed.Int128{}, err
	}
	if rounded.Sign() <= 0 {
		return fixed.Int128{}, &execution.VenueRejectError{Code: "invalid_price", Message: "quantized price <= 0", Base: execution.ErrOrderRejected}
	}
	if countSigFigs(fixed.FormatInt128(rounded)) > 5 {
		return fixed.Int128{}, &execution.VenueRejectError{Code: "invalid_price", Message: "price exceeds 5 significant figures", Base: execution.ErrOrderRejected}
	}
	return rounded, nil
}

func quantizeToTick(px, tick fixed.Int128, ceilMode bool) (fixed.Int128, error) {
	one := fixed.Int128FromRaw(1)
	if ceilMode {
		q, err := px.MulDivCeil(one, tick)
		if err != nil {
			return fixed.Int128{}, err
		}
		return q.MulDivCeil(tick, one)
	}
	q, err := px.MulDivFloor(one, tick)
	if err != nil {
		return fixed.Int128{}, err
	}
	return q.MulDivFloor(tick, one)
}

func countSigFigs(s string) int {
	clean := strings.ReplaceAll(s, ".", "")
	clean = strings.TrimLeft(clean, "0")
	if strings.Contains(s, ".") {
		return len(clean)
	}
	clean = strings.TrimRight(clean, "0")
	return len(clean)
}

func FormatWirePrice(px fixed.Int128, szDecimals int, isBuy, isSpot bool) (string, error) {
	q, err := QuantizeWirePrice(px, szDecimals, isBuy, isSpot)
	if err != nil {
		return "", err
	}
	return stripTrailingZeros(fixed.FormatInt128(q)), nil
}

func FormatWireSize(qty fixed.Int128, szDecimals int) (string, error) {
	if qty.Sign() <= 0 {
		return "", &execution.VenueRejectError{Code: "invalid_qty", Message: "quantity must be positive", Base: execution.ErrOrderRejected}
	}
	step, err := pow10Int128(-szDecimals)
	if err != nil {
		return "", err
	}
	q, err := quantizeToTick(qty, step, false)
	if err != nil {
		return "", err
	}
	if q.Sign() <= 0 {
		return "", &execution.VenueRejectError{Code: "below_lot_step", Message: "quantity rounds to zero", Base: execution.ErrOrderRejected}
	}
	return stripTrailingZeros(fixed.FormatInt128(q)), nil
}

func stripTrailingZeros(s string) string {
	if !strings.Contains(s, ".") {
		return s
	}
	s = strings.TrimRight(s, "0")
	return strings.TrimRight(s, ".")
}
