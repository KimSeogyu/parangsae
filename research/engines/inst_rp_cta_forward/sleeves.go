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

func ComputeRPERCSeries(market AlignedMarket, cfg EngineConfig) ([]RPERCDay, error) {
	nDates := len(market.Dates)
	out := make([]RPERCDay, nDates)
	spyRet := market.SimpleRet["SPY"]
	tltRet := market.SimpleRet["TLT"]

	held := make(map[string]float64, len(RPSymbols))
	lastRC := make(map[string]float64, len(RPSymbols))
	lastBudgets := make(map[string]float64, len(RPSymbols))
	lastErr := 0.0
	initialized := false

	for i := 0; i < nDates; i++ {
		if initialized {
			totVal := 0.0
			for _, sym := range RPSymbols {
				r := market.SimpleRet[sym][i]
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

		corrSPYTLT := RollingCorr(spyRet, tltRet, i, 60)
		inflationShock := corrSPYTLT > cfg.InflationCorrThresh

		rebalanced := false
		shouldCheck := !initialized || isMonthStart(market.Dates, i)
		if shouldCheck {
			rows := ExtractReturnMatrix(market.SimpleRet, RPSymbols, i, cfg.ERCCovWindow)
			if len(rows) >= 20 {
				cov, _ := LedoitWolfCovariance(rows)
				budgets := rpRiskBudgets(inflationShock)
				sol, err := SolveERC(cov, budgets)
				if err != nil {
					return nil, err
				}
				target := make(map[string]float64, len(RPSymbols))
				rcMap := make(map[string]float64, len(RPSymbols))
				bMap := make(map[string]float64, len(RPSymbols))
				maxDrift := 0.0
				for j, sym := range RPSymbols {
					target[sym] = sol.Weights[j]
					rcMap[sym] = sol.RiskContributions[j]
					bMap[sym] = sol.TargetBudgets[j]
					if initialized {
						d := math.Abs(target[sym] - held[sym])
						if d > maxDrift {
							maxDrift = d
						}
					}
				}
				if !initialized || (isMonthStart(market.Dates, i) && maxDrift >= cfg.ERCNoTradeBand) {
					held = target
					initialized = true
					rebalanced = true
					lastRC = rcMap
					lastBudgets = bMap
					lastErr = sol.MaxRCErr
				}
			}
		}

		if !initialized {
			eq := 1.0 / float64(len(RPSymbols))
			w := make(map[string]float64, len(RPSymbols))
			b := make(map[string]float64, len(RPSymbols))
			for _, sym := range RPSymbols {
				w[sym] = eq
				b[sym] = eq
			}
			out[i] = RPERCDay{
				Weights:        w,
				RiskContrib:    cloneWeightMap(b),
				TargetBudgets:  b,
				MaxRCErr:       0,
				InflationShock: inflationShock,
				Rebalanced:     false,
			}
			continue
		}

		out[i] = RPERCDay{
			Weights:        cloneWeightMap(held),
			RiskContrib:    cloneWeightMap(lastRC),
			TargetBudgets:  cloneWeightMap(lastBudgets),
			MaxRCErr:       lastErr,
			InflationShock: inflationShock,
			Rebalanced:     rebalanced,
		}
	}
	return out, nil
}

func rpRiskBudgets(inflationShock bool) []float64 {
	if inflationShock {
		return []float64{0.20, 0.10, 0.10, 0.30, 0.30}
	}
	return []float64{0.20, 0.20, 0.20, 0.20, 0.20}
}

type ctaStopTracker struct {
	dir     int
	extreme float64
	stopped bool
}

func computeATRSeries(bars []Bar, window int) []float64 {
	n := len(bars)
	atr := make([]float64, n)
	if n == 0 || window < 1 {
		return atr
	}
	tr := make([]float64, n)
	for i := 0; i < n; i++ {
		hl := bars[i].AdjHigh - bars[i].AdjLow
		if hl < 0 {
			hl = 0
		}
		if i == 0 || bars[i-1].AdjClose <= 0 {
			tr[i] = hl
			continue
		}
		pc := bars[i-1].AdjClose
		hc := math.Abs(bars[i].AdjHigh - pc)
		lc := math.Abs(bars[i].AdjLow - pc)
		tr[i] = math.Max(hl, math.Max(hc, lc))
	}

	sum := 0.0
	for i := 0; i < n; i++ {
		sum += tr[i]
		if i >= window {
			sum -= tr[i-window]
		}
		cnt := i + 1
		if cnt > window {
			cnt = window
		}
		atr[i] = sum / float64(cnt)
	}
	return atr
}

func signVal(v float64) float64 {
	if v > 0 {
		return 1.0
	}
	if v < 0 {
		return -1.0
	}
	return 0.0
}

func ComputeCTASymSeries(market AlignedMarket, cfg EngineConfig) []CTADay {
	nDates := len(market.Dates)
	out := make([]CTADay, nDates)

	atrMap := make(map[string][]float64, len(CTASymbols))
	postStop := make(map[string][]float64, len(CTASymbols))
	trackers := make(map[string]*ctaStopTracker, len(CTASymbols))
	for _, sym := range CTASymbols {
		atrMap[sym] = computeATRSeries(market.Bars[sym], cfg.CTAAtrWindow)
		postStop[sym] = make([]float64, nDates)
		trackers[sym] = &ctaStopTracker{}
	}

	decayWin := cfg.CTADecayWindow
	if decayWin < 1 {
		decayWin = 1
	}

	for i := 0; i < nDates; i++ {
		invVols := make(map[string]float64, len(CTASymbols))
		invVolSum := 0.0
		decayedMap := make(map[string]float64, len(CTASymbols))
		mdiSum := 0.0
		mdiCnt := 0

		for _, sym := range CTASymbols {
			bars := market.Bars[sym]
			price := bars[i].AdjClose
			atr := atrMap[sym][i]

			if i >= cfg.MDILookback && price > 0 && bars[i-cfg.MDILookback].AdjClose > 0 && atr > 1e-12 {
				mdi := math.Abs(price-bars[i-cfg.MDILookback].AdjClose) / (atr * math.Sqrt(float64(cfg.MDILookback)))
				mdiSum += mdi
				mdiCnt++
			}

			rawSig := 0.0
			if i >= 120 && price > 0 {
				p20 := bars[i-20].AdjClose
				p60 := bars[i-60].AdjClose
				p120 := bars[i-120].AdjClose
				if p20 > 0 && p60 > 0 && p120 > 0 {
					s20 := signVal(price/p20 - 1.0)
					s60 := signVal(price/p60 - 1.0)
					s120 := signVal(price/p120 - 1.0)
					rawSig = (s20 + s60 + s120) / 3.0
				}
			}

			tr := trackers[sym]
			effSig := applyTrailingStop(tr, rawSig, price, atr, cfg.CTAStopATRMult)
			postStop[sym][i] = effSig

			num := 0.0
			den := 0.0
			for k := 0; k < decayWin && i-k >= 0; k++ {
				w := float64(decayWin - k)
				num += w * postStop[sym][i-k]
				den += w
			}
			decayed := 0.0
			if den > 0 {
				decayed = num / den
			}
			decayedMap[sym] = decayed

			vol := RollingAnnualizedVol(market.SimpleRet[sym], i, cfg.CTAVolWindow)
			if vol < 0.03 {
				vol = 0.03
			}
			iv := 1.0 / vol
			invVols[sym] = iv
			invVolSum += iv
		}

		weights := make(map[string]float64, len(CTASymbols))
		gross := 0.0
		if invVolSum > 0 {
			for _, sym := range CTASymbols {
				w := decayedMap[sym] * (invVols[sym] / invVolSum)
				weights[sym] = w
				gross += math.Abs(w)
			}
		}
		if gross > 1.0 {
			scale := 1.0 / gross
			for sym := range weights {
				weights[sym] *= scale
			}
		}

		avgMDI := 0.0
		if mdiCnt > 0 {
			avgMDI = mdiSum / float64(mdiCnt)
		}

		out[i] = CTADay{
			Weights:        weights,
			DecayedSignals: decayedMap,
			MDI100:         avgMDI,
		}
	}
	return out
}

func applyTrailingStop(tr *ctaStopTracker, rawSig, price, atr, mult float64) float64 {
	if price <= 0 || rawSig == 0 {
		tr.dir = 0
		tr.extreme = 0
		tr.stopped = false
		return 0
	}
	if rawSig > 0 {
		if tr.dir != 1 {
			tr.dir = 1
			tr.extreme = price
			tr.stopped = false
			return rawSig
		}
		if tr.stopped {
			if price > tr.extreme {
				tr.extreme = price
				tr.stopped = false
				return rawSig
			}
			return 0
		}
		if price > tr.extreme {
			tr.extreme = price
		}
		if atr > 0 && price < tr.extreme-mult*atr {
			tr.stopped = true
			return 0
		}
		return rawSig
	}

	if tr.dir != -1 {
		tr.dir = -1
		tr.extreme = price
		tr.stopped = false
		return rawSig
	}
	if tr.stopped {
		if price < tr.extreme {
			tr.extreme = price
			tr.stopped = false
			return rawSig
		}
		return 0
	}
	if price < tr.extreme {
		tr.extreme = price
	}
	if atr > 0 && price > tr.extreme+mult*atr {
		tr.stopped = true
		return 0
	}
	return rawSig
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
			picks, w, cashW := evaluateQMSectors(market, i)
			held = w
			lastPicks = picks
			lastCash = cashW
			initialized = true
			rebalanced = true
		}

		picksCopy := make([]SectorPick, len(lastPicks))
		copy(picksCopy, lastPicks)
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
		bars := market.Bars[sym]
		pStart := bars[idx-252].AdjClose
		pEnd := bars[idx-21].AdjClose
		if pStart <= 0 || pEnd <= 0 {
			continue
		}
		ret12_1 := pEnd/pStart - 1.0

		posDays := 0
		negDays := 0
		totDays := 0
		for k := idx - 251; k <= idx-21; k++ {
			r := market.SimpleRet[sym][k]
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
		smooth := 0.0
		if totDays > 0 {
			smooth = float64(posDays-negDays) / float64(totDays)
		}

		score := 0.0
		if ret12_1 > 0 {
			score = ret12_1 * smooth
		} else {
			score = -math.Abs(ret12_1) - 1.0
		}

		candidates = append(candidates, SectorPick{
			Symbol:       sym,
			Ret12_1M:     ret12_1,
			Rf12_1M:      rf12_1,
			Excess12_1M:  ret12_1 - rf12_1,
			Smoothness:   smooth,
			Score:        score,
			PassedRfGate: ret12_1-rf12_1 > 0,
		})
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Score != candidates[j].Score {
			return candidates[i].Score > candidates[j].Score
		}
		return candidates[i].Symbol < candidates[j].Symbol
	})

	topN := 3
	if len(candidates) < topN {
		topN = len(candidates)
	}
	selected := make([]SectorPick, topN)
	weights := make(map[string]float64, topN)
	allocated := 0.0
	slot := 1.0 / 3.0
	for i := 0; i < topN; i++ {
		pick := candidates[i]
		if pick.PassedRfGate {
			pick.Weight = slot
			weights[pick.Symbol] = slot
			allocated += slot
		} else {
			pick.Weight = 0
		}
		selected[i] = pick
	}
	cashW := 1.0 - allocated
	if cashW < 0 {
		cashW = 0
	}
	return selected, weights, cashW
}
