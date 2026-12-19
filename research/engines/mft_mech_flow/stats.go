package mft_mech_flow

import (
	"math"
	"math/rand/v2"
	"sort"
)

const (
	BootPaths      = 1000
	BootBlockLen   = 20
	PermCount      = 500
	PermBlockLen   = 7
	BootSeedLo     = 42
	BootSeedHi     = 202601
	PermSeedLo     = 777
	PermSeedHi     = 202607
)

func ComputeStrategyMetrics(
	md *MarketData,
	sim SimResult,
	kind string,
	costTier string,
	uncrossedTurnoverPerYr float64,
	spyExRet []float64,
	bench6040ExRet []float64,
	instRPCTAYearly map[string]float64,
) StrategyMetrics {
	sIdx := md.DevStartIdx
	eIdx := md.DevEndIdx
	n := eIdx - sIdx + 1

	devRet := sim.DailyRet[sIdx : eIdx+1]
	devRf := md.RfDaily[sIdx : eIdx+1]
	devTO := sim.DailyTurnover[sIdx : eIdx+1]
	devGross := sim.DailyGross[sIdx : eIdx+1]
	devActive := sim.DailyActive[sIdx : eIdx+1]

	exRet := make([]float64, n)
	eq := 1.0
	peak := 1.0
	mdd := 0.0
	rfEq := 1.0
	sumTO := 0.0
	sumGross := 0.0
	activeCount := 0

	yearlyEq := make(map[string]float64, 10)
	for i := 0; i < n; i++ {
		r := devRet[i]
		rf := devRf[i]
		exRet[i] = r - rf
		eq *= 1.0 + r
		if eq > peak {
			peak = eq
		}
		if dd := eq/peak - 1.0; dd < mdd {
			mdd = dd
		}
		rfEq *= 1.0 + rf
		sumTO += devTO[i]
		sumGross += devGross[i]
		if devActive[i] {
			activeCount++
		}
		yr := md.Dates[sIdx+i][:4]
		if _, ok := yearlyEq[yr]; !ok {
			yearlyEq[yr] = 1.0
		}
		yearlyEq[yr] *= 1.0 + r
	}

	yearlyRet := make(map[string]float64, len(yearlyEq))
	for yr, v := range yearlyEq {
		yearlyRet[yr] = v - 1.0
	}

	cagr := math.Pow(eq, TradingDaysYear/float64(n)) - 1.0
	rfCAGR := math.Pow(rfEq, TradingDaysYear/float64(n)) - 1.0
	exRf := cagr - rfCAGR
	annVol := sampleStd(devRet) * math.Sqrt(TradingDaysYear)

	exMean := meanSlice(exRet)
	exStd := sampleStd(exRet)
	sharpeRf := 0.0
	if exStd > 1e-12 {
		sharpeRf = (exMean / exStd) * math.Sqrt(TradingDaysYear)
	}

	boot50, boot90 := computeBootstrappedMDD(devRet, BootPaths, BootBlockLen)
	exTop3CAGR := computeExTop3CAGR(devRet)

	toPerYr := sumTO * (TradingDaysYear / float64(n))
	marginBps := 0.0
	if toPerYr > 1e-12 {
		marginBps = (exRf * 10000.0) / toPerYr
	}
	activePct := 100.0 * float64(activeCount) / float64(n)

	crossingSavings := 0.0
	if uncrossedTurnoverPerYr > 0.0 {
		crossingSavings = (uncrossedTurnoverPerYr - toPerYr) * (sim.CostBpsRT / 2.0)
	}

	tNW := computeNeweyWestT(exRet)
	p7d := computeBlockPermPValue(md, sim, sIdx, eIdx, PermCount, PermBlockLen)

	corrSPY := pearsonCorr(exRet, spyExRet)
	corr6040 := pearsonCorr(exRet, bench6040ExRet)
	yrCorrInst := computeYearlyCorr(yearlyRet, instRPCTAYearly)

	return StrategyMetrics{
		Name:                sim.Name,
		Kind:                kind,
		CostTier:            costTier,
		CostBpsRT:           sim.CostBpsRT,
		StartDate:           md.Dates[sIdx],
		EndDate:             md.Dates[eIdx],
		TradingDays:         n,
		CAGR:                cagr,
		RfCAGR:              rfCAGR,
		ExRf:                exRf,
		AnnVol:              annVol,
		SharpeRf:            sharpeRf,
		MDD:                 mdd,
		BootMDD50:           boot50,
		BootMDD90:           boot90,
		ExTop3DaysCAGR:      exTop3CAGR,
		MarginBps:           marginBps,
		MarginBpsRT:         2.0 * marginBps,
		TurnoverPerYr:       toPerYr,
		ActiveDaysPct:       activePct,
		CrossingSavingsBps:  crossingSavings,
		TNW:                 tNW,
		P7D:                 p7d,
		AvgGross:            sumGross / float64(n),
		MaxSingleETFGross:   sim.MaxSingleGross,
		MaxConserveErr:      sim.MaxConserveErr,
		CorrVsSPY:           corrSPY,
		CorrVs6040:          corr6040,
		YearlyCorrInstRPCTA: yrCorrInst,
		YearlyReturns:       yearlyRet,
		FinalEquity:         eq,
	}
}

func ComputeTurnoverPerYr(md *MarketData, sim SimResult) float64 {
	sIdx := md.DevStartIdx
	eIdx := md.DevEndIdx
	n := eIdx - sIdx + 1
	sumTO := 0.0
	for i := sIdx; i <= eIdx; i++ {
		sumTO += sim.DailyTurnover[i]
	}
	return sumTO * (TradingDaysYear / float64(n))
}

func DevExcessReturns(md *MarketData, sim SimResult) []float64 {
	sIdx := md.DevStartIdx
	eIdx := md.DevEndIdx
	n := eIdx - sIdx + 1
	ex := make([]float64, n)
	for i := 0; i < n; i++ {
		ex[i] = sim.DailyRet[sIdx+i] - md.RfDaily[sIdx+i]
	}
	return ex
}

func ComputeSleeveCorrMatrix(names []string, series [][]float64) map[string]map[string]float64 {
	out := make(map[string]map[string]float64, len(names))
	for i, ni := range names {
		row := make(map[string]float64, len(names))
		for j, nj := range names {
			if i == j {
				row[nj] = 1.0
			} else {
				row[nj] = pearsonCorr(series[i], series[j])
			}
		}
		out[ni] = row
	}
	return out
}

func computeBootstrappedMDD(rets []float64, nPaths int, blockLen int) (float64, float64) {
	n := len(rets)
	if n == 0 || nPaths == 0 {
		return 0.0, 0.0
	}
	rng := rand.New(rand.NewPCG(BootSeedLo, BootSeedHi))
	mdds := make([]float64, nPaths)
	for p := 0; p < nPaths; p++ {
		eq := 1.0
		peak := 1.0
		mdd := 0.0
		filled := 0
		for filled < n {
			start := rng.IntN(n)
			for b := 0; b < blockLen && filled < n; b++ {
				r := rets[(start+b)%n]
				eq *= 1.0 + r
				if eq > peak {
					peak = eq
				}
				if dd := eq/peak - 1.0; dd < mdd {
					mdd = dd
				}
				filled++
			}
		}
		mdds[p] = mdd
	}
	sort.Float64s(mdds)
	idx90 := int(math.Floor(0.10 * float64(nPaths)))
	idx50 := nPaths / 2
	return mdds[idx50], mdds[idx90]
}

func computeExTop3CAGR(rets []float64) float64 {
	n := len(rets)
	if n <= 3 {
		return 0.0
	}
	sorted := make([]float64, n)
	copy(sorted, rets)
	sort.Float64s(sorted)
	eq := 1.0
	for i := 0; i < n-3; i++ {
		eq *= 1.0 + sorted[i]
	}
	return math.Pow(eq, TradingDaysYear/float64(n)) - 1.0
}

func computeNeweyWestT(ex []float64) float64 {
	n := len(ex)
	if n < 10 {
		return 0.0
	}
	mu := meanSlice(ex)
	e := make([]float64, n)
	gamma0 := 0.0
	for i := 0; i < n; i++ {
		d := ex[i] - mu
		e[i] = d
		gamma0 += d * d
	}
	gamma0 /= float64(n)

	lagMax := int(math.Floor(4.0 * math.Pow(float64(n)/100.0, 2.0/9.0)))
	if lagMax < 1 {
		lagMax = 1
	}
	lrv := gamma0
	for lag := 1; lag <= lagMax; lag++ {
		w := 1.0 - float64(lag)/float64(lagMax+1)
		cov := 0.0
		for t := lag; t < n; t++ {
			cov += e[t] * e[t-lag]
		}
		cov /= float64(n)
		lrv += 2.0 * w * cov
	}
	if lrv <= 1e-18 {
		return 0.0
	}
	se := math.Sqrt(lrv / float64(n))
	return mu / se
}

func computeBlockPermPValue(md *MarketData, sim SimResult, sIdx int, eIdx int, nPerms int, blockLen int) float64 {
	n := eIdx - sIdx + 1
	nSym := len(md.Symbols)
	if sIdx < 1 || n < blockLen*2 {
		return 1.0
	}

	ovnRet := make([][]float64, n)
	idRet := make([][]float64, n)
	prevW := make([][]float64, n)
	curW := make([][]float64, n)
	gross := make([]float64, n)
	cost := make([]float64, n)
	rf := make([]float64, n)

	for i := 0; i < n; i++ {
		t := sIdx + i
		ovn := make([]float64, nSym)
		idr := make([]float64, nSym)
		for s := 0; s < nSym; s++ {
			ovn[s] = md.AdjOpen[s][t]/md.AdjClose[s][t-1] - 1.0
			idr[s] = md.AdjClose[s][t]/md.AdjOpen[s][t] - 1.0
		}
		ovnRet[i] = ovn
		idRet[i] = idr
		prevW[i] = sim.CloseWeights[t-1]
		curW[i] = sim.HeldWeights[t]
		gross[i] = sim.DailyGross[t]
		cost[i] = sim.DailyCostDrag[t]
		rf[i] = md.RfDaily[t]
	}

	exBuf := make([]float64, n)
	evalSharpe := func(order []int) float64 {
		sum := 0.0
		for i := 0; i < n; i++ {
			src := order[i]
			dot := 0.0
			pw := prevW[src]
			cw := curW[src]
			ov := ovnRet[i]
			id := idRet[i]
			for s := 0; s < nSym; s++ {
				if pw[s] != 0.0 {
					dot += pw[s] * ov[s]
				}
				if cw[s] != 0.0 {
					dot += cw[s] * id[s]
				}
			}
			gCap := gross[src]
			if gCap > 1.0 {
				gCap = 1.0
			}
			ex := dot - cost[src] - gCap*rf[i]
			exBuf[i] = ex
			sum += ex
		}
		mean := sum / float64(n)
		ss := 0.0
		for i := 0; i < n; i++ {
			d := exBuf[i] - mean
			ss += d * d
		}
		variance := ss / float64(n-1)
		if variance <= 1e-18 {
			return 0.0
		}
		return (mean / math.Sqrt(variance)) * math.Sqrt(TradingDaysYear)
	}

	identity := make([]int, n)
	for i := 0; i < n; i++ {
		identity[i] = i
	}
	obsSharpe := evalSharpe(identity)

	type idxBlock struct {
		start int
		end   int
	}
	blocks := make([]idxBlock, 0, (n+blockLen-1)/blockLen)
	for st := 0; st < n; st += blockLen {
		en := st + blockLen
		if en > n {
			en = n
		}
		blocks = append(blocks, idxBlock{start: st, end: en})
	}
	bCount := len(blocks)
	permBlocks := make([]int, bCount)
	for i := 0; i < bCount; i++ {
		permBlocks[i] = i
	}
	order := make([]int, n)

	rng := rand.New(rand.NewPCG(PermSeedLo, PermSeedHi))
	exceed := 0
	for p := 0; p < nPerms; p++ {
		rng.Shuffle(bCount, func(i, j int) {
			permBlocks[i], permBlocks[j] = permBlocks[j], permBlocks[i]
		})
		pos := 0
		for _, bIdx := range permBlocks {
			blk := blocks[bIdx]
			for idx := blk.start; idx < blk.end; idx++ {
				order[pos] = idx
				pos++
			}
		}
		if evalSharpe(order) >= obsSharpe {
			exceed++
		}
	}
	return float64(1+exceed) / float64(nPerms+1)
}

func meanSlice(xs []float64) float64 {
	if len(xs) == 0 {
		return 0.0
	}
	s := 0.0
	for _, v := range xs {
		s += v
	}
	return s / float64(len(xs))
}

func pearsonCorr(x []float64, y []float64) float64 {
	n := len(x)
	if n != len(y) || n < 2 {
		return 0.0
	}
	mx := meanSlice(x)
	my := meanSlice(y)
	num := 0.0
	dx2 := 0.0
	dy2 := 0.0
	for i := 0; i < n; i++ {
		dx := x[i] - mx
		dy := y[i] - my
		num += dx * dy
		dx2 += dx * dx
		dy2 += dy * dy
	}
	denom := math.Sqrt(dx2 * dy2)
	if denom <= 1e-18 {
		return 0.0
	}
	return num / denom
}

func computeYearlyCorr(a map[string]float64, b map[string]float64) float64 {
	years := make([]string, 0, len(a))
	for yr := range a {
		if _, ok := b[yr]; ok {
			years = append(years, yr)
		}
	}
	sort.Strings(years)
	if len(years) < 2 {
		return 0.0
	}
	xa := make([]float64, len(years))
	xb := make([]float64, len(years))
	for i, yr := range years {
		xa[i] = a[yr]
		xb[i] = b[yr]
	}
	return pearsonCorr(xa, xb)
}
