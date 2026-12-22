package instrpcta

import "math"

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
	tr := computeTrueRanges(bars)
	sum := 0.0
	for i := 0; i < n; i++ {
		sum += tr[i]
		if i >= window {
			sum -= tr[i-window]
		}
		atr[i] = sum / float64(min(i+1, window))
	}
	return atr
}

func computeTrueRanges(bars []Bar) []float64 {
	tr := make([]float64, len(bars))
	for i, b := range bars {
		hl := math.Max(b.AdjHigh-b.AdjLow, 0)
		if i == 0 || bars[i-1].AdjClose <= 0 {
			tr[i] = hl
			continue
		}
		pc := bars[i-1].AdjClose
		tr[i] = math.Max(hl, math.Max(math.Abs(b.AdjHigh-pc), math.Abs(b.AdjLow-pc)))
	}
	return tr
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

type ctaWorkState struct {
	market   AlignedMarket
	cfg      EngineConfig
	decayWin int
	atrMap   map[string][]float64
	postStop map[string][]float64
	trackers map[string]*ctaStopTracker
}

func ComputeCTASymSeries(market AlignedMarket, cfg EngineConfig) []CTADay {
	nDates := len(market.Dates)
	ws := newCTAWorkState(market, cfg, nDates)
	out := make([]CTADay, nDates)
	for i := 0; i < nDates; i++ {
		out[i] = ws.stepDay(i)
	}
	return out
}

func newCTAWorkState(market AlignedMarket, cfg EngineConfig, nDates int) *ctaWorkState {
	atrMap := make(map[string][]float64, len(CTASymbols))
	postStop := make(map[string][]float64, len(CTASymbols))
	trackers := make(map[string]*ctaStopTracker, len(CTASymbols))
	for _, sym := range CTASymbols {
		atrMap[sym] = computeATRSeries(market.Bars[sym], cfg.CTAAtrWindow)
		postStop[sym] = make([]float64, nDates)
		trackers[sym] = &ctaStopTracker{}
	}
	return &ctaWorkState{
		market:   market,
		cfg:      cfg,
		decayWin: max(cfg.CTADecayWindow, 1),
		atrMap:   atrMap,
		postStop: postStop,
		trackers: trackers,
	}
}

type ctaSymbolStep struct {
	mdi     float64
	hasMDI  bool
	decayed float64
	invVol  float64
}

func (ws *ctaWorkState) stepDay(i int) CTADay {
	invVols := make(map[string]float64, len(CTASymbols))
	decayedMap := make(map[string]float64, len(CTASymbols))
	invVolSum, mdiSum, mdiCnt := 0.0, 0.0, 0
	for _, sym := range CTASymbols {
		st := ws.stepSymbol(sym, i)
		if st.hasMDI {
			mdiSum += st.mdi
			mdiCnt++
		}
		decayedMap[sym] = st.decayed
		invVols[sym] = st.invVol
		invVolSum += st.invVol
	}
	avgMDI := 0.0
	if mdiCnt > 0 {
		avgMDI = mdiSum / float64(mdiCnt)
	}
	return CTADay{
		Weights:        normalizeCTAWeights(decayedMap, invVols, invVolSum),
		DecayedSignals: decayedMap,
		MDI100:         avgMDI,
	}
}

func (ws *ctaWorkState) stepSymbol(sym string, i int) ctaSymbolStep {
	bars := ws.market.Bars[sym]
	price := bars[i].AdjClose
	atr := ws.atrMap[sym][i]
	mdi, hasMDI := computeMDI(bars, i, ws.cfg.MDILookback, atr)
	rawSig := computeRawCTASignal(bars, i)
	ws.postStop[sym][i] = applyTrailingStop(ws.trackers[sym], trailingStopInput{
		rawSig: rawSig,
		price:  price,
		atr:    atr,
		mult:   ws.cfg.CTAStopATRMult,
	})
	decayed := computeDecayedSignal(ws.postStop[sym], i, ws.decayWin)
	vol := math.Max(RollingAnnualizedVol(ws.market.SimpleRet[sym], i, ws.cfg.CTAVolWindow), 0.03)
	return ctaSymbolStep{mdi: mdi, hasMDI: hasMDI, decayed: decayed, invVol: 1.0 / vol}
}

func computeMDI(bars []Bar, i, lookback int, atr float64) (float64, bool) {
	if i < lookback || atr <= 1e-12 {
		return 0.0, false
	}
	price := bars[i].AdjClose
	prev := bars[i-lookback].AdjClose
	if price <= 0 || prev <= 0 {
		return 0.0, false
	}
	return math.Abs(price-prev) / (atr * math.Sqrt(float64(lookback))), true
}

func computeRawCTASignal(bars []Bar, i int) float64 {
	if i < 120 {
		return 0.0
	}
	price := bars[i].AdjClose
	p20 := bars[i-20].AdjClose
	p60 := bars[i-60].AdjClose
	p120 := bars[i-120].AdjClose
	if price <= 0 || p20 <= 0 || p60 <= 0 || p120 <= 0 {
		return 0.0
	}
	return (signVal(price/p20-1.0) + signVal(price/p60-1.0) + signVal(price/p120-1.0)) / 3.0
}

func computeDecayedSignal(series []float64, i, decayWin int) float64 {
	num, den := 0.0, 0.0
	for k := 0; k < decayWin && i-k >= 0; k++ {
		w := float64(decayWin - k)
		num += w * series[i-k]
		den += w
	}
	if den <= 0 {
		return 0.0
	}
	return num / den
}

func normalizeCTAWeights(decayedMap, invVols map[string]float64, invVolSum float64) map[string]float64 {
	weights := make(map[string]float64, len(CTASymbols))
	if invVolSum <= 0 {
		return weights
	}
	gross := 0.0
	for _, sym := range CTASymbols {
		w := decayedMap[sym] * (invVols[sym] / invVolSum)
		weights[sym] = w
		gross += math.Abs(w)
	}
	if gross > 1.0 {
		scale := 1.0 / gross
		for sym := range weights {
			weights[sym] *= scale
		}
	}
	return weights
}

type trailingStopInput struct {
	rawSig float64
	price  float64
	atr    float64
	mult   float64
}

func applyTrailingStop(tr *ctaStopTracker, in trailingStopInput) float64 {
	if in.price <= 0 || in.rawSig == 0 {
		*tr = ctaStopTracker{}
		return 0
	}
	dir := 1
	if in.rawSig < 0 {
		dir = -1
	}
	if tr.dir != dir {
		*tr = ctaStopTracker{dir: dir, extreme: in.price}
		return in.rawSig
	}
	dirF := float64(dir)
	newExtreme := (in.price - tr.extreme) * dirF
	if tr.stopped {
		if newExtreme > 0 {
			tr.extreme = in.price
			tr.stopped = false
			return in.rawSig
		}
		return 0
	}
	if newExtreme > 0 {
		tr.extreme = in.price
	}
	if in.atr > 0 && (tr.extreme-in.price)*dirF > in.mult*in.atr {
		tr.stopped = true
		return 0
	}
	return in.rawSig
}
