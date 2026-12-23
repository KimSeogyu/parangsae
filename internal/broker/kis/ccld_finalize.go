package kis

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func parseKSTOrderTimeMicros(ordDate timeline.Date, ordTmd string) (timeline.UtcMicros, error) {
	t := strings.TrimSpace(ordTmd)
	if len(t) != 6 {
		return 0, fmt.Errorf("%w: invalid ord_tmd %q", execution.ErrPayloadInvalid, ordTmd)
	}
	hh, err := strconv.Atoi(t[0:2])
	if err != nil || hh < 0 || hh > 23 {
		return 0, fmt.Errorf("%w: invalid ord_tmd %q", execution.ErrPayloadInvalid, ordTmd)
	}
	mm, err := strconv.Atoi(t[2:4])
	if err != nil || mm < 0 || mm > 59 {
		return 0, fmt.Errorf("%w: invalid ord_tmd %q", execution.ErrPayloadInvalid, ordTmd)
	}
	ss, err := strconv.Atoi(t[4:6])
	if err != nil || ss < 0 || ss > 59 {
		return 0, fmt.Errorf("%w: invalid ord_tmd %q", execution.ErrPayloadInvalid, ordTmd)
	}
	secOfDay := int64(hh*3600 + mm*60 + ss)
	return ordDate.KSTDayStartMicros() + timeline.UtcMicros(secOfDay*1_000_000), nil
}

type ccldPriceContext struct {
	totTicks int64
	fillQty  fixed.Qty
	isDupRow bool
}

type ccldResolvedTotals struct {
	filledTicks int64
	wNotTicks   int64
	wQtyTicks   int64
	filledQty   fixed.Qty
	avgPx       fixed.Price
}

func parseCcldPrice(odno, field, raw string) (fixed.Price, error) {
	if raw == "" {
		return fixed.Price{}, nil
	}
	ticks, err := fixed.ParseDecimal(raw)
	if err != nil {
		return fixed.Price{}, fmt.Errorf("kis ccld order %s %s %q: %w", odno, field, raw, err)
	}
	px, err := fixed.NewPrice(ticks)
	if err != nil {
		return fixed.Price{}, fmt.Errorf("kis ccld order %s %s %q: %w", odno, field, raw, err)
	}
	return px, nil
}

func addCheckedWeighted(notTicks, qtyTicks *int64, addNot, addQty int64) {
	nextNot, err := fixed.CheckedAdd(*notTicks, addNot)
	if err != nil {
		return
	}
	nextQty, err := fixed.CheckedAdd(*qtyTicks, addQty)
	if err != nil {
		return
	}
	*notTicks = nextNot
	*qtyTicks = nextQty
}

func applyCcldPrices(acc *ccldOrderAccumulator, row kisDailyCcldRow, pctx ccldPriceContext) error {
	rowAvgPx, err := parseCcldPrice(acc.odno, "avg_prvs", row.AvgPrvs)
	if err != nil {
		return err
	}
	rowUnprPx, err := parseCcldPrice(acc.odno, "ccld_unpr", row.CcldUnpr)
	if err != nil {
		return err
	}
	if pctx.totTicks > acc.bestTotForAvg && rowAvgPx.Ticks() > 0 {
		acc.bestTotForAvg = pctx.totTicks
		acc.avgFromMaxTot = rowAvgPx
	} else if pctx.totTicks == acc.bestTotForAvg && pctx.totTicks > 0 && acc.avgFromMaxTot.IsZero() && rowAvgPx.Ticks() > 0 {
		acc.avgFromMaxTot = rowAvgPx
	}
	if rowAvgPx.Ticks() > 0 {
		acc.lastPosAvgPrvs = rowAvgPx
	}
	if rowUnprPx.Ticks() <= 0 {
		return nil
	}
	acc.lastPosCcldUnpr = rowUnprPx
	if pctx.fillQty.Ticks() <= 0 {
		return nil
	}
	notional, err := fixed.CalcNotional(rowUnprPx, pctx.fillQty)
	if err != nil {
		return nil
	}
	addCheckedWeighted(&acc.weightedNotionalTicks, &acc.weightedQtyTicks, notional.Ticks(), pctx.fillQty.Ticks())
	if !pctx.isDupRow {
		addCheckedWeighted(&acc.dedupWeightedNotionalTicks, &acc.dedupWeightedQtyTicks, notional.Ticks(), pctx.fillQty.Ticks())
	}
	return nil
}

func resolveCcldFilledTicks(acc *ccldOrderAccumulator) (int64, bool, error) {
	usedDedup := false
	filledTicks := acc.maxTotCcldTicks
	if filledTicks == 0 && acc.sumCcldTicks > 0 {
		filledTicks = acc.sumCcldTicks
		if !acc.isCanceled && acc.hasRmnQty {
			impliedFilled := acc.maxOrdTicks - acc.minRmnTicks
			if impliedFilled > 0 && filledTicks > impliedFilled && acc.dedupSumCcldTicks == impliedFilled {
				filledTicks = acc.dedupSumCcldTicks
				usedDedup = true
			}
		}
	}
	if filledTicks > acc.maxOrdTicks {
		return 0, false, fmt.Errorf("%w: inconsistent ccld quantities ord=%d filled=%d on %s", execution.ErrPayloadInvalid, acc.maxOrdTicks, filledTicks, acc.odno)
	}
	return filledTicks, usedDedup, nil
}

func resolveCcldRemainingAndState(acc *ccldOrderAccumulator, filledTicks int64) (int64, bool, execution.OrderState) {
	isCanceled := acc.isCanceled
	if !isCanceled && filledTicks < acc.maxOrdTicks && acc.hasRmnQty && acc.minRmnTicks == 0 {
		isCanceled = true
	}
	var rmnTicks int64
	switch {
	case filledTicks >= acc.maxOrdTicks || isCanceled:
		rmnTicks = 0
	case acc.hasRmnQty:
		rmnTicks = acc.minRmnTicks
		if maxRem := acc.maxOrdTicks - filledTicks; rmnTicks > maxRem {
			rmnTicks = maxRem
		}
	default:
		rmnTicks = acc.maxOrdTicks - filledTicks
	}
	var state execution.OrderState
	switch {
	case filledTicks >= acc.maxOrdTicks:
		state = execution.StateFilled
	case isCanceled:
		state = execution.StateCanceled
	case filledTicks > 0:
		state = execution.StatePartiallyFilled
	default:
		state = execution.StateAcked
	}
	return rmnTicks, isCanceled, state
}

func resolveCcldAvgPrice(acc *ccldOrderAccumulator, filledTicks, wNotTicks, wQtyTicks int64) fixed.Price {
	if filledTicks <= 0 {
		return fixed.Price{}
	}
	switch {
	case acc.avgFromMaxTot.Ticks() > 0:
		return acc.avgFromMaxTot
	case acc.lastPosAvgPrvs.Ticks() > 0:
		return acc.lastPosAvgPrvs
	case wQtyTicks > 0:
		if vwapTicks, err := fixed.MulDivTrunc(wNotTicks, fixed.Scale, wQtyTicks); err == nil {
			px, _ := fixed.NewPrice(vwapTicks)
			return px
		}
	case acc.lastPosCcldUnpr.Ticks() > 0:
		return acc.lastPosCcldUnpr
	case acc.maxTotCcldAmtTicks > 0 && acc.bestTotForAmt == filledTicks:
		if vwapTicks, err := fixed.MulDivTrunc(acc.maxTotCcldAmtTicks, fixed.Scale, filledTicks); err == nil {
			px, _ := fixed.NewPrice(vwapTicks)
			return px
		}
	}
	return fixed.Price{}
}

func resolveCcldNotional(acc *ccldOrderAccumulator, totals ccldResolvedTotals) (fixed.Notional, error) {
	if totals.filledTicks <= 0 {
		return fixed.Notional{}, nil
	}
	switch {
	case acc.maxTotCcldAmtTicks > 0 && acc.bestTotForAmt == totals.filledTicks:
		return fixed.NewNotional(acc.maxTotCcldAmtTicks)
	case totals.wQtyTicks == totals.filledTicks && totals.wNotTicks > 0:
		return fixed.NewNotional(totals.wNotTicks)
	case totals.avgPx.Ticks() > 0:
		return fixed.CalcNotional(totals.avgPx, totals.filledQty)
	default:
		return fixed.Notional{}, nil
	}
}

func finalizeCcldOrder(acc *ccldOrderAccumulator) (aggregatedCcldOrder, error) {
	if !acc.hasOrdQty || acc.maxOrdTicks <= 0 {
		return aggregatedCcldOrder{}, fmt.Errorf("%w: non-positive ord_qty on %s", execution.ErrPayloadInvalid, acc.odno)
	}
	filledTicks, usedDedup, err := resolveCcldFilledTicks(acc)
	if err != nil {
		return aggregatedCcldOrder{}, err
	}
	wNotTicks, wQtyTicks := acc.weightedNotionalTicks, acc.weightedQtyTicks
	if usedDedup {
		wNotTicks, wQtyTicks = acc.dedupWeightedNotionalTicks, acc.dedupWeightedQtyTicks
	}
	rmnTicks, isCanceled, state := resolveCcldRemainingAndState(acc, filledTicks)
	if filledTicks >= acc.maxOrdTicks {
		filledTicks = acc.maxOrdTicks
	}
	avgPx := resolveCcldAvgPrice(acc, filledTicks, wNotTicks, wQtyTicks)
	ordQty, err := fixed.NewQty(acc.maxOrdTicks)
	if err != nil {
		return aggregatedCcldOrder{}, err
	}
	filledQty, err := fixed.NewQty(filledTicks)
	if err != nil {
		return aggregatedCcldOrder{}, err
	}
	rmnQty, err := fixed.NewQty(rmnTicks)
	if err != nil {
		return aggregatedCcldOrder{}, err
	}
	totals := ccldResolvedTotals{
		filledTicks: filledTicks,
		wNotTicks:   wNotTicks,
		wQtyTicks:   wQtyTicks,
		filledQty:   filledQty,
		avgPx:       avgPx,
	}
	cumNotional, err := resolveCcldNotional(acc, totals)
	if err != nil {
		return aggregatedCcldOrder{}, err
	}
	return aggregatedCcldOrder{
		OrgNo:           acc.orgNo,
		Odno:            acc.odno,
		OrdDt:           acc.ordDt,
		OrdTmd:          acc.ordTmd,
		Symbol:          acc.symbol,
		Side:            acc.side,
		OrderQty:        ordQty,
		FilledQty:       filledQty,
		RemainingQty:    rmnQty,
		AvgFillPrice:    avgPx,
		CumFillNotional: cumNotional,
		IsCanceled:      isCanceled,
		State:           state,
	}, nil
}
