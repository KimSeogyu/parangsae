package eval

import (
	"math"
	"sort"
)

const eulerGamma = 0.5772156649015328606

type PSRInput struct {
	SRBar       float64
	SRBenchmark float64
	Skew        float64
	Kurt        float64
	N           int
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

func PSR(in PSRInput) float64 {
	srBar, srBenchmark, skew, kurt, n := in.SRBar, in.SRBenchmark, in.Skew, in.Kurt, in.N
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
		if !isFinite(scaledVar) || scaledVar <= 0 {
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
		return PSR(PSRInput{SRBar: srBar, Skew: skew, Kurt: kurt, N: n})
	}
	if srVar <= 0 {
		srVar = 1.0 / float64(n)
	}
	fn := float64(numTrials)
	eMax := math.Sqrt(srVar) * ((1.0-eulerGamma)*NormInvCDF(1.0-1.0/fn) + eulerGamma*NormInvCDF(1.0-1.0/(fn*math.E)))
	return PSR(PSRInput{SRBar: srBar, SRBenchmark: eMax, Skew: skew, Kurt: kurt, N: n})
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

const minEmpiricalSRSamples = 5

func EmpiricalSRVariance(annualSRs []float64) (float64, int) {
	n := len(annualSRs)
	if n == 0 || !allFinite(annualSRs) {
		return 0, 0
	}
	if n < minEmpiricalSRSamples {
		return 0, n
	}
	m := Mean(annualSRs)
	maxDev, ok := maxAbsDev(annualSRs, m)
	if !ok {
		return 0, n
	}
	ss := 0.0
	for _, v := range annualSRs {
		u := (v - m) / maxDev
		ss += u * u
	}
	sd := maxDev * math.Sqrt(ss/float64(n-1))
	if !isFinite(sd) || sd <= dispersionTol(annualSRs) {
		return 0, n
	}
	variance := (maxDev * (ss / float64(n-1))) * maxDev
	if !isFinite(variance) || variance < 0 {
		return 0, n
	}
	return variance, n
}
