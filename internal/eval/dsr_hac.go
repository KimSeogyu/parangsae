package eval

import (
	"fmt"
	"math"
)

const minDSRVarianceFloor = 1e-12

type DSRResult struct {
	Sharpe       float64
	AnnualSharpe float64
	HACFactor    float64
	DSR          float64
}

func validateDSRInputs(ret ReturnsSeries, trialsM int, annualSRVar float64, sampleCountN int) (int, error) {
	if !allFinite(ret.ExcessValues) {
		return 0, ErrInvalidInput
	}
	if !isFinite(ret.PeriodsPerYear) || ret.PeriodsPerYear <= 0 {
		return 0, fmt.Errorf("%w: invalid periods per year %v", ErrInvalidInput, ret.PeriodsPerYear)
	}
	t := len(ret.ExcessValues)
	if ret.EffectivePeriods < 0 || (ret.EffectivePeriods > 0 && ret.EffectivePeriods != t) {
		return 0, ErrLengthMismatch
	}
	if t < 2 {
		return 0, ErrInsufficientData
	}
	if trialsM < 1 {
		return 0, fmt.Errorf("%w: trialsM=%d < 1", ErrInvalidInput, trialsM)
	}
	if !isFinite(annualSRVar) || annualSRVar < 0 || sampleCountN < 0 {
		return 0, ErrInvalidInput
	}
	return t, nil
}

func lagAutocorr(u []float64, denom float64, lag int) float64 {
	num := 0.0
	for t := lag; t < len(u); t++ {
		num += u[t] * u[t-lag]
	}
	rho := num / denom
	if !isFinite(rho) {
		return 0
	}
	return rho
}

func loHACFactor(r []float64) float64 {
	t := len(r)
	if t < 4 {
		return 1.0
	}
	q := int(math.Floor(4.0 * math.Pow(float64(t)/100.0, 2.0/9.0)))
	if q <= 0 {
		return 1.0
	}
	if q >= t {
		q = t - 1
	}
	m := Mean(r)
	maxDev, ok := maxAbsDev(r, m)
	if !ok {
		return 1.0
	}
	u := make([]float64, t)
	denom := 0.0
	for i, v := range r {
		ui := (v - m) / maxDev
		u[i] = ui
		denom += ui * ui
	}
	if denom <= 0 || !isFinite(denom) {
		return 1.0
	}
	sumWeighted := 0.0
	for k := 1; k <= q; k++ {
		weight := 1.0 - float64(k)/float64(q+1)
		sumWeighted += weight * lagAutocorr(u, denom, k)
	}
	c := 1.0 + 2.0*sumWeighted
	if !isFinite(c) || c < 1.0 {
		return 1.0
	}
	return c
}

func dsrThreshold(trialsM int, srVarEval float64) float64 {
	if trialsM <= 1 || srVarEval <= 0 {
		return 0
	}
	fm := float64(trialsM)
	sr0 := math.Sqrt(srVarEval) * ((1.0-eulerGamma)*NormInvCDF(1.0-1.0/fm) + eulerGamma*NormInvCDF(1.0-1.0/(fm*math.E)))
	if !isFinite(sr0) {
		return 0
	}
	return sr0
}

func dsrVarTerm(srEval, skew, kurt float64) (float64, bool) {
	v := 1.0 - skew*srEval + ((kurt-1.0)/4.0)*srEval*srEval
	if !isFinite(v) {
		return 0, false
	}
	if v < minDSRVarianceFloor {
		return minDSRVarianceFloor, true
	}
	return v, true
}

func ComputeHACDSR(ret ReturnsSeries, trialsM int, annualSRVar float64, sampleCountN int) (DSRResult, error) {
	t, err := validateDSRInputs(ret, trialsM, annualSRVar, sampleCountN)
	if err != nil {
		return DSRResult{}, err
	}
	r := ret.ExcessValues
	sd := SampleStd(r)
	if sd <= dispersionTol(r) {
		return DSRResult{HACFactor: 1.0}, nil
	}
	srEval := Mean(r) / sd
	annualSharpe := srEval * math.Sqrt(ret.PeriodsPerYear)
	if !isFinite(srEval) || !isFinite(annualSharpe) {
		return DSRResult{HACFactor: 1.0}, nil
	}
	hac := loHACFactor(r)
	srVarEval := hac / float64(t)
	if sampleCountN >= minEmpiricalSRSamples && annualSRVar > 0 {
		if empEval := annualSRVar / ret.PeriodsPerYear; empEval > srVarEval {
			srVarEval = empEval
		}
	}
	sr0 := dsrThreshold(trialsM, srVarEval)
	skew, kurt := SkewKurt(r)
	dsr := psrBoundary(srEval, sr0)
	if varTerm, ok := dsrVarTerm(srEval, skew, kurt); ok {
		z := (srEval - sr0) * math.Sqrt(float64(t-1)) / math.Sqrt(hac*varTerm)
		if isFinite(z) {
			dsr = NormCDF(z)
		}
	}
	return DSRResult{
		Sharpe:       srEval,
		AnnualSharpe: annualSharpe,
		HACFactor:    hac,
		DSR:          dsr,
	}, nil
}
