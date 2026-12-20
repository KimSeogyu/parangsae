package eval

import (
	"errors"
	"math"
	"sort"
)

const eulerGamma = 0.5772156649015328606

var ErrInsufficientData = errors.New("eval: insufficient observations")

func Mean(x []float64) float64 {
	if len(x) == 0 {
		return 0
	}
	s := 0.0
	for _, v := range x {
		s += v
	}
	return s / float64(len(x))
}

func SampleStd(x []float64) float64 {
	n := len(x)
	if n < 2 {
		return 0
	}
	m := Mean(x)
	ss := 0.0
	for _, v := range x {
		d := v - m
		ss += d * d
	}
	return math.Sqrt(ss / float64(n-1))
}

func AnnualizedSharpe(returns []float64, periodsPerYear float64) float64 {
	if len(returns) < 2 || periodsPerYear <= 0 {
		return 0
	}
	sd := SampleStd(returns)
	if sd <= 1e-18 {
		return 0
	}
	return (Mean(returns) / sd) * math.Sqrt(periodsPerYear)
}

func MaxDrawdown(equity []float64) float64 {
	if len(equity) == 0 {
		return 0
	}
	peak := equity[0]
	maxDD := 0.0
	for _, v := range equity {
		if v > peak {
			peak = v
		}
		if peak > 0 {
			dd := (peak - v) / peak
			if dd > maxDD {
				maxDD = dd
			}
		}
	}
	return maxDD
}

func HHI(weights []float64) float64 {
	sumPos := 0.0
	for _, w := range weights {
		if w > 0 {
			sumPos += w
		}
	}
	if sumPos <= 0 {
		return 0
	}
	h := 0.0
	for _, w := range weights {
		if w > 0 {
			p := w / sumPos
			h += p * p
		}
	}
	return h
}

func SkewKurt(x []float64) (float64, float64) {
	n := len(x)
	if n < 4 {
		return 0, 3.0
	}
	m := Mean(x)
	var m2, m3, m4 float64
	for _, v := range x {
		d := v - m
		d2 := d * d
		m2 += d2
		m3 += d2 * d
		m4 += d2 * d2
	}
	fn := float64(n)
	m2 /= fn
	m3 /= fn
	m4 /= fn
	if m2 <= 1e-24 {
		return 0, 3.0
	}
	return m3 / math.Pow(m2, 1.5), m4 / (m2 * m2)
}

func NormCDF(z float64) float64 {
	return 0.5 * math.Erfc(-z/math.Sqrt2)
}

func NormInvCDF(p float64) float64 {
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

func PSR(srBar, srBenchmark, skew, kurt float64, n int) float64 {
	if n <= 1 {
		return 0
	}
	denomSq := 1.0 - skew*srBar + ((kurt-1.0)/4.0)*srBar*srBar
	if denomSq <= 1e-18 {
		return 0
	}
	z := (srBar - srBenchmark) * math.Sqrt(float64(n-1)) / math.Sqrt(denomSq)
	return NormCDF(z)
}

func DSR(returns []float64, numTrials int, srVar float64) float64 {
	n := len(returns)
	if n < 4 || numTrials < 1 {
		return 0
	}
	sd := SampleStd(returns)
	if sd <= 1e-18 {
		return 0
	}
	srBar := Mean(returns) / sd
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

func BHFDR(pvals []float64) []float64 {
	m := len(pvals)
	if m == 0 {
		return nil
	}
	idx := make([]int, m)
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(i, j int) bool {
		return pvals[idx[i]] < pvals[idx[j]]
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
	return qvals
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
