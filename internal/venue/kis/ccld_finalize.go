package kis

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func parseKSTOrderTimeMicros(ordDate timeline.Date, ordTmd string) (timeline.UtcMicros, error) {
	t := strings.TrimSpace(ordTmd)
	if len(t) != 6 {
		return 0, fmt.Errorf("%w: invalid ord_tmd %q", ErrPayloadInvalid, ordTmd)
	}
	hh, err := strconv.Atoi(t[0:2])
	if err != nil || hh < 0 || hh > 23 {
		return 0, fmt.Errorf("%w: invalid ord_tmd %q", ErrPayloadInvalid, ordTmd)
	}
	mm, err := strconv.Atoi(t[2:4])
	if err != nil || mm < 0 || mm > 59 {
		return 0, fmt.Errorf("%w: invalid ord_tmd %q", ErrPayloadInvalid, ordTmd)
	}
	ss, err := strconv.Atoi(t[4:6])
	if err != nil || ss < 0 || ss > 59 {
		return 0, fmt.Errorf("%w: invalid ord_tmd %q", ErrPayloadInvalid, ordTmd)
	}
	secOfDay := int64(hh*3600 + mm*60 + ss)
	return ordDate.KSTDayStartMicros() + timeline.UtcMicros(secOfDay*1_000_000), nil
}

type ccldPriceContext struct {
	totQty   fixed.Int128
	fillQty  fixed.Int128
	isDupRow bool
}

type ccldResolvedTotals struct {
	filledQty fixed.Int128
	wNotional fixed.Int128
	wQty      fixed.Int128
	avgPx     fixed.Int128
}

func parseCcldDecimal(odno, field, raw string) (fixed.Int128, error) {
	if raw == "" {
		return fixed.Int128{}, nil
	}
	v, err := fixed.ParseInt128(raw)
	if err != nil {
		return fixed.Int128{}, fmt.Errorf("kis ccld order %s %s %q: %w", odno, field, raw, err)
	}
	if v.Sign() < 0 {
		return fixed.Int128{}, fmt.Errorf("kis ccld order %s %s %q: %w", odno, field, raw, fixed.ErrNegative)
	}
	return v, nil
}

func addCheckedWeighted(notional, qty *fixed.Int128, addNot, addQty fixed.Int128) {
	nextNot, err := notional.Add(addNot)
	if err != nil {
		return
	}
	nextQty, err := qty.Add(addQty)
	if err != nil {
		return
	}
	*notional = nextNot
	*qty = nextQty
}

func applyCcldPrices(acc *ccldOrderAccumulator, row kisDailyCcldRow, pctx ccldPriceContext) error {
	rowAvgPx, err := parseCcldDecimal(acc.odno, "avg_prvs", row.AvgPrvs)
	if err != nil {
		return err
	}
	rowUnprPx, err := parseCcldDecimal(acc.odno, "ccld_unpr", row.CcldUnpr)
	if err != nil {
		return err
	}
	recordAvgPrice(acc, pctx.totQty, rowAvgPx)
	if rowUnprPx.Sign() <= 0 {
		return nil
	}
	acc.lastPosCcldUnpr = rowUnprPx
	if pctx.fillQty.Sign() <= 0 {
		return nil
	}
	if !pctx.isDupRow {
		acc.rawFills = append(acc.rawFills, rawCcldFill{
			ordDt: row.OrdDt, ccldTmd: row.CcldTmd, qty: pctx.fillQty, price: rowUnprPx,
		})
	}
	notional, err := pctx.fillQty.MulDivTrunc(rowUnprPx, fixed.ScaleInt128)
	if err != nil {
		return nil
	}
	addCheckedWeighted(&acc.weightedNotional, &acc.weightedQty, notional, pctx.fillQty)
	if !pctx.isDupRow {
		addCheckedWeighted(&acc.dedupWeightedNotional, &acc.dedupWeightedQty, notional, pctx.fillQty)
	}
	return nil
}

func recordAvgPrice(acc *ccldOrderAccumulator, totQty, rowAvgPx fixed.Int128) {
	if rowAvgPx.Sign() <= 0 {
		return
	}
	if totQty.Cmp(acc.bestTotForAvg) > 0 {
		acc.bestTotForAvg = totQty
		acc.avgFromMaxTot = rowAvgPx
	} else if totQty == acc.bestTotForAvg && totQty.Sign() > 0 && acc.avgFromMaxTot.IsZero() {
		acc.avgFromMaxTot = rowAvgPx
	}
	acc.lastPosAvgPrvs = rowAvgPx
}

func resolveCcldFilled(acc *ccldOrderAccumulator) (fixed.Int128, bool, error) {
	usedDedup := false
	filledQty := acc.maxTotCcldQty
	if filledQty.IsZero() && acc.sumCcldQty.Sign() > 0 {
		filledQty = acc.sumCcldQty
		if !acc.isCanceled && acc.hasRmnQty {
			impliedFilled, err := acc.maxOrdQty.Sub(acc.minRmnQty)
			if err == nil && impliedFilled.Sign() > 0 && filledQty.Cmp(impliedFilled) > 0 && acc.dedupSumCcldQty == impliedFilled {
				filledQty = acc.dedupSumCcldQty
				usedDedup = true
			}
		}
	}
	if filledQty.Cmp(acc.maxOrdQty) > 0 {
		return fixed.Int128{}, false, fmt.Errorf("%w: inconsistent ccld quantities ord=%s filled=%s on %s", ErrPayloadInvalid, acc.maxOrdQty, filledQty, acc.odno)
	}
	return filledQty, usedDedup, nil
}

func resolveCcldRemainingAndState(acc *ccldOrderAccumulator, filledQty fixed.Int128) (fixed.Int128, bool, spec.OrderState) {
	isCanceled := acc.isCanceled
	if !isCanceled && filledQty.Cmp(acc.maxOrdQty) < 0 && acc.hasRmnQty && acc.minRmnQty.IsZero() {
		isCanceled = true
	}
	var rmnQty fixed.Int128
	switch {
	case filledQty.Cmp(acc.maxOrdQty) >= 0 || isCanceled:
		rmnQty = fixed.Int128{}
	case acc.hasRmnQty:
		rmnQty = acc.minRmnQty
		if maxRem, err := acc.maxOrdQty.Sub(filledQty); err == nil && rmnQty.Cmp(maxRem) > 0 {
			rmnQty = maxRem
		}
	default:
		rmnQty, _ = acc.maxOrdQty.Sub(filledQty)
	}
	var state spec.OrderState
	switch {
	case filledQty.Cmp(acc.maxOrdQty) >= 0:
		state = spec.StateFilled
	case isCanceled:
		state = spec.StateCanceled
	case filledQty.Sign() > 0:
		state = spec.StatePartialFill
	default:
		state = spec.StateAcked
	}
	return rmnQty, isCanceled, state
}

func resolveCcldAvgPrice(acc *ccldOrderAccumulator, filledQty, wNot, wQty fixed.Int128) fixed.Int128 {
	if filledQty.Sign() <= 0 {
		return fixed.Int128{}
	}
	switch {
	case acc.avgFromMaxTot.Sign() > 0:
		return acc.avgFromMaxTot
	case acc.lastPosAvgPrvs.Sign() > 0:
		return acc.lastPosAvgPrvs
	case wQty.Sign() > 0:
		if vwap, err := wNot.MulDivTrunc(fixed.ScaleInt128, wQty); err == nil {
			return vwap
		}
	case acc.lastPosCcldUnpr.Sign() > 0:
		return acc.lastPosCcldUnpr
	case acc.maxTotCcldAmt.Sign() > 0 && acc.bestTotForAmt == filledQty:
		if vwap, err := acc.maxTotCcldAmt.MulDivTrunc(fixed.ScaleInt128, filledQty); err == nil {
			return vwap
		}
	}
	return fixed.Int128{}
}

func resolveCcldNotional(acc *ccldOrderAccumulator, totals ccldResolvedTotals) (fixed.Int128, error) {
	if totals.filledQty.Sign() <= 0 {
		return fixed.Int128{}, nil
	}
	switch {
	case acc.maxTotCcldAmt.Sign() > 0 && acc.bestTotForAmt == totals.filledQty:
		return acc.maxTotCcldAmt, nil
	case totals.wQty == totals.filledQty && totals.wNotional.Sign() > 0:
		return totals.wNotional, nil
	case totals.avgPx.Sign() > 0:
		return totals.filledQty.MulDivTrunc(totals.avgPx, fixed.ScaleInt128)
	default:
		return fixed.Int128{}, nil
	}
}

func finalizeCcldOrder(acc *ccldOrderAccumulator) (aggregatedCcldOrder, error) {
	if !acc.hasOrdQty || acc.maxOrdQty.Sign() <= 0 {
		return aggregatedCcldOrder{}, fmt.Errorf("%w: non-positive ord_qty on %s", ErrPayloadInvalid, acc.odno)
	}
	filledQty, usedDedup, err := resolveCcldFilled(acc)
	if err != nil {
		return aggregatedCcldOrder{}, err
	}
	wNot, wQty := acc.weightedNotional, acc.weightedQty
	if usedDedup {
		wNot, wQty = acc.dedupWeightedNotional, acc.dedupWeightedQty
	}
	rmnQty, isCanceled, state := resolveCcldRemainingAndState(acc, filledQty)
	if filledQty.Cmp(acc.maxOrdQty) >= 0 {
		filledQty = acc.maxOrdQty
	}
	avgPx := resolveCcldAvgPrice(acc, filledQty, wNot, wQty)
	totals := ccldResolvedTotals{filledQty: filledQty, wNotional: wNot, wQty: wQty, avgPx: avgPx}
	cumNotional, err := resolveCcldNotional(acc, totals)
	if err != nil {
		return aggregatedCcldOrder{}, err
	}
	return aggregatedCcldOrder{
		OrgNo:        acc.orgNo,
		Odno:         acc.odno,
		OrdDt:        acc.ordDt,
		OrdTmd:       acc.ordTmd,
		Symbol:       acc.symbol,
		Side:         acc.side,
		OrderQty:     acc.maxOrdQty,
		LimitPrice:   acc.limitPrice,
		FilledQty:    filledQty,
		RemainingQty: rmnQty,
		AvgFillPrice: avgPx,
		CumNotional:  cumNotional,
		Fills:        buildFillReports(acc, filledQty),
		IsCanceled:   isCanceled,
		State:        state,
	}, nil
}

func buildFillReports(acc *ccldOrderAccumulator, filledQty fixed.Int128) []execution.FillReport {
	if filledQty.Sign() <= 0 || len(acc.rawFills) == 0 {
		return nil
	}
	var sumQty fixed.Int128
	reports := make([]execution.FillReport, 0, len(acc.rawFills))
	vid := formatVenueOrderID(acc.orgNo, acc.odno)
	for i, rf := range acc.rawFills {
		if rf.qty.Sign() <= 0 || rf.price.Sign() <= 0 {
			continue
		}
		var err error
		sumQty, err = sumQty.Add(rf.qty)
		if err != nil {
			return nil
		}
		var execUs int64
		if dt, err := timeline.ParseDate(rf.ordDt); err == nil && rf.ccldTmd != "" {
			if us, err := parseKSTOrderTimeMicros(dt, rf.ccldTmd); err == nil {
				execUs = int64(us)
			}
		}
		reports = append(reports, execution.FillReport{
			VenueFillID:  fmt.Sprintf("%s:%s:%s:%d", vid, rf.ordDt, rf.ccldTmd, i),
			Qty:          rf.qty,
			Price:        rf.price,
			FeeAsset:     spec.AssetKRW,
			ExecutedAtUs: execUs,
		})
	}
	if sumQty != filledQty {
		return nil
	}
	return reports
}
