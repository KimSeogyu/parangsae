package instrpcta

import (
	"math"
	"sort"
)

type RPERCDay struct {
	Weights        map[string]float64
	RiskContrib    map[string]float64
	TargetBudgets  map[string]float64
	MaxRCErr       float64
	InflationShock bool
	Rebalanced     bool
}

type CTADay struct {
	Weights        map[string]float64
	DecayedSignals map[string]float64
	MDI100         float64
}

type QMDay struct {
	Weights    map[string]float64
	Picks      []SectorPick
	CashWeight float64
	Rebalanced bool
}

func isMonthStart(dates []string, idx int) bool {
	if idx == 0 {
		return true
	}
	if len(dates[idx]) < 7 || len(dates[idx-1]) < 7 {
		return false
	}
	return dates[idx][:7] != dates[idx-1][:7]
}

func cloneWeightMap(m map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(m))
	for k, v := range m {
		if v != 0 {
			out[k] = v
		}
	}
	return out
}

type rpState struct {
	held        map[string]float64
	lastRC      map[string]float64
	lastBudgets map[string]float64
	lastErr     float64
	initialized bool
}

func ComputeRPERCSeries(market AlignedMarket, cfg EngineConfig) ([]RPERCDay, error) {
	nDates := len(market.Dates)
	out := make([]RPERCDay, nDates)
	spyRet := market.SimpleRet["SPY"]
	tltRet := market.SimpleRet["TLT"]
	st := &rpState{
		held:        make(map[string]float64, len(RPSymbols)),
		lastRC:      make(map[string]float64, len(RPSymbols)),
		lastBudgets: make(map[string]float64, len(RPSymbols)),
	}
	for i := 0; i < nDates; i++ {
		if st.initialized {
			driftRPWeights(st.held, market.SimpleRet, i)
		}
		inflationShock := RollingCorr(spyRet, tltRet, i, 60) > cfg.InflationCorrThresh
		rebalanced, err := st.maybeRebalance(market, cfg, i, inflationShock)
		if err != nil {
			return nil, err
		}
		if !st.initialized {
			out[i] = equalWeightRPDay(inflationShock)
			continue
		}
		out[i] = RPERCDay{
			Weights:        cloneWeightMap(st.held),
			RiskContrib:    cloneWeightMap(st.lastRC),
			TargetBudgets:  cloneWeightMap(st.lastBudgets),
			MaxRCErr:       st.lastErr,
			InflationShock: inflationShock,
			Rebalanced:     rebalanced,
		}
	}
	return out, nil
}

func driftRPWeights(held map[string]float64, simpleRet map[string][]float64, i int) {
	totVal := 0.0
	for _, sym := range RPSymbols {
		r := simpleRet[sym][i]
		if math.IsNaN(r) {
			r = 0
		}
		held[sym] *= 1.0 + r
		totVal += held[sym]
	}
	if totVal > 1e-12 {
		for _, sym := range RPSymbols {
			held[sym] /= totVal
		}
	}
}

func (st *rpState) maybeRebalance(market AlignedMarket, cfg EngineConfig, i int, inflationShock bool) (bool, error) {
	monthStart := isMonthStart(market.Dates, i)
	if st.initialized && !monthStart {
		return false, nil
	}
	rows := ExtractReturnMatrix(market.SimpleRet, RPSymbols, i, cfg.ERCCovWindow)
	if len(rows) < 20 {
		return false, nil
	}
	cov, _ := LedoitWolfCovariance(rows)
	sol, err := SolveERC(cov, rpRiskBudgets(inflationShock))
	if err != nil {
		return false, err
	}
	target, rcMap, maxDrift := mapERCSolution(sol, st.held, st.initialized)
	if st.initialized && (!monthStart || maxDrift < cfg.ERCNoTradeBand) {
		return false, nil
	}
	st.held = target
	st.initialized = true
	st.lastRC = rcMap
	st.lastBudgets = mapBudgetSlice(sol.TargetBudgets)
	st.lastErr = sol.MaxRCErr
	return true, nil
}

func mapERCSolution(sol ERCSolution, held map[string]float64, initialized bool) (map[string]float64, map[string]float64, float64) {
	target := make(map[string]float64, len(RPSymbols))
	rcMap := make(map[string]float64, len(RPSymbols))
	maxDrift := 0.0
	for j, sym := range RPSymbols {
		target[sym] = sol.Weights[j]
		rcMap[sym] = sol.RiskContributions[j]
		if initialized {
			if d := math.Abs(target[sym] - held[sym]); d > maxDrift {
				maxDrift = d
			}
		}
	}
	return target, rcMap, maxDrift
}

func mapBudgetSlice(budgets []float64) map[string]float64 {
	bMap := make(map[string]float64, len(RPSymbols))
	for j, sym := range RPSymbols {
		bMap[sym] = budgets[j]
	}
	return bMap
}

func equalWeightRPDay(inflationShock bool) RPERCDay {
	eq := 1.0 / float64(len(RPSymbols))
	w := make(map[string]float64, len(RPSymbols))
	b := make(map[string]float64, len(RPSymbols))
	for _, sym := range RPSymbols {
		w[sym] = eq
		b[sym] = eq
	}
	return RPERCDay{
		Weights:        w,
		RiskContrib:    cloneWeightMap(b),
		TargetBudgets:  b,
		InflationShock: inflationShock,
	}
}

func rpRiskBudgets(inflationShock bool) []float64 {
	if inflationShock {
		return []float64{0.20, 0.10, 0.10, 0.30, 0.30}
	}
	return []float64{0.20, 0.20, 0.20, 0.20, 0.20}
}

func ComputeQMSectorSeries(market AlignedMarket) []QMDay {
	nDates := len(market.Dates)
	out := make([]QMDay, nDates)
	held := make(map[string]float64)
	var lastPicks []SectorPick
	lastCash := 1.0
	initialized := false
	for i := 0; i < nDates; i++ {
		rebalanced := false
		if i >= 252 && (!initialized || isMonthStart(market.Dates, i)) {
			lastPicks, held, lastCash = evaluateQMSectors(market, i)
			initialized = true
			rebalanced = true
		}
		picksCopy := append([]SectorPick(nil), lastPicks...)
		out[i] = QMDay{
			Weights:    cloneWeightMap(held),
			Picks:      picksCopy,
			CashWeight: lastCash,
			Rebalanced: rebalanced,
		}
	}
	return out
}

func evaluateQMSectors(market AlignedMarket, idx int) ([]SectorPick, map[string]float64, float64) {
	rfFactor := 1.0
	for k := idx - 251; k <= idx-21; k++ {
		rfFactor *= 1.0 + market.RfAnnual[k]/252.0
	}
	rf12_1 := rfFactor - 1.0
	candidates := make([]SectorPick, 0, len(SectorSymbols))
	for _, sym := range SectorSymbols {
		if pick, ok := buildSectorCandidate(market, sym, idx, rf12_1); ok {
			candidates = append(candidates, pick)
		}
	}
	return selectTopQMPicks(candidates)
}

func buildSectorCandidate(market AlignedMarket, sym string, idx int, rf12_1 float64) (SectorPick, bool) {
	bars := market.Bars[sym]
	pStart := bars[idx-252].AdjClose
	pEnd := bars[idx-21].AdjClose
	if pStart <= 0 || pEnd <= 0 {
		return SectorPick{}, false
	}
	ret12_1 := pEnd/pStart - 1.0
	smooth := computeSmoothness(market.SimpleRet[sym], idx-251, idx-21)
	score := -math.Abs(ret12_1) - 1.0
	if ret12_1 > 0 {
		score = ret12_1 * smooth
	}
	return SectorPick{
		Symbol:       sym,
		Ret12_1M:     ret12_1,
		Rf12_1M:      rf12_1,
		Excess12_1M:  ret12_1 - rf12_1,
		Smoothness:   smooth,
		Score:        score,
		PassedRfGate: ret12_1-rf12_1 > 0,
	}, true
}

func computeSmoothness(rets []float64, start, end int) float64 {
	posDays, negDays, totDays := 0, 0, 0
	for k := start; k <= end; k++ {
		r := rets[k]
		if math.IsNaN(r) {
			continue
		}
		totDays++
		if r > 0 {
			posDays++
		} else if r < 0 {
			negDays++
		}
	}
	if totDays == 0 {
		return 0.0
	}
	return float64(posDays-negDays) / float64(totDays)
}

func selectTopQMPicks(candidates []SectorPick) ([]SectorPick, map[string]float64, float64) {
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Score != candidates[j].Score {
			return candidates[i].Score > candidates[j].Score
		}
		return candidates[i].Symbol < candidates[j].Symbol
	})
	topN := min(3, len(candidates))
	selected := make([]SectorPick, topN)
	weights := make(map[string]float64, topN)
	allocated := 0.0
	const slot = 1.0 / 3.0
	for i := 0; i < topN; i++ {
		pick := candidates[i]
		pick.Weight = 0
		if pick.PassedRfGate {
			pick.Weight = slot
			weights[pick.Symbol] = slot
			allocated += slot
		}
		selected[i] = pick
	}
	return selected, weights, math.Max(0.0, 1.0-allocated)
}
