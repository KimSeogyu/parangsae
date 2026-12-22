package instrpcta

import (
	"math"
	"math/rand"
	"sort"
)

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

	lag := max(int(math.Floor(4.0*math.Pow(float64(n)/100.0, 2.0/9.0))), 1)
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
		lrVar += 2.0 * weight * (cov / float64(n))
	}
	if lrVar <= 1e-18 {
		lrVar = gamma0
	}
	if lrVar <= 1e-18 {
		return 0
	}
	return mean / math.Sqrt(lrVar/float64(n))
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
			if dd := 1.0 - eq/peak; dd > maxDD {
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
		return BootstrapDDResult{Paths: paths, BlockLen: blockLen, Seed: seed, RealizedDD: realized}
	}
	blockLen = max(1, min(blockLen, n))
	rng := rand.New(rand.NewSource(seed))
	mdds := make([]float64, paths)
	buf := make([]float64, n)
	for p := 0; p < paths; p++ {
		fillBootstrapPath(rng, dailyRet, buf, blockLen)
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

func fillBootstrapPath(rng *rand.Rand, src, dst []float64, blockLen int) {
	n := len(src)
	pos := 0
	for pos < n {
		start := rng.Intn(n)
		for b := 0; b < blockLen && pos < n; b++ {
			dst[pos] = src[(start+b)%n]
			pos++
		}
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
	start := max(idx-window+1, 1)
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
	return math.Max(-1.0, math.Min(1.0, cov/denom))
}

func RollingAnnualizedVol(ret []float64, idx, window int) float64 {
	start := max(idx-window+1, 1)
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
	start := max(idx-window+1, 1)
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
