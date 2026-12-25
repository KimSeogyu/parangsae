package eval

import (
	"fmt"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	microsPerHour   int64   = 3_600_000_000
	daysPerYear24x7 float64 = 365.0
	hoursPerYear    float64 = 8760.0
)

type ReturnsSeries struct {
	RawValues        []float64
	ExcessValues     []float64
	PeriodsPerYear   float64
	EffectivePeriods int
}

type curveBucket struct {
	key         int64
	date        timeline.Date
	equity      fixed.Int128
	rfBenchmark fixed.Int128
}

func ReturnsFromCurve(curve []timeline.EquityPoint, interval spec.ReturnInterval, cal spec.Calendar) (ReturnsSeries, error) {
	if err := validateCurveRequest(curve, interval, cal); err != nil {
		return ReturnsSeries{}, err
	}
	buckets, err := foldCurveBuckets(curve, interval, cal)
	if err != nil {
		return ReturnsSeries{}, err
	}
	if len(buckets) < 2 {
		return ReturnsSeries{}, ErrInsufficientData
	}
	return buildReturnsFromBuckets(buckets, interval, cal)
}

func validateCurveRequest(curve []timeline.EquityPoint, interval spec.ReturnInterval, cal spec.Calendar) error {
	if cal == nil {
		return fmt.Errorf("%w: nil calendar", ErrInvalidInput)
	}
	if interval != spec.ReturnInterval1D && interval != spec.ReturnInterval1H {
		return fmt.Errorf("%w: unsupported interval %q", ErrInvalidInput, interval)
	}
	if !cal.Is24x7() && interval == spec.ReturnInterval1H {
		return fmt.Errorf("%w: 1h interval unsupported for %s calendar", ErrInvalidInput, cal.Name())
	}
	if len(curve) < 2 {
		return ErrInsufficientData
	}
	for _, pt := range curve {
		if pt.AvailUs <= 0 || pt.Equity.Sign() <= 0 || pt.RFBenchmark.Sign() < 0 {
			return ErrInvalidInput
		}
	}
	return nil
}

func sortCurveIfNeeded(curve []timeline.EquityPoint) []timeline.EquityPoint {
	for i := 1; i < len(curve); i++ {
		if curve[i].AvailUs < curve[i-1].AvailUs {
			sorted := make([]timeline.EquityPoint, len(curve))
			copy(sorted, curve)
			sort.SliceStable(sorted, func(a, b int) bool { return sorted[a].AvailUs < sorted[b].AvailUs })
			return sorted
		}
	}
	return curve
}

func bucketKeyForPoint(pt timeline.EquityPoint, interval spec.ReturnInterval, cal spec.Calendar) (int64, timeline.Date, error) {
	if interval == spec.ReturnInterval1H {
		return pt.AvailUs / microsPerHour, timeline.Date{}, nil
	}
	d := cal.TradingDateAt(pt.AvailUs)
	if d.IsZero() {
		return 0, timeline.Date{}, ErrInvalidInput
	}
	return int64(d.Year())*10000 + int64(d.Month())*100 + int64(d.Day()), d, nil
}

func foldCurveBuckets(curve []timeline.EquityPoint, interval spec.ReturnInterval, cal spec.Calendar) ([]curveBucket, error) {
	pts := sortCurveIfNeeded(curve)
	buckets := make([]curveBucket, 0, len(pts))
	for _, pt := range pts {
		key, d, err := bucketKeyForPoint(pt, interval, cal)
		if err != nil {
			return nil, err
		}
		b := curveBucket{key: key, date: d, equity: pt.Equity, rfBenchmark: pt.RFBenchmark}
		if n := len(buckets); n > 0 && buckets[n-1].key == key {
			buckets[n-1] = b
			continue
		}
		buckets = append(buckets, b)
	}
	return buckets, nil
}

func buildReturnsFromBuckets(buckets []curveBucket, interval spec.ReturnInterval, cal spec.Calendar) (ReturnsSeries, error) {
	raw := make([]float64, 0, len(buckets)-1)
	excess := make([]float64, 0, len(buckets)-1)
	var totalCalendarDays int64
	for k := 1; k < len(buckets); k++ {
		if !cal.Is24x7() {
			deltaDays := buckets[k].date.DaysSince(buckets[k-1].date)
			if deltaDays <= 0 {
				continue
			}
			totalCalendarDays += deltaDays
		}
		rawRet, err := ratioReturn(buckets[k-1].equity, buckets[k].equity)
		if err != nil {
			return ReturnsSeries{}, err
		}
		rfRet, err := rfRatioReturn(buckets[k-1].rfBenchmark, buckets[k].rfBenchmark)
		if err != nil {
			return ReturnsSeries{}, err
		}
		exRet := rawRet - rfRet
		if !isFinite(exRet) {
			return ReturnsSeries{}, ErrInvalidInput
		}
		raw = append(raw, rawRet)
		excess = append(excess, exRet)
	}
	if len(excess) == 0 {
		return ReturnsSeries{}, ErrInsufficientData
	}
	ppy, err := periodsPerYearFor(cal, interval, len(excess), totalCalendarDays)
	if err != nil {
		return ReturnsSeries{}, err
	}
	return ReturnsSeries{RawValues: raw, ExcessValues: excess, PeriodsPerYear: ppy, EffectivePeriods: len(excess)}, nil
}

func periodsPerYearFor(cal spec.Calendar, interval spec.ReturnInterval, n int, totalCalendarDays int64) (float64, error) {
	if cal.Is24x7() {
		if interval == spec.ReturnInterval1H {
			return hoursPerYear, nil
		}
		return daysPerYear24x7, nil
	}
	if n == 0 || totalCalendarDays <= 0 {
		return 0, ErrInsufficientData
	}
	ppy := 365.25 * float64(n) / float64(totalCalendarDays)
	if !isFinite(ppy) || ppy <= 0 {
		return 0, ErrInvalidInput
	}
	return ppy, nil
}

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
		sort.SliceStable(pts, func(i, j int) bool { return pts[i].date.Before(pts[j].date) })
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
		if diff, err := fixed.CheckedSubInt64(curEq, prevEq); err == nil {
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
