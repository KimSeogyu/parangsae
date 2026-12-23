package eval

import (
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func ExcessReturns(returns, rfPerStep []float64) ([]float64, error) {
	if len(returns) != len(rfPerStep) {
		return nil, ErrLengthMismatch
	}
	if !allFinite(returns) || !allFinite(rfPerStep) {
		return nil, ErrInvalidInput
	}
	if len(returns) == 0 {
		return nil, nil
	}
	out := make([]float64, len(returns))
	for i := range returns {
		diff := returns[i] - rfPerStep[i]
		if !isFinite(diff) {
			return nil, ErrInvalidInput
		}
		out[i] = diff
	}
	return out, nil
}

type eodEquityPoint struct {
	date timeline.Date
	eq   int64
}

func collapseEODPoints(dates []timeline.Date, equityTicks []int64) []eodEquityPoint {
	pts := make([]eodEquityPoint, 0, len(dates))
	needsSort := false
	for i, d := range dates {
		if d.IsZero() {
			continue
		}
		if len(pts) > 0 && d.Before(pts[len(pts)-1].date) {
			needsSort = true
		}
		pts = append(pts, eodEquityPoint{date: d, eq: equityTicks[i]})
	}
	if len(pts) < 2 {
		return nil
	}
	if needsSort {
		sort.SliceStable(pts, func(i, j int) bool {
			return pts[i].date.Before(pts[j].date)
		})
	}
	eod := pts[:0]
	for _, pt := range pts {
		if len(eod) > 0 && eod[len(eod)-1].date == pt.date {
			eod[len(eod)-1].eq = pt.eq
		} else {
			eod = append(eod, pt)
		}
	}
	return eod
}

func stepRawReturn(prevEq, curEq int64, seenPositive bool) (float64, bool, bool) {
	if prevEq > 0 {
		if diff, err := fixed.CheckedSub(curEq, prevEq); err == nil {
			return float64(diff) / float64(prevEq), true, true
		}
		return (float64(curEq) - float64(prevEq)) / float64(prevEq), true, true
	}
	if prevEq == 0 && curEq == 0 && seenPositive {
		return 0.0, true, true
	}
	return 0, seenPositive || curEq > 0, false
}

func DailyExcessReturns(dates []timeline.Date, equityTicks []int64, idleRateBps fixed.Bps) ([]float64, float64) {
	if len(dates) != len(equityTicks) || len(dates) < 2 {
		return nil, 0
	}
	eod := collapseEODPoints(dates, equityTicks)
	if len(eod) < 2 {
		return nil, 0
	}
	rfAnnual := float64(idleRateBps.Int64()) / float64(fixed.BpsDenom)
	excess := make([]float64, 0, len(eod)-1)
	var totalCalendarDays int64
	seenPositive := eod[0].eq > 0
	for k := 1; k < len(eod); k++ {
		deltaDays := eod[k].date.DaysSince(eod[k-1].date)
		if deltaDays <= 0 {
			seenPositive = seenPositive || eod[k].eq > 0
			continue
		}
		rawRet, nextSeen, ok := stepRawReturn(eod[k-1].eq, eod[k].eq, seenPositive)
		seenPositive = nextSeen
		if !ok {
			continue
		}
		ex := rawRet - rfAnnual*(float64(deltaDays)/365.0)
		if !isFinite(ex) {
			return nil, 0
		}
		excess = append(excess, ex)
		totalCalendarDays += deltaDays
	}
	if len(excess) == 0 || totalCalendarDays <= 0 {
		return nil, 0
	}
	periodsPerYear := 365.25 * float64(len(excess)) / float64(totalCalendarDays)
	if !isFinite(periodsPerYear) || periodsPerYear <= 0 {
		return nil, 0
	}
	return excess, periodsPerYear
}

func drawdownAt(peak, v float64) (float64, error) {
	if v <= 0 {
		return 1.0, nil
	}
	dd := (peak - v) / peak
	if !isFinite(dd) {
		return 0, ErrInvalidInput
	}
	if dd > 1.0 {
		return 1.0, nil
	}
	return dd, nil
}

func MaxDrawdown(equity []float64) (float64, error) {
	if len(equity) == 0 {
		return 0, nil
	}
	if !allFinite(equity) {
		return 0, ErrInvalidInput
	}
	peak := 0.0
	maxDD := 0.0
	for _, v := range equity {
		if v > peak {
			peak = v
		}
		if peak <= 0 {
			if v < 0 {
				return 0, ErrInvalidInput
			}
			continue
		}
		dd, err := drawdownAt(peak, v)
		if err != nil {
			return 0, err
		}
		if dd > maxDD {
			maxDD = dd
		}
	}
	return maxDD, nil
}
