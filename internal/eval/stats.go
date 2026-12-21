package eval

import (
	"errors"
	"math"
	"sort"

	"parangsae/internal/fixed"
	"parangsae/internal/timeline"
)

const (
	eulerGamma = 0.5772156649015328606
	float64Eps = 0x1p-52
)

var (
	ErrInsufficientData = errors.New("eval: insufficient observations")
	ErrInvalidInput     = errors.New("eval: non-finite or out-of-range value")
	ErrLengthMismatch   = errors.New("eval: slice length mismatch")
)

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func allFinite(x []float64) bool {
	for _, v := range x {
		if !isFinite(v) {
			return false
		}
	}
	return true
}

func dispersionTol(x []float64) float64 {
	scale := 1.0
	for _, v := range x {
		a := math.Abs(v)
		if a > scale {
			scale = a
		}
	}
	tol := 64.0 * float64Eps * scale
	if !isFinite(tol) {
		return math.MaxFloat64
	}
	if tol < 1e-12 {
		return 1e-12
	}
	return tol
}

func Mean(x []float64) float64 {
	n := len(x)
	if n == 0 || !allFinite(x) {
		return 0
	}
	fn := float64(n)
	s := 0.0
	for _, v := range x {
		s += v
	}
	m0 := s / fn
	if !isFinite(m0) {
		m0 = 0
		for _, v := range x {
			m0 += v / fn
		}
	}
	corr := 0.0
	for _, v := range x {
		corr += v - m0
	}
	c := corr / fn
	if !isFinite(c) {
		c = 0
	}
	m := m0 + c
	if !isFinite(m) {
		return 0
	}
	return m
}

func SampleStd(x []float64) float64 {
	n := len(x)
	if n < 2 || !allFinite(x) {
		return 0
	}
	m := Mean(x)
	maxDev := 0.0
	for _, v := range x {
		d := math.Abs(v - m)
		if !isFinite(d) {
			return 0
		}
		if d > maxDev {
			maxDev = d
		}
	}
	if maxDev == 0 {
		return 0
	}
	ss := 0.0
	for _, v := range x {
		u := (v - m) / maxDev
		ss += u * u
	}
	sd := maxDev * math.Sqrt(ss/float64(n-1))
	if !isFinite(sd) || sd <= dispersionTol(x) {
		return 0
	}
	return sd
}

func AnnualizedSharpe(returns []float64, periodsPerYear float64) float64 {
	if len(returns) < 2 || !isFinite(periodsPerYear) || periodsPerYear <= 0 || !allFinite(returns) {
		return 0
	}
	sd := SampleStd(returns)
	if sd <= dispersionTol(returns) {
		return 0
	}
	sr := (Mean(returns) / sd) * math.Sqrt(periodsPerYear)
	if !isFinite(sr) {
		return 0
	}
	return sr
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

func DailyExcessReturns(dates []timeline.Date, equityTicks []int64, idleRateBps fixed.Bps) ([]float64, float64) {
	if len(dates) != len(equityTicks) || len(dates) < 2 {
		return nil, 0
	}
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
		return nil, 0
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
	if len(eod) < 2 {
		return nil, 0
	}
	rfAnnual := float64(idleRateBps.Int64()) / float64(fixed.BpsDenom)
	excess := make([]float64, 0, len(eod)-1)
	var totalCalendarDays int64
	seenPositive := eod[0].eq > 0
	for k := 1; k < len(eod); k++ {
		prevEq := eod[k-1].eq
		curEq := eod[k].eq
		deltaDays := eod[k].date.DaysSince(eod[k-1].date)
		if deltaDays <= 0 {
			if curEq > 0 {
				seenPositive = true
			}
			continue
		}
		var rawRet float64
		if prevEq > 0 {
			seenPositive = true
			if diff, err := fixed.CheckedSub(curEq, prevEq); err == nil {
				rawRet = float64(diff) / float64(prevEq)
			} else {
				rawRet = (float64(curEq) - float64(prevEq)) / float64(prevEq)
			}
		} else if prevEq == 0 && curEq == 0 && seenPositive {
			rawRet = 0.0
		} else {
			if curEq > 0 {
				seenPositive = true
			}
			continue
		}
		rf := rfAnnual * (float64(deltaDays) / 365.0)
		ex := rawRet - rf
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
		var dd float64
		if v <= 0 {
			dd = 1.0
		} else {
			dd = (peak - v) / peak
			if !isFinite(dd) {
				return 0, ErrInvalidInput
			}
			if dd > 1.0 {
				dd = 1.0
			}
		}
		if dd > maxDD {
			maxDD = dd
		}
	}
	return maxDD, nil
}

func HHI(weights []float64) float64 {
	if !allFinite(weights) {
		return 0
	}
	maxPos := 0.0
	for _, w := range weights {
		if w > maxPos {
			maxPos = w
		}
	}
	if maxPos <= 0 {
		return 0
	}
	sumU := 0.0
	sumU2 := 0.0
	for _, w := range weights {
		if w > 0 {
			u := w / maxPos
			sumU += u
			sumU2 += u * u
		}
	}
	if !isFinite(sumU) || !isFinite(sumU2) || sumU <= 0 {
		return 0
	}
	h := sumU2 / (sumU * sumU)
	if !isFinite(h) {
		return 0
	}
	return h
}

func SkewKurt(x []float64) (float64, float64) {
	n := len(x)
	if n < 4 || !allFinite(x) {
		return 0, 3.0
	}
	m := Mean(x)
	maxDev := 0.0
	for _, v := range x {
		d := math.Abs(v - m)
		if !isFinite(d) {
			return 0, 3.0
		}
		if d > maxDev {
			maxDev = d
		}
	}
	if maxDev == 0 {
		return 0, 3.0
	}
	var m2, m3, m4 float64
	for _, v := range x {
		u := (v - m) / maxDev
		u2 := u * u
		m2 += u2
		m3 += u2 * u
		m4 += u2 * u2
	}
	fn := float64(n)
	m2 /= fn
	m3 /= fn
	m4 /= fn
	tol := dispersionTol(x)
	popStd := maxDev * math.Sqrt(m2)
	if !isFinite(m2) || !isFinite(m3) || !isFinite(m4) || m2 <= 0 || !isFinite(popStd) || popStd <= tol {
		return 0, 3.0
	}
	skew := m3 / (m2 * math.Sqrt(m2))
	kurt := m4 / (m2 * m2)
	if !isFinite(skew) || !isFinite(kurt) {
		return 0, 3.0
	}
	return skew, kurt
}

func NormCDF(z float64) float64 {
	if math.IsNaN(z) {
		return 0
	}
	return 0.5 * math.Erfc(-z/math.Sqrt2)
}

func NormInvCDF(p float64) float64 {
	if math.IsNaN(p) {
		return 0
	}
	if p <= 0 {
		return -8.0
	}
	if p >= 1 {
		return 8.0
	}
	a := [6]float64{-39.69683028665376, 220.9460984245205, -275.9285104469687, 138.3577518672690, -30.66479806614716, 2.506628277459239}
	b := [5]float64{-54.47609879822406, 161.5858368580409, -155.6989798598866, 66.80131188771972, -13.28068155288572}
	c := [6]float64{-0.007784894002430293, -0.3223964580411365, -2.400758277161838, -2.549732539343734, 4.374664141464968, 2.938163982698783}
	d := [4]float64{0.007784695709041462, 0.3224671290700398, 2.445134137142996, 3.754408661907416}
	pLow := 0.02425
	pHigh := 1.0 - pLow
	if p < pLow {
		q := math.Sqrt(-2.0 * math.Log(p))
		return (((((c[0]*q+c[1])*q+c[2])*q+c[3])*q+c[4])*q + c[5]) / ((((d[0]*q+d[1])*q+d[2])*q+d[3])*q + 1.0)
	}
	if p <= pHigh {
		q := p - 0.5
		r := q * q
		return (((((a[0]*r+a[1])*r+a[2])*r+a[3])*r+a[4])*r + a[5]) * q / (((((b[0]*r+b[1])*r+b[2])*r+b[3])*r+b[4])*r + 1.0)
	}
	q := math.Sqrt(-2.0 * math.Log(1.0-p))
	return -(((((c[0]*q+c[1])*q+c[2])*q+c[3])*q+c[4])*q + c[5]) / ((((d[0]*q+d[1])*q+d[2])*q+d[3])*q + 1.0)
}

func psrBoundary(srBar, srBenchmark float64) float64 {
	if srBar > srBenchmark {
		return 1.0
	}
	if srBar == srBenchmark {
		return 0.5
	}
	return 0.0
}

func PSR(srBar, srBenchmark, skew, kurt float64, n int) float64 {
	if n <= 1 || !isFinite(srBar) || !isFinite(srBenchmark) || !isFinite(skew) || !isFinite(kurt) {
		return 0
	}
	if kurt < skew*skew+1.0-1e-9 {
		return 0
	}
	denomSq := 1.0 - skew*srBar + ((kurt-1.0)/4.0)*srBar*srBar
	var z float64
	if isFinite(denomSq) {
		if denomSq <= 1e-18 {
			return psrBoundary(srBar, srBenchmark)
		}
		z = (srBar - srBenchmark) * math.Sqrt(float64(n-1)) / math.Sqrt(denomSq)
	} else {
		s := math.Abs(srBar)
		inv := 1.0 / srBar
		scaledVar := inv*inv - skew*inv + (kurt-1.0)/4.0
		if !isFinite(scaledVar) || scaledVar <= 1e-18 {
			return psrBoundary(srBar, srBenchmark)
		}
		z = ((srBar/s - srBenchmark/s) / math.Sqrt(scaledVar)) * math.Sqrt(float64(n-1))
	}
	if !isFinite(z) {
		return psrBoundary(srBar, srBenchmark)
	}
	return NormCDF(z)
}

func DSR(returns []float64, numTrials int, srVar float64) float64 {
	n := len(returns)
	if n < 4 || numTrials < 1 || !isFinite(srVar) || !allFinite(returns) {
		return 0
	}
	sd := SampleStd(returns)
	if sd <= dispersionTol(returns) {
		return 0
	}
	srBar := Mean(returns) / sd
	if !isFinite(srBar) {
		return 0
	}
	skew, kurt := SkewKurt(returns)
	if numTrials == 1 {
		return PSR(srBar, 0, skew, kurt, n)
	}
	if srVar <= 0 {
		srVar = 1.0 / float64(n)
	}
	fn := float64(numTrials)
	eMax := math.Sqrt(srVar) * ((1.0-eulerGamma)*NormInvCDF(1.0-1.0/fn) + eulerGamma*NormInvCDF(1.0-1.0/(fn*math.E)))
	return PSR(srBar, eMax, skew, kurt, n)
}

func BHFDR(pvals []float64) ([]float64, error) {
	m := len(pvals)
	if m == 0 {
		return nil, nil
	}
	for _, p := range pvals {
		if !isFinite(p) || p < 0 || p > 1 {
			return nil, ErrInvalidInput
		}
	}
	idx := make([]int, m)
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(i, j int) bool {
		pi, pj := pvals[idx[i]], pvals[idx[j]]
		if pi == pj {
			return idx[i] < idx[j]
		}
		return pi < pj
	})
	qvals := make([]float64, m)
	minSoFar := 1.0
	for k := m - 1; k >= 0; k-- {
		rank := float64(k + 1)
		val := pvals[idx[k]] * float64(m) / rank
		if val < minSoFar {
			minSoFar = val
		}
		if minSoFar > 1.0 {
			minSoFar = 1.0
		}
		qvals[idx[k]] = minSoFar
	}
	return qvals, nil
}

type AppendixStats struct {
	TotalTrades   int     `json:"total_trades"`
	WinningTrades int     `json:"winning_trades"`
	WinRate       float64 `json:"win_rate"`
	AnnualSharpe  float64 `json:"annual_sharpe"`
	MaxDrawdown   float64 `json:"max_drawdown"`
	DSR           float64 `json:"dsr"`
	PnLHHI        float64 `json:"pnl_hhi"`
	RejectedCount int     `json:"rejected_count"`
}
