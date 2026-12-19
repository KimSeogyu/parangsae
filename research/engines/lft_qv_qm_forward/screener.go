package lftqvqm

import (
	"math"
	"sort"
	"strings"
)

func ComputeStockLiquidity(bars []DailyBar) (int, float64, float64, float64) {
	valid := make([]DailyBar, 0, len(bars))
	for _, b := range bars {
		if b.Close > 0 && b.AdjClose > 0 && !math.IsNaN(b.Close) && !math.IsNaN(b.AdjClose) {
			valid = append(valid, b)
		}
	}
	n := len(valid)
	if n == 0 {
		return 0, 0, 0, 0
	}
	start := n - 20
	if start < 0 {
		start = 0
	}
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
	return n, adv20, last.Close, last.AdjClose
}

func ComputeRet12_1AndFIP(bars []DailyBar) (float64, float64, bool) {
	valid := make([]DailyBar, 0, len(bars))
	for _, b := range bars {
		if b.AdjClose > 0 && !math.IsNaN(b.AdjClose) && !math.IsInf(b.AdjClose, 0) {
			valid = append(valid, b)
		}
	}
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
	pos := 0
	neg := 0
	steps := 0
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
	if steps == 0 {
		return 0, 0, false
	}
	pctPos := float64(pos) / float64(steps)
	pctNeg := float64(neg) / float64(steps)
	sign := 0.0
	if ret12_1 > 0 {
		sign = 1.0
	} else if ret12_1 < 0 {
		sign = -1.0
	}
	fip := sign * (pctNeg - pctPos)
	return ret12_1, fip, true
}

func ComputeSMA(bars []DailyBar, window int) (float64, float64, bool) {
	if window <= 0 {
		return 0, 0, false
	}
	valid := make([]DailyBar, 0, len(bars))
	for _, b := range bars {
		if b.AdjClose > 0 && !math.IsNaN(b.AdjClose) && !math.IsInf(b.AdjClose, 0) {
			valid = append(valid, b)
		}
	}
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
	n := len(dates)
	if n < 40 {
		return 0, 0, false
	}
	sumX := 0.0
	sumY := 0.0
	for _, d := range dates {
		sumX += mr[d]
		sumY += sr[d]
	}
	meanX := sumX / float64(n)
	meanY := sumY / float64(n)
	covXY := 0.0
	varX := 0.0
	for _, d := range dates {
		dx := mr[d] - meanX
		dy := sr[d] - meanY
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
	dof := float64(n - 2)
	if dof <= 0 {
		dof = 1.0
	}
	annVol := math.Sqrt(sse/dof) * math.Sqrt(252.0)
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
	i := 0
	for i < n {
		j := i + 1
		for j < n && vals[idx[j]] == vals[idx[i]] {
			j++
		}
		avgRank := float64(i+j-1) / 2.0
		pct := avgRank / float64(n-1)
		for k := i; k < j; k++ {
			out[idx[k]] = pct
		}
		i = j
	}
	return out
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
	if maxWeight <= 0 || maxWeight >= 1.0 {
		return out
	}
	if float64(len(out))*maxWeight < 1.0-1e-12 {
		return out
	}

	fixed := make(map[string]bool)
	for iter := 0; iter < 100; iter++ {
		changed := false
		for k, v := range out {
			if !fixed[k] && v > maxWeight+1e-15 {
				fixed[k] = true
				out[k] = maxWeight
				changed = true
			}
		}
		if !changed {
			break
		}
		fixedSum := float64(len(fixed)) * maxWeight
		rem := 1.0 - fixedSum
		if rem <= 0 {
			for k := range out {
				if !fixed[k] {
					out[k] = 0
				}
			}
			break
		}
		freeSum := 0.0
		for k, v := range out {
			if !fixed[k] {
				freeSum += v
			}
		}
		if freeSum <= 0 {
			break
		}
		scale := rem / freeSum
		for k, v := range out {
			if !fixed[k] {
				out[k] = v * scale
			}
		}
	}

	total := 0.0
	for _, v := range out {
		total += v
	}
	if total > 0 && math.Abs(total-1.0) > 1e-15 {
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
	return out
}

func isExcludedQVSector(sector string) bool {
	s := strings.ToLower(strings.TrimSpace(sector))
	return s == "financials" || s == "real estate"
}

type ScreenResult struct {
	QV25Holdings   []HoldingWeight
	QM25Holdings   []HoldingWeight
	OverlapSymbols []string
	IdioVolWeights map[string]float64
	EWWeights      map[string]float64
	SMA12MWeights  map[string]float64
	MaxWeightIdio  float64
	SumWeightsIdio float64
	SumWeightsEW   float64
	SumWeightsSMA  float64
	AuditStats     AuditStats
}

func RunScreen(
	constituents []Constituent,
	barsBySym map[string][]DailyBar,
	fundsBySym map[string]PITFundamental,
	spyBars []DailyBar,
	rfAnnual float64,
	cfg EngineConfig,
	baseStats AuditStats,
) ScreenResult {
	stats := baseStats
	if stats.SkippedReasons == nil {
		stats.SkippedReasons = make(map[string]int)
	}
	stats.UniverseCount = len(constituents)

	spyClose, spySMA, spyOK := ComputeSMA(spyBars, 252)
	stats.SPYClose = spyClose
	stats.SPYSMA252 = spySMA
	stats.SPYAboveSMA252 = spyOK && spyClose > spySMA
	stats.RFAnnual = rfAnnual

	type candData struct {
		c     Constituent
		bars  []DailyBar
		td    int
		adv20 float64
		close float64
		adj   float64
		hasF  bool
		f     PITFundamental
		sFact float64
		mc    float64
		ev    float64
		ey    float64
		gpa   float64
		cfoA  float64
		negDA float64
		qComp float64
		ret12 float64
		fip   float64
		idio  float64
		beta  float64
	}

	var qvPool []*candData
	var qmPool []*candData

	for _, c := range constituents {
		bars, ok := barsBySym[c.Symbol]
		if !ok || len(bars) == 0 {
			stats.SkippedReasons["missing_price"]++
			continue
		}
		td, adv20, lastClose, lastAdj := ComputeStockLiquidity(bars)
		if td < cfg.MinTradingDays {
			stats.SkippedReasons["insufficient_history"]++
			continue
		}
		if adv20 < cfg.MinADV20 {
			stats.SkippedReasons["low_adv20"]++
			continue
		}
		stats.LiquidityOK++

		idio, beta, idioOK := ComputeIdioVol60d(bars, spyBars, cfg.VolFloor, cfg.VolCap)
		if !idioOK {
			stats.SkippedReasons["idio_vol_unavailable"]++
			continue
		}

		f, hasF := fundsBySym[c.Symbol]
		cd := &candData{
			c:     c,
			bars:  bars,
			td:    td,
			adv20: adv20,
			close: lastClose,
			adj:   lastAdj,
			hasF:  hasF,
			f:     f,
			sFact: f.SplitFactor,
			idio:  idio,
			beta:  beta,
		}

		if ret12, fip, momOK := ComputeRet12_1AndFIP(bars); momOK {
			cd.ret12 = ret12
			cd.fip = fip
			qmPool = append(qmPool, cd)
		} else {
			stats.SkippedReasons["mom_insufficient_253_bars"]++
		}

		if isExcludedQVSector(c.GICSSector) {
			continue
		}
		if !hasF {
			stats.SkippedReasons["missing_sec_facts"]++
			continue
		}
		if !f.EBITValid || !f.AssetsValid || f.Assets <= 0 || !f.SharesValid || f.Shares <= 0 || !f.CFOValid {
			stats.SkippedReasons["incomplete_core_pit_facts"]++
			continue
		}
		stats.NonFinREOK++

		mc := lastClose * f.Shares
		if mc <= 0 {
			stats.SkippedReasons["non_positive_market_cap"]++
			continue
		}
		ev := mc + f.TotalDebt - f.Cash
		if ev <= 0 {
			stats.SkippedReasons["non_positive_ev"]++
			continue
		}
		if f.EBIT <= 0 {
			stats.SkippedReasons["non_positive_ebit"]++
			continue
		}
		gpa := 0.0
		if f.GrossProfitValid {
			gpa = f.GrossProfit / f.Assets
		} else {
			gpa = f.EBIT / f.Assets
			stats.GPAFallbackCount++
		}
		cd.mc = mc
		cd.ev = ev
		cd.ey = f.EBIT / ev
		cd.gpa = gpa
		cd.cfoA = f.CFO / f.Assets
		cd.negDA = -f.TotalDebt / f.Assets
		qvPool = append(qvPool, cd)
	}

	stats.QVEligible = len(qvPool)
	stats.QMEligible = len(qmPool)

	var qvSelected []*candData
	if len(qvPool) > 0 {
		gpas := make([]float64, len(qvPool))
		cfos := make([]float64, len(qvPool))
		negDs := make([]float64, len(qvPool))
		for i, cd := range qvPool {
			gpas[i] = cd.gpa
			cfos[i] = cd.cfoA
			negDs[i] = cd.negDA
		}
		rGPA := ComputePercentileRanks(gpas)
		rCFO := ComputePercentileRanks(cfos)
		rNegD := ComputePercentileRanks(negDs)
		for i, cd := range qvPool {
			cd.qComp = (rGPA[i] + rCFO[i] + rNegD[i]) / 3.0
		}
		sort.Slice(qvPool, func(i, j int) bool {
			if qvPool[i].qComp != qvPool[j].qComp {
				return qvPool[i].qComp > qvPool[j].qComp
			}
			return qvPool[i].c.Symbol < qvPool[j].c.Symbol
		})
		keepN := int(math.Ceil(cfg.QualityKeepPct * float64(len(qvPool))))
		if keepN < 1 {
			keepN = 1
		}
		if keepN > len(qvPool) {
			keepN = len(qvPool)
		}
		qFiltered := qvPool[:keepN]
		sort.Slice(qFiltered, func(i, j int) bool {
			if qFiltered[i].ey != qFiltered[j].ey {
				return qFiltered[i].ey > qFiltered[j].ey
			}
			return qFiltered[i].c.Symbol < qFiltered[j].c.Symbol
		})
		topQV := cfg.TopNPerSleeve
		if topQV > len(qFiltered) {
			topQV = len(qFiltered)
		}
		qvSelected = qFiltered[:topQV]
	}

	var qmSelected []*candData
	if len(qmPool) > 0 {
		sort.Slice(qmPool, func(i, j int) bool {
			if qmPool[i].ret12 != qmPool[j].ret12 {
				return qmPool[i].ret12 > qmPool[j].ret12
			}
			return qmPool[i].c.Symbol < qmPool[j].c.Symbol
		})
		keepN := int(math.Ceil(cfg.MomKeepPct * float64(len(qmPool))))
		if keepN < 1 {
			keepN = 1
		}
		if keepN > len(qmPool) {
			keepN = len(qmPool)
		}
		mFiltered := qmPool[:keepN]
		sort.Slice(mFiltered, func(i, j int) bool {
			if mFiltered[i].fip != mFiltered[j].fip {
				return mFiltered[i].fip < mFiltered[j].fip
			}
			if mFiltered[i].ret12 != mFiltered[j].ret12 {
				return mFiltered[i].ret12 > mFiltered[j].ret12
			}
			return mFiltered[i].c.Symbol < mFiltered[j].c.Symbol
		})
		topQM := cfg.TopNPerSleeve
		if topQM > len(mFiltered) {
			topQM = len(mFiltered)
		}
		qmSelected = mFiltered[:topQM]
	}

	qvSet := make(map[string]bool, len(qvSelected))
	qmSet := make(map[string]bool, len(qmSelected))
	for _, cd := range qvSelected {
		qvSet[cd.c.Symbol] = true
	}
	for _, cd := range qmSelected {
		qmSet[cd.c.Symbol] = true
	}

	var overlaps []string
	for sym := range qvSet {
		if qmSet[sym] {
			overlaps = append(overlaps, sym)
		}
	}
	sort.Strings(overlaps)
	stats.OverlapCount = len(overlaps)

	rawIdio := make(map[string]float64)
	ewWeights := make(map[string]float64)

	sumInvQV := 0.0
	for _, cd := range qvSelected {
		sumInvQV += 1.0 / cd.idio
	}
	if sumInvQV > 0 {
		for _, cd := range qvSelected {
			rawIdio[cd.c.Symbol] += 0.50 * (1.0 / cd.idio) / sumInvQV
			ewWeights[cd.c.Symbol] += 0.50 / float64(len(qvSelected))
		}
	}

	sumInvQM := 0.0
	for _, cd := range qmSelected {
		sumInvQM += 1.0 / cd.idio
	}
	if sumInvQM > 0 {
		for _, cd := range qmSelected {
			rawIdio[cd.c.Symbol] += 0.50 * (1.0 / cd.idio) / sumInvQM
			ewWeights[cd.c.Symbol] += 0.50 / float64(len(qmSelected))
		}
	}

	idioWeights := CapAndRenormalize(rawIdio, cfg.MaxSingleWeight)

	smaWeights := make(map[string]float64)
	if stats.SPYAboveSMA252 {
		for k, v := range idioWeights {
			smaWeights[k] = v
		}
	}

	buildHolding := func(cd *candData) HoldingWeight {
		sym := cd.c.Symbol
		return HoldingWeight{
			Symbol:             sym,
			Security:           cd.c.Security,
			GICSSector:         cd.c.GICSSector,
			CIK:                cd.c.CIK,
			UsedPredecessorCIK: cd.f.UsedPredecessorCIK,
			SplitFactor:        cd.sFact,
			WeightIdio:         idioWeights[sym],
			WeightEW:           ewWeights[sym],
			IdioVol60d:         cd.idio,
			BetaSPY60d:         cd.beta,
			Close:              cd.close,
			ADV20:              cd.adv20,
			MarketCap:          cd.mc,
			EnterpriseValue:    cd.ev,
			EBIT:               cd.f.EBIT,
			EBITYield:          cd.ey,
			GPA:                cd.gpa,
			GPAFallback:        cd.f.GPAFallback,
			CFOToAssets:        cd.cfoA,
			NegDebtToAssets:    cd.negDA,
			QualityComposite:   cd.qComp,
			Ret12_1:            cd.ret12,
			FIP:                cd.fip,
			InQV:               qvSet[sym],
			InQM:               qmSet[sym],
			FlowMode:           cd.f.EBITFlowMode,
			LatestFilingDate:   cd.f.LatestFilingDate,
			LatestPeriodEnd:    cd.f.LatestPeriodEnd,
		}
	}

	qvHoldings := make([]HoldingWeight, 0, len(qvSelected))
	for _, cd := range qvSelected {
		qvHoldings = append(qvHoldings, buildHolding(cd))
	}
	qmHoldings := make([]HoldingWeight, 0, len(qmSelected))
	for _, cd := range qmSelected {
		qmHoldings = append(qmHoldings, buildHolding(cd))
	}

	maxW := 0.0
	sumIdio := 0.0
	for _, w := range idioWeights {
		sumIdio += w
		if w > maxW {
			maxW = w
		}
	}
	sumEW := 0.0
	for _, w := range ewWeights {
		sumEW += w
	}
	sumSMA := 0.0
	for _, w := range smaWeights {
		sumSMA += w
	}

	return ScreenResult{
		QV25Holdings:   qvHoldings,
		QM25Holdings:   qmHoldings,
		OverlapSymbols: overlaps,
		IdioVolWeights: idioWeights,
		EWWeights:      ewWeights,
		SMA12MWeights:  smaWeights,
		MaxWeightIdio:  maxW,
		SumWeightsIdio: sumIdio,
		SumWeightsEW:   sumEW,
		SumWeightsSMA:  sumSMA,
		AuditStats:     stats,
	}
}
