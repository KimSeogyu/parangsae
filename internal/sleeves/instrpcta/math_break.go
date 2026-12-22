package instrpcta

import (
	"math"
	"sort"
)

type StructuralBreakSpec struct {
	MinW int
	MaxW int
	Phi  float64
}

func ComputeLogPriceStructuralBreak(prices []float64, idx int, spec StructuralBreakSpec) StructuralBreakStats {
	if idx < spec.MinW || idx >= len(prices) || prices[idx] <= 0 {
		return StructuralBreakStats{}
	}
	effMax := max(spec.MaxW, spec.MinW)
	if idx < effMax {
		effMax = idx
	}
	logP, ok := sliceLogPrices(prices, idx-effMax, effMax+1)
	if !ok {
		return StructuralBreakStats{}
	}
	sigma := logDiffRMS(logP, effMax)
	if sigma <= 1e-12 {
		return StructuralBreakStats{}
	}
	bestSMT, adfVals := scanBreakWindows(logP, breakScanParams{
		minW:   spec.MinW,
		effMax: effMax,
		sigma:  sigma,
		phi:    spec.Phi,
	})
	return summarizeBreakStats(bestSMT, adfVals)
}

func sliceLogPrices(prices []float64, start, winLen int) ([]float64, bool) {
	logP := make([]float64, winLen)
	for k := 0; k < winLen; k++ {
		p := prices[start+k]
		if p <= 0 {
			return nil, false
		}
		logP[k] = math.Log(p)
	}
	return logP, true
}

func logDiffRMS(logP []float64, effMax int) float64 {
	sumSq := 0.0
	for k := 1; k < len(logP); k++ {
		d := logP[k] - logP[k-1]
		sumSq += d * d
	}
	return math.Sqrt(sumSq / float64(effMax))
}

type breakScanParams struct {
	minW   int
	effMax int
	sigma  float64
	phi    float64
}

func scanBreakWindows(logP []float64, params breakScanParams) (float64, []float64) {
	winLen := len(logP)
	yNow := logP[winLen-1]
	bestSMT := math.Inf(-1)
	adfVals := make([]float64, 0, params.effMax-params.minW+1)
	for w := params.minW; w <= params.effMax; w++ {
		baseIdx := winLen - 1 - w
		smtVal := (yNow - logP[baseIdx]) / (params.sigma * math.Pow(float64(w), params.phi))
		if smtVal > bestSMT {
			bestSMT = smtVal
		}
		adf := computeADFTStat(logP[baseIdx:winLen])
		if !math.IsNaN(adf) && !math.IsInf(adf, 0) {
			adfVals = append(adfVals, adf)
		}
	}
	if math.IsInf(bestSMT, -1) {
		bestSMT = 0
	}
	return bestSMT, adfVals
}

func summarizeBreakStats(bestSMT float64, adfVals []float64) StructuralBreakStats {
	if len(adfVals) == 0 {
		return StructuralBreakStats{SMT: bestSMT}
	}
	sort.Float64s(adfVals)
	sadf := adfVals[len(adfVals)-1]
	qIdx := max(int(math.Floor(0.95*float64(len(adfVals)-1))), 0)
	qadf := adfVals[qIdx]
	tailSum := 0.0
	for i := qIdx; i < len(adfVals); i++ {
		tailSum += adfVals[i]
	}
	cadf := tailSum / float64(len(adfVals)-qIdx)
	return StructuralBreakStats{SMT: bestSMT, QADF: qadf, CADF: cadf, SADF: sadf}
}

func computeADFTStat(y []float64) float64 {
	n := len(y) - 1
	if n < 5 {
		return math.NaN()
	}
	mx, mz := 0.0, 0.0
	for k := 0; k < n; k++ {
		mx += y[k]
		mz += y[k+1] - y[k]
	}
	mx /= float64(n)
	mz /= float64(n)
	sxx, sxz := 0.0, 0.0
	for k := 0; k < n; k++ {
		dx := y[k] - mx
		dz := (y[k+1] - y[k]) - mz
		sxx += dx * dx
		sxz += dx * dz
	}
	if sxx <= 1e-18 {
		return 0
	}
	beta := sxz / sxx
	alpha := mz - beta*mx
	rss := 0.0
	for k := 0; k < n; k++ {
		errVal := (y[k+1] - y[k]) - (alpha + beta*y[k])
		rss += errVal * errVal
	}
	s2 := rss / float64(n-2)
	if s2 <= 1e-24 {
		return 0
	}
	se := math.Sqrt(s2 / sxx)
	if se <= 1e-18 {
		return 0
	}
	return beta / se
}

func ProjectBoxSimplex(raw []float64, lo, hi float64) []float64 {
	n := len(raw)
	if n == 0 {
		return nil
	}
	w := initSimplexWeights(raw)
	pinned := make([]bool, n)
	for iter := 0; iter < 2*n+2; iter++ {
		state := pinBoxBounds(w, pinned, lo, hi)
		if state.freeCount == 0 {
			break
		}
		rescaleFreeWeights(w, pinned, state)
		if !state.changed && allWithinBox(w, lo, hi) {
			break
		}
	}
	return w
}

func initSimplexWeights(raw []float64) []float64 {
	n := len(raw)
	w := make([]float64, n)
	sum := 0.0
	for i, v := range raw {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			v = 0
		}
		w[i] = v
		sum += v
	}
	if sum <= 1e-15 {
		eq := 1.0 / float64(n)
		for i := range w {
			w[i] = eq
		}
		return w
	}
	for i := range w {
		w[i] /= sum
	}
	return w
}

type boxPinState struct {
	changed   bool
	pinnedSum float64
	freeSum   float64
	freeCount int
}

func pinBoxBounds(w []float64, pinned []bool, lo, hi float64) boxPinState {
	var st boxPinState
	for i := range w {
		if pinned[i] {
			st.pinnedSum += w[i]
			continue
		}
		if w[i] < lo {
			w[i] = lo
			pinned[i] = true
			st.pinnedSum += lo
			st.changed = true
			continue
		}
		if w[i] > hi {
			w[i] = hi
			pinned[i] = true
			st.pinnedSum += hi
			st.changed = true
			continue
		}
		st.freeSum += w[i]
		st.freeCount++
	}
	return st
}

func rescaleFreeWeights(w []float64, pinned []bool, st boxPinState) {
	rem := 1.0 - st.pinnedSum
	if st.freeSum <= 1e-15 {
		fill := rem / float64(st.freeCount)
		for i := range w {
			if !pinned[i] {
				w[i] = fill
			}
		}
		return
	}
	scale := rem / st.freeSum
	for i := range w {
		if !pinned[i] {
			w[i] *= scale
		}
	}
}

func allWithinBox(w []float64, lo, hi float64) bool {
	for _, v := range w {
		if v < lo-1e-12 || v > hi+1e-12 {
			return false
		}
	}
	return true
}
