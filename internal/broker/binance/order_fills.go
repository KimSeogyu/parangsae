package binance

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type fillMetrics struct {
	avgPrice    fixed.Price
	cumNotional fixed.Notional
	fee         fixed.Notional
}

func parseBinanceDecimal(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	if intPart, fracPart, hasDot := strings.Cut(s, "."); hasDot {
		trimmed := strings.TrimRight(fracPart, "0")
		if trimmed == "" {
			s = intPart
		} else {
			s = intPart + "." + trimmed
		}
	}
	return fixed.ParseDecimal(s)
}

func parseBinanceDecimalTrunc(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	if intPart, fracPart, hasDot := strings.Cut(s, "."); hasDot {
		if len(fracPart) > 8 {
			fracPart = fracPart[:8]
		}
		trimmed := strings.TrimRight(fracPart, "0")
		if trimmed == "" {
			s = intPart
		} else {
			s = intPart + "." + trimmed
		}
	}
	return fixed.ParseDecimal(s)
}

func resolveFillMetrics(out binanceOrderResponse, baseAsset string, filledQty fixed.Qty) (fillMetrics, error) {
	cumRaw := out.CummulativeQuoteQty
	if strings.TrimSpace(cumRaw) == "" {
		cumRaw = out.CumQuote
	}
	cumTicks, err := parseBinanceDecimalTrunc(cumRaw)
	if err != nil {
		return fillMetrics{}, fmt.Errorf("%w: cumQuote %q: %w", execution.ErrPayloadInvalid, cumRaw, err)
	}
	avgTicks, err := parseBinanceDecimal(out.AvgPrice)
	if err != nil {
		return fillMetrics{}, fmt.Errorf("%w: avgPrice %q: %w", execution.ErrPayloadInvalid, out.AvgPrice, err)
	}
	feeTicks, err := sumSpotFillsFee(out.Fills, baseAsset, &cumTicks)
	if err != nil {
		return fillMetrics{}, err
	}
	return finalizeFillMetrics(avgTicks, cumTicks, feeTicks, filledQty)
}

func finalizeFillMetrics(avgTicks, cumTicks, feeTicks int64, filledQty fixed.Qty) (fillMetrics, error) {
	var err error
	if avgTicks == 0 && cumTicks > 0 && filledQty.Ticks() > 0 {
		avgTicks, err = fixed.MulDivTrunc(cumTicks, fixed.Scale, filledQty.Ticks())
		if err != nil {
			return fillMetrics{}, err
		}
	}
	avgPx, err := fixed.NewPrice(avgTicks)
	if err != nil {
		return fillMetrics{}, err
	}
	if cumTicks == 0 && avgPx.Ticks() > 0 && filledQty.Ticks() > 0 {
		n, err := fixed.CalcNotional(avgPx, filledQty)
		if err != nil {
			return fillMetrics{}, err
		}
		cumTicks = n.Ticks()
	}
	cumNotional, err := fixed.NewNotional(cumTicks)
	if err != nil {
		return fillMetrics{}, err
	}
	feeNotional, err := fixed.NewNotional(feeTicks)
	if err != nil {
		return fillMetrics{}, err
	}
	return fillMetrics{avgPrice: avgPx, cumNotional: cumNotional, fee: feeNotional}, nil
}

func calcSingleFillNotional(f binanceOrderFill) (int64, error) {
	pxTicks, err := parseBinanceDecimal(f.Price)
	if err != nil {
		return 0, err
	}
	qtyTicks, err := parseBinanceDecimal(f.Qty)
	if err != nil {
		return 0, err
	}
	px, err := fixed.NewPrice(pxTicks)
	if err != nil {
		return 0, err
	}
	qty, err := fixed.NewQty(qtyTicks)
	if err != nil {
		return 0, err
	}
	notional, err := fixed.CalcNotional(px, qty)
	if err != nil {
		return 0, err
	}
	return notional.Ticks(), nil
}

func calcFillFee(f binanceOrderFill, baseAsset string) (int64, error) {
	commTicks, err := parseBinanceDecimalTrunc(f.Commission)
	if err != nil {
		return 0, fmt.Errorf("%w: commission %q: %w", execution.ErrPayloadInvalid, f.Commission, err)
	}
	if baseAsset == "" || f.CommissionAsset != baseAsset {
		return commTicks, nil
	}
	pxTicks, err := parseBinanceDecimal(f.Price)
	if err != nil {
		return 0, fmt.Errorf("%w: fill price %q: %w", execution.ErrPayloadInvalid, f.Price, err)
	}
	return fixed.MulDivTrunc(commTicks, pxTicks, fixed.Scale)
}

func sumSpotFillsFee(fills []binanceOrderFill, baseAsset string, cumTicks *int64) (int64, error) {
	var feeSum int64
	var calcCum int64
	for _, f := range fills {
		feeTicks, err := calcFillFee(f, baseAsset)
		if err != nil {
			return 0, err
		}
		if feeSum, err = fixed.CheckedAdd(feeSum, feeTicks); err != nil {
			return 0, err
		}
		if *cumTicks != 0 {
			continue
		}
		nTicks, err := calcSingleFillNotional(f)
		if err != nil {
			return 0, err
		}
		if calcCum, err = fixed.CheckedAdd(calcCum, nTicks); err != nil {
			return 0, err
		}
	}
	if *cumTicks == 0 && calcCum > 0 {
		*cumTicks = calcCum
	}
	return feeSum, nil
}
