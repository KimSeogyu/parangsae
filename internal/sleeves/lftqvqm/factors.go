package lftqvqm

import (
	"math"
	"sort"
)

type StockLiquidity struct {
	TradingDays int
	ADV20       float64
	LastClose   float64
	LastAdj     float64
}

func ComputeStockLiquidity(bars []DailyBar) StockLiquidity {
	valid := make([]DailyBar, 0, len(bars))
	for _, b := range bars {
		if b.Close > 0 && b.AdjClose > 0 && !math.IsNaN(b.Close) && !math.IsNaN(b.AdjClose) {
			valid = append(valid, b)
		}
	}
	n := len(valid)
	if n == 0 {
		return StockLiquidity{}
	}
	start := max(n-20, 0)
	sumDV := 0.0
	countDV := 0
	for i := start; i < n; i++ {
		if valid[i].Volume >= 0 {
			sumDV += valid[i].Close * valid[i].Volume
			countDV++
		}
	}
	adv20 := 0.0
	if countDV > 0 {
		adv20 = sumDV / float64(countDV)
	}
	last := valid[n-1]
	return StockLiquidity{TradingDays: n, ADV20: adv20, LastClose: last.Close, LastAdj: last.AdjClose}
}

func filterPositiveAdjBars(bars []DailyBar) []DailyBar {
	valid := make([]DailyBar, 0, len(bars))
	for _, b := range bars {
		if b.AdjClose > 0 && !math.IsNaN(b.AdjClose) && !math.IsInf(b.AdjClose, 0) {
			valid = append(valid, b)
		}
	}
	return valid
}

func countReturnDirections(valid []DailyBar, idxStart, idxEnd int) (int, int, int) {
	pos, neg, steps := 0, 0, 0
	for i := idxStart + 1; i <= idxEnd; i++ {
		prev := valid[i-1].AdjClose
		cur := valid[i].AdjClose
		if prev <= 0 || cur <= 0 {
			continue
		}
		r := cur/prev - 1.0
		steps++
		if r > 0 {
			pos++
		} else if r < 0 {
			neg++
		}
	}
	return pos, neg, steps
}

func ComputeRet12_1AndFIP(bars []DailyBar) (float64, float64, bool) {
	valid := filterPositiveAdjBars(bars)
	if len(valid) < 253 {
		return 0, 0, false
	}
	t := len(valid) - 1
	idxEnd := t - 21
	idxStart := t - 252
	if idxStart < 0 || idxEnd <= idxStart {
		return 0, 0, false
	}
	pStart := valid[idxStart].AdjClose
	pEnd := valid[idxEnd].AdjClose
	if pStart <= 0 || pEnd <= 0 {
		return 0, 0, false
	}
	ret12_1 := pEnd/pStart - 1.0
	pos, neg, steps := countReturnDirections(valid, idxStart, idxEnd)
	if steps == 0 {
		return 0, 0, false
	}
	sign := 0.0
	if ret12_1 > 0 {
		sign = 1.0
	} else if ret12_1 < 0 {
		sign = -1.0
	}
	fip := sign * (float64(neg)/float64(steps) - float64(pos)/float64(steps))
	return ret12_1, fip, true
}

func ComputeSMA(bars []DailyBar, window int) (float64, float64, bool) {
	if window <= 0 {
		return 0, 0, false
	}
	valid := filterPositiveAdjBars(bars)
	if len(valid) < window {
		return 0, 0, false
	}
	sum := 0.0
	for i := len(valid) - window; i < len(valid); i++ {
		sum += valid[i].AdjClose
	}
	return valid[len(valid)-1].AdjClose, sum / float64(window), true
}

func buildReturnMap(bars []DailyBar) map[string]float64 {
	m := make(map[string]float64, len(bars))
	for i := 1; i < len(bars); i++ {
		p0 := bars[i-1].AdjClose
		p1 := bars[i].AdjClose
		if p0 > 0 && p1 > 0 && !math.IsNaN(p0) && !math.IsNaN(p1) {
			m[bars[i].Date] = p1/p0 - 1.0
		}
	}
	return m
}

func olsBetaAndIdioVol(dates []string, sr, mr map[string]float64) (float64, float64) {
	n := len(dates)
	sumX, sumY := 0.0, 0.0
	for _, d := range dates {
		sumX += mr[d]
		sumY += sr[d]
	}
	meanX, meanY := sumX/float64(n), sumY/float64(n)
	covXY, varX := 0.0, 0.0
	for _, d := range dates {
		dx, dy := mr[d]-meanX, sr[d]-meanY
		covXY += dx * dy
		varX += dx * dx
	}
	beta := 0.0
	if varX > 1e-18 {
		beta = covXY / varX
	}
	alpha := meanY - beta*meanX
	sse := 0.0
	for _, d := range dates {
		resid := sr[d] - (alpha + beta*mr[d])
		sse += resid * resid
	}
	dof := float64(max(n-2, 1))
	return math.Sqrt(sse/dof) * math.Sqrt(252.0), beta
}

func ComputeIdioVol60d(stockBars, spyBars []DailyBar, volFloor, volCap float64) (float64, float64, bool) {
	sr := buildReturnMap(stockBars)
	mr := buildReturnMap(spyBars)
	var dates []string
	for d := range sr {
		if _, ok := mr[d]; ok {
			dates = append(dates, d)
		}
	}
	sort.Strings(dates)
	if len(dates) > 60 {
		dates = dates[len(dates)-60:]
	}
	if len(dates) < 40 {
		return 0, 0, false
	}
	annVol, beta := olsBetaAndIdioVol(dates, sr, mr)
	if math.IsNaN(annVol) || math.IsInf(annVol, 0) {
		return 0, 0, false
	}
	if volFloor > 0 && annVol < volFloor {
		annVol = volFloor
	}
	if volCap > 0 && annVol > volCap {
		annVol = volCap
	}
	return annVol, beta, true
}

func ComputePercentileRanks(vals []float64) []float64 {
	n := len(vals)
	out := make([]float64, n)
	if n == 0 {
		return out
	}
	if n == 1 {
		out[0] = 1.0
		return out
	}
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(i, j int) bool {
		return vals[idx[i]] < vals[idx[j]]
	})
	for i := 0; i < n; {
		j := i + 1
		for j < n && vals[idx[j]] == vals[idx[i]] {
			j++
		}
		pct := (float64(i+j-1) / 2.0) / float64(n-1)
		for k := i; k < j; k++ {
			out[idx[k]] = pct
		}
		i = j
	}
	return out
}

func pinOverCap(out map[string]float64, fixed map[string]bool, maxWeight float64) bool {
	changed := false
	for k, v := range out {
		if !fixed[k] && v > maxWeight+1e-15 {
			fixed[k] = true
			out[k] = maxWeight
			changed = true
		}
	}
	return changed
}

func rescaleFreeWeights(out map[string]float64, fixed map[string]bool, rem float64) bool {
	if rem <= 0 {
		for k := range out {
			if !fixed[k] {
				out[k] = 0
			}
		}
		return false
	}
	freeSum := 0.0
	for k, v := range out {
		if !fixed[k] {
			freeSum += v
		}
	}
	if freeSum <= 0 {
		return false
	}
	scale := rem / freeSum
	for k, v := range out {
		if !fixed[k] {
			out[k] = v * scale
		}
	}
	return true
}

func capStep(out map[string]float64, fixed map[string]bool, maxWeight float64) bool {
	if !pinOverCap(out, fixed, maxWeight) {
		return false
	}
	return rescaleFreeWeights(out, fixed, 1.0-float64(len(fixed))*maxWeight)
}

func adjustCapResidual(out map[string]float64, fixed map[string]bool, maxWeight float64) {
	total := weightSum(out)
	if total <= 0 || math.Abs(total-1.0) <= 1e-15 {
		return
	}
	residual := 1.0 - total
	var adjustKey string
	var maxFree float64
	for k, v := range out {
		if !fixed[k] && v > maxFree && v+residual <= maxWeight+1e-12 && v+residual >= 0 {
			maxFree = v
			adjustKey = k
		}
	}
	if adjustKey != "" {
		out[adjustKey] += residual
	}
}

func CapAndRenormalize(weights map[string]float64, maxWeight float64) map[string]float64 {
	out := make(map[string]float64, len(weights))
	sum := 0.0
	for k, v := range weights {
		if v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
			out[k] = v
			sum += v
		}
	}
	if len(out) == 0 || sum <= 0 {
		return map[string]float64{}
	}
	for k, v := range out {
		out[k] = v / sum
	}
	if maxWeight <= 0 || maxWeight >= 1.0 || float64(len(out))*maxWeight < 1.0-1e-12 {
		return out
	}
	fixed := make(map[string]bool)
	for iter := 0; iter < 100; iter++ {
		if !capStep(out, fixed, maxWeight) {
			break
		}
	}
	adjustCapResidual(out, fixed, maxWeight)
	return out
}
