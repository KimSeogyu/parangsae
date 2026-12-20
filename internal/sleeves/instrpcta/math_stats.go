package instrpcta

import (
	"errors"
	"math"
	"math/rand"
	"sort"
)

func LedoitWolfCovariance(rows [][]float64) ([][]float64, float64) {
	tCount := len(rows)
	if tCount == 0 {
		return nil, 1.0
	}
	n := len(rows[0])
	if n == 0 {
		return nil, 1.0
	}

	means := make([]float64, n)
	for _, r := range rows {
		for j := 0; j < n; j++ {
			means[j] += r[j]
		}
	}
	invT := 1.0 / float64(tCount)
	for j := 0; j < n; j++ {
		means[j] *= invT
	}

	centered := make([][]float64, tCount)
	sample := make([][]float64, n)
	for i := 0; i < n; i++ {
		sample[i] = make([]float64, n)
	}
	for k := 0; k < tCount; k++ {
		c := make([]float64, n)
		for j := 0; j < n; j++ {
			c[j] = rows[k][j] - means[j]
		}
		centered[k] = c
		for i := 0; i < n; i++ {
			ci := c[i]
			for j := 0; j < n; j++ {
				sample[i][j] += ci * c[j]
			}
		}
	}
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			sample[i][j] *= invT
		}
	}

	trace := 0.0
	for i := 0; i < n; i++ {
		trace += sample[i][i]
	}
	mu := trace / float64(n)

	d2 := 0.0
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			target := 0.0
			if i == j {
				target = mu
			}
			diff := sample[i][j] - target
			d2 += diff * diff
		}
	}

	bBar2 := 0.0
	for k := 0; k < tCount; k++ {
		c := centered[k]
		normSq := 0.0
		for i := 0; i < n; i++ {
			ci := c[i]
			for j := 0; j < n; j++ {
				diff := ci*c[j] - sample[i][j]
				normSq += diff * diff
			}
		}
		bBar2 += normSq
	}
	bBar2 /= float64(tCount) * float64(tCount)

	delta := 1.0
	if d2 > 1e-18 {
		b2 := math.Min(bBar2, d2)
		delta = b2 / d2
		if delta < 0.0 {
			delta = 0.0
		}
		if delta > 1.0 {
			delta = 1.0
		}
	}

	shrunk := make([][]float64, n)
	for i := 0; i < n; i++ {
		shrunk[i] = make([]float64, n)
		for j := 0; j < n; j++ {
			target := 0.0
			if i == j {
				target = mu
			}
			shrunk[i][j] = (1.0-delta)*sample[i][j] + delta*target
		}
		if shrunk[i][i] < 1e-10 {
			shrunk[i][i] = 1e-10
		}
	}
	return shrunk, delta
}

func EWMACovariance(rows [][]float64, span int) [][]float64 {
	tCount := len(rows)
	if tCount == 0 {
		return nil
	}
	n := len(rows[0])
	cov := make([][]float64, n)
	for i := 0; i < n; i++ {
		cov[i] = make([]float64, n)
	}
	if n == 0 {
		return cov
	}
	if span < 2 {
		span = 2
	}
	alpha := 2.0 / float64(span+1)
	decay := 1.0 - alpha

	wSum := 0.0
	mean := make([]float64, n)
	w := 1.0
	for k := tCount - 1; k >= 0; k-- {
		for j := 0; j < n; j++ {
			mean[j] += w * rows[k][j]
		}
		wSum += w
		w *= decay
	}
	if wSum > 0 {
		for j := 0; j < n; j++ {
			mean[j] /= wSum
		}
	}

	w = 1.0
	for k := tCount - 1; k >= 0; k-- {
		for i := 0; i < n; i++ {
			di := rows[k][i] - mean[i]
			for j := i; j < n; j++ {
				dj := rows[k][j] - mean[j]
				cov[i][j] += w * di * dj
			}
		}
		w *= decay
	}
	if wSum > 0 {
		for i := 0; i < n; i++ {
			for j := i; j < n; j++ {
				v := cov[i][j] / wSum
				cov[i][j] = v
				cov[j][i] = v
			}
		}
	}
	for i := 0; i < n; i++ {
		if cov[i][i] < 1e-10 {
			cov[i][i] = 1e-10
		}
	}
	return cov
}

func SolveERC(cov [][]float64, budgets []float64) (ERCSolution, error) {
	n := len(cov)
	if n == 0 || len(budgets) != n {
		return ERCSolution{}, errors.New("invalid covariance or budget dimensions")
	}

	bSum := 0.0
	b := make([]float64, n)
	for i := 0; i < n; i++ {
		if budgets[i] <= 0 {
			return ERCSolution{}, errors.New("erc budgets must be strictly positive")
		}
		if len(cov[i]) != n || cov[i][i] <= 0 {
			return ERCSolution{}, errors.New("covariance matrix must have positive diagonal")
		}
		b[i] = budgets[i]
		bSum += b[i]
	}
	for i := 0; i < n; i++ {
		b[i] /= bSum
	}

	y := make([]float64, n)
	for i := 0; i < n; i++ {
		y[i] = math.Sqrt(b[i] / cov[i][i])
	}

	const maxIter = 5000
	const tol = 1e-12
	iters := 0
	var rc []float64
	var maxErr float64
	var portVar float64

	for iter := 1; iter <= maxIter; iter++ {
		iters = iter
		for i := 0; i < n; i++ {
			s := 0.0
			for j := 0; j < n; j++ {
				if j != i {
					s += cov[i][j] * y[j]
				}
			}
			cii := cov[i][i]
			disc := s*s + 4.0*cii*b[i]
			y[i] = (-s + math.Sqrt(disc)) / (2.0 * cii)
			if y[i] < 1e-15 {
				y[i] = 1e-15
			}
		}

		ySum := 0.0
		for i := 0; i < n; i++ {
			ySum += y[i]
		}
		x := make([]float64, n)
		for i := 0; i < n; i++ {
			x[i] = y[i] / ySum
		}

		sigmaX := make([]float64, n)
		portVar = 0.0
		for i := 0; i < n; i++ {
			v := 0.0
			for j := 0; j < n; j++ {
				v += cov[i][j] * x[j]
			}
			sigmaX[i] = v
			portVar += x[i] * v
		}

		rc = make([]float64, n)
		maxErr = 0.0
		for i := 0; i < n; i++ {
			if portVar > 0 {
				rc[i] = (x[i] * sigmaX[i]) / portVar
			}
			errVal := math.Abs(rc[i] - b[i])
			if errVal > maxErr {
				maxErr = errVal
			}
		}
		if maxErr <= tol {
			return ERCSolution{
				Weights:           x,
				RiskContributions: rc,
				TargetBudgets:     b,
				MaxRCErr:          maxErr,
				PortfolioVol:      math.Sqrt(math.Max(portVar, 0)) * math.Sqrt(252.0),
				Iterations:        iters,
			}, nil
		}
	}

	return ERCSolution{}, errors.New("erc solver did not converge within max iterations")
}

func ComputeLogPriceStructuralBreak(prices []float64, idx, minW, maxW int, phi float64) StructuralBreakStats {
	if idx < minW || idx >= len(prices) || prices[idx] <= 0 {
		return StructuralBreakStats{}
	}
	if maxW < minW {
		maxW = minW
	}
	effMax := maxW
	if idx < effMax {
		effMax = idx
	}

	start := idx - effMax
	winLen := effMax + 1
	logP := make([]float64, winLen)
	for k := 0; k < winLen; k++ {
		p := prices[start+k]
		if p <= 0 {
			return StructuralBreakStats{}
		}
		logP[k] = math.Log(p)
	}

	sumSq := 0.0
	for k := 1; k < winLen; k++ {
		d := logP[k] - logP[k-1]
		sumSq += d * d
	}
	sigma := math.Sqrt(sumSq / float64(effMax))
	if sigma <= 1e-12 {
		return StructuralBreakStats{}
	}

	yNow := logP[winLen-1]
	bestSMT := math.Inf(-1)
	adfVals := make([]float64, 0, effMax-minW+1)

	for w := minW; w <= effMax; w++ {
		baseIdx := winLen - 1 - w
		smtVal := (yNow - logP[baseIdx]) / (sigma * math.Pow(float64(w), phi))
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
	if len(adfVals) == 0 {
		return StructuralBreakStats{SMT: bestSMT}
	}

	sort.Float64s(adfVals)
	sadf := adfVals[len(adfVals)-1]
	qIdx := int(math.Floor(0.95 * float64(len(adfVals)-1)))
	if qIdx < 0 {
		qIdx = 0
	}
	qadf := adfVals[qIdx]
	tailSum := 0.0
	tailCnt := 0
	for i := qIdx; i < len(adfVals); i++ {
		tailSum += adfVals[i]
		tailCnt++
	}
	cadf := qadf
	if tailCnt > 0 {
		cadf = tailSum / float64(tailCnt)
	}

	return StructuralBreakStats{
		SMT:  bestSMT,
		QADF: qadf,
		CADF: cadf,
		SADF: sadf,
	}
}

func computeADFTStat(y []float64) float64 {
	n := len(y) - 1
	if n < 5 {
		return math.NaN()
	}
	mx := 0.0
	mz := 0.0
	for k := 0; k < n; k++ {
		mx += y[k]
		mz += y[k+1] - y[k]
	}
	mx /= float64(n)
	mz /= float64(n)

	sxx := 0.0
	sxz := 0.0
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
		pred := alpha + beta*y[k]
		errVal := (y[k+1] - y[k]) - pred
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
		for i := 0; i < n; i++ {
			w[i] = 1.0 / float64(n)
		}
	} else {
		for i := 0; i < n; i++ {
			w[i] /= sum
		}
	}

	pinned := make([]bool, n)
	for iter := 0; iter < 2*n+2; iter++ {
		changed := false
		pinnedSum := 0.0
		freeSum := 0.0
		freeCount := 0
		for i := 0; i < n; i++ {
			if pinned[i] {
				pinnedSum += w[i]
				continue
			}
			if w[i] < lo {
				w[i] = lo
				pinned[i] = true
				pinnedSum += lo
				changed = true
			} else if w[i] > hi {
				w[i] = hi
				pinned[i] = true
				pinnedSum += hi
				changed = true
			} else {
				freeSum += w[i]
				freeCount++
			}
		}
		rem := 1.0 - pinnedSum
		if freeCount == 0 {
			break
		}
		if freeSum <= 1e-15 {
			for i := 0; i < n; i++ {
				if !pinned[i] {
					w[i] = rem / float64(freeCount)
				}
			}
		} else {
			scale := rem / freeSum
			for i := 0; i < n; i++ {
				if !pinned[i] {
					w[i] *= scale
				}
			}
		}
		if !changed {
			inBounds := true
			for i := 0; i < n; i++ {
				if w[i] < lo-1e-12 || w[i] > hi+1e-12 {
					inBounds = false
					break
				}
			}
			if inBounds {
				break
			}
		}
	}

	return w
}

func NeweyWestTStat(excessRet []float64) float64 {
	n := len(excessRet)
	if n < 5 {
		return 0
	}
	mean := 0.0
	for _, v := range excessRet {
		mean += v
	}
	mean /= float64(n)

	gamma0 := 0.0
	for _, v := range excessRet {
		d := v - mean
		gamma0 += d * d
	}
	gamma0 /= float64(n)

	lag := int(math.Floor(4.0 * math.Pow(float64(n)/100.0, 2.0/9.0)))
	if lag < 1 {
		lag = 1
	}
	if lag >= n-1 {
		lag = n - 2
	}

	lrVar := gamma0
	for l := 1; l <= lag; l++ {
		weight := 1.0 - float64(l)/float64(lag+1)
		cov := 0.0
		for t := l; t < n; t++ {
			cov += (excessRet[t] - mean) * (excessRet[t-l] - mean)
		}
		cov /= float64(n)
		lrVar += 2.0 * weight * cov
	}
	if lrVar <= 1e-18 {
		lrVar = gamma0
	}
	if lrVar <= 1e-18 {
		return 0
	}
	se := math.Sqrt(lrVar / float64(n))
	return mean / se
}

func MaxDrawdownDepth(dailyRet []float64) float64 {
	eq := 1.0
	peak := 1.0
	maxDD := 0.0
	for _, r := range dailyRet {
		eq *= 1.0 + r
		if eq > peak {
			peak = eq
		}
		if peak > 0 {
			dd := 1.0 - eq/peak
			if dd > maxDD {
				maxDD = dd
			}
		}
	}
	return maxDD
}

func BlockBootstrapMDD(dailyRet []float64, paths, blockLen int, seed int64) BootstrapDDResult {
	n := len(dailyRet)
	realized := MaxDrawdownDepth(dailyRet)
	if n == 0 || paths <= 0 {
		return BootstrapDDResult{
			Paths:      paths,
			BlockLen:   blockLen,
			Seed:       seed,
			RealizedDD: realized,
		}
	}
	if blockLen < 1 {
		blockLen = 1
	}
	if blockLen > n {
		blockLen = n
	}

	rng := rand.New(rand.NewSource(seed))
	mdds := make([]float64, paths)
	buf := make([]float64, n)

	for p := 0; p < paths; p++ {
		pos := 0
		for pos < n {
			start := rng.Intn(n)
			for b := 0; b < blockLen && pos < n; b++ {
				buf[pos] = dailyRet[(start+b)%n]
				pos++
			}
		}
		mdds[p] = MaxDrawdownDepth(buf)
	}
	sort.Float64s(mdds)

	return BootstrapDDResult{
		Paths:      paths,
		BlockLen:   blockLen,
		Seed:       seed,
		MedianMDD:  quantileSorted(mdds, 0.50),
		P90MDD:     quantileSorted(mdds, 0.90),
		P95MDD:     quantileSorted(mdds, 0.95),
		RealizedDD: realized,
	}
}

func quantileSorted(sorted []float64, q float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if q <= 0 {
		return sorted[0]
	}
	if q >= 1 {
		return sorted[n-1]
	}
	pos := q * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return sorted[lo]*(1.0-frac) + sorted[hi]*frac
}

func RollingCorr(x, y []float64, idx, window int) float64 {
	start := idx - window + 1
	if start < 1 {
		start = 1
	}
	var xs, ys []float64
	for k := start; k <= idx && k < len(x) && k < len(y); k++ {
		if !math.IsNaN(x[k]) && !math.IsNaN(y[k]) {
			xs = append(xs, x[k])
			ys = append(ys, y[k])
		}
	}
	n := len(xs)
	if n < 20 {
		return 0
	}
	mx, my := 0.0, 0.0
	for i := 0; i < n; i++ {
		mx += xs[i]
		my += ys[i]
	}
	mx /= float64(n)
	my /= float64(n)
	cov, vx, vy := 0.0, 0.0, 0.0
	for i := 0; i < n; i++ {
		dx := xs[i] - mx
		dy := ys[i] - my
		cov += dx * dy
		vx += dx * dx
		vy += dy * dy
	}
	denom := math.Sqrt(vx * vy)
	if denom <= 1e-15 {
		return 0
	}
	c := cov / denom
	if c > 1.0 {
		return 1.0
	}
	if c < -1.0 {
		return -1.0
	}
	return c
}

func RollingAnnualizedVol(ret []float64, idx, window int) float64 {
	start := idx - window + 1
	if start < 1 {
		start = 1
	}
	var vals []float64
	for k := start; k <= idx && k < len(ret); k++ {
		if !math.IsNaN(ret[k]) {
			vals = append(vals, ret[k])
		}
	}
	if len(vals) < 5 {
		return 0
	}
	mean := 0.0
	for _, v := range vals {
		mean += v
	}
	mean /= float64(len(vals))
	sumSq := 0.0
	for _, v := range vals {
		d := v - mean
		sumSq += d * d
	}
	return math.Sqrt(sumSq/float64(len(vals)-1)) * math.Sqrt(252.0)
}

func ExtractReturnMatrix(simpleRet map[string][]float64, syms []string, idx, window int) [][]float64 {
	start := idx - window + 1
	if start < 1 {
		start = 1
	}
	rows := make([][]float64, 0, window)
	for k := start; k <= idx; k++ {
		row := make([]float64, len(syms))
		valid := true
		for j, sym := range syms {
			series := simpleRet[sym]
			if k >= len(series) || math.IsNaN(series[k]) {
				valid = false
				break
			}
			row[j] = series[k]
		}
		if valid {
			rows = append(rows, row)
		}
	}
	return rows
}

func AnnualizedPortfolioVol(weights map[string]float64, syms []string, cov [][]float64) float64 {
	if len(cov) != len(syms) {
		return 0
	}
	n := len(syms)
	w := make([]float64, n)
	for i, sym := range syms {
		w[i] = weights[sym]
	}
	portVar := 0.0
	for i := 0; i < n; i++ {
		wi := w[i]
		if wi == 0 {
			continue
		}
		for j := 0; j < n; j++ {
			if w[j] != 0 {
				portVar += wi * cov[i][j] * w[j]
			}
		}
	}
	if portVar <= 0 {
		return 0
	}
	return math.Sqrt(portVar * 252.0)
}

func PearsonCorr(x, y []float64) float64 {
	n := len(x)
	if len(y) < n {
		n = len(y)
	}
	if n < 2 {
		return 0
	}
	mx, my := 0.0, 0.0
	for i := 0; i < n; i++ {
		mx += x[i]
		my += y[i]
	}
	mx /= float64(n)
	my /= float64(n)
	cov, vx, vy := 0.0, 0.0, 0.0
	for i := 0; i < n; i++ {
		dx := x[i] - mx
		dy := y[i] - my
		cov += dx * dy
		vx += dx * dx
		vy += dy * dy
	}
	denom := math.Sqrt(vx * vy)
	if denom <= 1e-15 {
		return 0
	}
	return cov / denom
}
