package regimedetector

import (
	"fmt"
	"math"
	"sort"
)

type hysteresisTracker[T comparable] struct {
	minDwell    int
	initialized bool
	committed   T
	pending     T
	pendingDays int
}

func newHysteresisTracker[T comparable](minDwell int) *hysteresisTracker[T] {
	if minDwell < 1 {
		minDwell = 1
	}
	return &hysteresisTracker[T]{minDwell: minDwell}
}

func (h *hysteresisTracker[T]) Update(raw T) T {
	if !h.initialized {
		h.initialized = true
		h.committed = raw
		h.pending = raw
		h.pendingDays = 0
		return h.committed
	}
	if raw == h.committed {
		h.pending = raw
		h.pendingDays = 0
		return h.committed
	}
	if raw == h.pending {
		h.pendingDays++
	} else {
		h.pending = raw
		h.pendingDays = 1
	}
	if h.pendingDays >= h.minDwell {
		h.committed = raw
		h.pendingDays = 0
	}
	return h.committed
}

type hamiltonVolFilter struct {
	p00            float64
	p11            float64
	lowMult        float64
	highMult       float64
	initialSigma   float64
	sigmaFloor     float64
	sigmaCeiling   float64
	baselineWindow int
	alphaHigh      float64
	pastReturns    []float64
}

func newHamiltonVolFilter(cfg Config) *hamiltonVolFilter {
	p01 := 1.0 - cfg.HamiltonP00
	p10 := 1.0 - cfg.HamiltonP11
	stationaryHigh := p01 / (p01 + p10)
	return &hamiltonVolFilter{
		p00:            cfg.HamiltonP00,
		p11:            cfg.HamiltonP11,
		lowMult:        cfg.HamiltonLowSigmaMult,
		highMult:       cfg.HamiltonHighSigmaMult,
		initialSigma:   cfg.HamiltonInitialDailySigma,
		sigmaFloor:     cfg.HamiltonSigmaFloor,
		sigmaCeiling:   cfg.HamiltonSigmaCeiling,
		baselineWindow: cfg.HamiltonBaselineWindow,
		alphaHigh:      stationaryHigh,
		pastReturns:    make([]float64, 0, cfg.HamiltonBaselineWindow+1),
	}
}

func (f *hamiltonVolFilter) causalBaselineSigma() float64 {
	n := len(f.pastReturns)
	if n < 20 {
		return f.initialSigma
	}
	start := 0
	if n > f.baselineWindow {
		start = n - f.baselineWindow
	}
	window := f.pastReturns[start:n]
	absVals := make([]float64, len(window))
	for i, r := range window {
		absVals[i] = math.Abs(r)
	}
	sort.Float64s(absVals)
	mid := len(absVals) / 2
	med := absVals[mid]
	if len(absVals)%2 == 0 {
		med = 0.5 * (absVals[mid-1] + absVals[mid])
	}
	robustSigma := med / 0.67448975
	if robustSigma < f.sigmaFloor {
		return f.sigmaFloor
	}
	if robustSigma > f.sigmaCeiling {
		return f.sigmaCeiling
	}
	return robustSigma
}

func (f *hamiltonVolFilter) Update(ret float64) float64 {
	baseSigma := f.causalBaselineSigma()
	sigma0 := baseSigma * f.lowMult
	sigma1 := baseSigma * f.highMult

	p0Pred := (1.0-f.alphaHigh)*f.p00 + f.alphaHigh*(1.0-f.p11)
	p1Pred := (1.0-f.alphaHigh)*(1.0-f.p00) + f.alphaHigh*f.p11

	logL0 := gaussianZeroMeanLogPDF(ret, sigma0)
	logL1 := gaussianZeroMeanLogPDF(ret, sigma1)

	logNum0 := math.Log(math.Max(p0Pred, 1e-15)) + logL0
	logNum1 := math.Log(math.Max(p1Pred, 1e-15)) + logL1
	maxLog := math.Max(logNum0, logNum1)

	w0 := math.Exp(logNum0 - maxLog)
	w1 := math.Exp(logNum1 - maxLog)
	f.alphaHigh = clamp01(w1 / (w0 + w1))

	f.pastReturns = append(f.pastReturns, ret)
	return f.alphaHigh
}

func gaussianZeroMeanLogPDF(x, sigma float64) float64 {
	if sigma <= 1e-12 {
		sigma = 1e-12
	}
	z := x / sigma
	return -0.5*math.Log(2.0*math.Pi) - math.Log(sigma) - 0.5*z*z
}

type regimeSeries struct {
	dates       []string
	spyPrices   []float64
	vixLevels   []float64
	vix3mLevels []float64
	btcPrices   []float64
	spyRet      []float64
	tltRet      []float64
	btcRet      []float64
	funding     map[string][]FundingPoint
	liveBasis   map[string]LiveBasisPoint
}

type regimeState struct {
	cfg           Config
	series        regimeSeries
	fundingCursor map[string]int
	ham           *hamiltonVolFilter
	volHyst       *hysteresisTracker[VolRegime]
	trendHyst     *hysteresisTracker[TrendRegime]
	corrHyst      *hysteresisTracker[CorrRegime]
	carryHyst     *hysteresisTracker[CarryRegime]
}

func newRegimeState(data MarketData, cfg Config, spyBars []DailyBar) *regimeState {
	dates := make([]string, len(spyBars))
	for i, b := range spyBars {
		dates[i] = b.Date
	}
	spyPrices := extractTotalReturnPrices(spyBars)
	tltPrices := alignPricesCausal(dates, sortBarsCopy(data.Bars["TLT"]), true)
	btcPrices := alignPricesCausal(dates, sortBarsCopy(data.Bars["BTC-USD"]), true)

	sortedFunding := make(map[string][]FundingPoint, len(cfg.FundingSymbols))
	fundingCursor := make(map[string]int, len(cfg.FundingSymbols))
	for _, sym := range cfg.FundingSymbols {
		sortedFunding[sym] = sortFundingCopy(data.Funding[sym])
		fundingCursor[sym] = 0
	}

	return &regimeState{
		cfg: cfg,
		series: regimeSeries{
			dates:       dates,
			spyPrices:   spyPrices,
			vixLevels:   alignPricesCausal(dates, sortBarsCopy(data.Bars["^VIX"]), false),
			vix3mLevels: alignPricesCausal(dates, sortBarsCopy(data.Bars["^VIX3M"]), false),
			btcPrices:   btcPrices,
			spyRet:      computeSimpleReturns(spyPrices),
			tltRet:      computeSimpleReturns(tltPrices),
			btcRet:      computeSimpleReturns(btcPrices),
			funding:     sortedFunding,
			liveBasis:   data.LiveBasis,
		},
		fundingCursor: fundingCursor,
		ham:           newHamiltonVolFilter(cfg),
		volHyst:       newHysteresisTracker[VolRegime](cfg.MinDwellDays),
		trendHyst:     newHysteresisTracker[TrendRegime](cfg.MinDwellDays),
		corrHyst:      newHysteresisTracker[CorrRegime](cfg.MinDwellDays),
		carryHyst:     newHysteresisTracker[CarryRegime](cfg.MinDwellDays),
	}
}

type volAxisResult struct {
	state      VolRegime
	raw        VolRegime
	crisisProb float64
	hamProb    float64
	rv20       float64
	rv120      float64
	volRatio   float64
	vix        float64
	vix3m      float64
	vixSlope   float64
}

func (s *regimeState) evalVolAxis(i int) volAxisResult {
	hamProb := s.ham.alphaHigh
	if i > 0 {
		hamProb = s.ham.Update(s.series.spyRet[i])
	}
	rv20 := rollingAnnualizedVol(s.series.spyRet, i, s.cfg.RVShortWindow)
	rv120 := rollingAnnualizedVol(s.series.spyRet, i, s.cfg.RVLongWindow)
	volRatio := 1.0
	if rv120 > 1e-9 && rv20 > 0 {
		volRatio = rv20 / rv120
	}
	vix, vix3m := s.series.vixLevels[i], s.series.vix3mLevels[i]
	vixSlope := 0.90
	if vix > 0 && vix3m > 0 {
		vixSlope = vix / vix3m
	}
	crisisProb := computeCrisisProb(hamProb, vix, vixSlope, volRatio)
	rawVol := classifyVolRegime(volSignals{crisisProb: crisisProb, hamProb: hamProb, vix: vix, vixSlope: vixSlope, volRatio: volRatio})
	return volAxisResult{
		state: s.volHyst.Update(rawVol), raw: rawVol, crisisProb: crisisProb,
		hamProb: hamProb, rv20: rv20, rv120: rv120, volRatio: volRatio,
		vix: vix, vix3m: vix3m, vixSlope: vixSlope,
	}
}

func (s *regimeState) step(i int) RegimePoint {
	date := s.series.dates[i]
	va := s.evalVolAxis(i)

	ts := trendSignals{
		er20:   kaufmanER(s.series.spyPrices, i, s.cfg.ERShortWindow),
		er60:   kaufmanER(s.series.spyPrices, i, s.cfg.ERLongWindow),
		ret20:  trailingReturn(s.series.spyPrices, i, 20),
		ret60:  trailingReturn(s.series.spyPrices, i, 60),
		ret120: trailingReturn(s.series.spyPrices, i, 120),
		dd252:  trailingDrawdown(s.series.spyPrices, i, s.cfg.DrawdownWindow),
	}
	rawTrend := classifyTrendRegime(ts)
	trendState := s.trendHyst.Update(rawTrend)

	corrSPYTLT := rollingCorrelation(s.series.spyRet, s.series.tltRet, i, s.cfg.CorrWindow)
	corrSPYBTC := rollingCorrelation(s.series.spyRet, s.series.btcRet, i, s.cfg.CorrWindow)
	rawCorr := classifyCorrRegime(corrSPYTLT, corrSPYBTC, s.cfg)
	corrState := s.corrHyst.Update(rawCorr)

	fm, hasCarry := causalFundingMetrics(s.series.funding, s.fundingCursor, s.cfg.FundingSymbols, endOfDayUTCMS(date))
	hasLiveBasis, avgBasisBps := false, 0.0
	if i == len(s.series.dates)-1 && len(s.series.liveBasis) > 0 {
		avgBasisBps, hasLiveBasis = averageLiveBasisBps(s.series.liveBasis, s.cfg.FundingSymbols)
	}
	rawCarry := classifyCarryRegime(carrySignals{hasCarry: hasCarry, f7APR: fm.f7APR, f30APR: fm.f30APR, hasLiveBasis: hasLiveBasis, avgBasisBps: avgBasisBps}, s.cfg)
	carryState := CarryUnavailable
	if hasCarry {
		carryState = s.carryHyst.Update(rawCarry)
	}

	weights := RecommendWeights(RegimeSignals{Vol: va.state, Trend: trendState, Corr: corrState, Carry: carryState, CrisisProb: va.crisisProb})
	return RegimePoint{
		Date: date, VolState: va.state, RawVolState: va.raw, CrisisProb: va.crisisProb,
		HamiltonHighVolProb: va.hamProb, RV20: va.rv20, RV120: va.rv120, VolRatio: va.volRatio,
		VIX: va.vix, VIX3M: va.vix3m, VIXTermSlope: va.vixSlope, TrendState: trendState,
		RawTrendState: rawTrend, SPY_ER20: ts.er20, SPY_ER60: ts.er60, SPY_Ret20: ts.ret20,
		SPY_Ret60: ts.ret60, SPY_Ret120: ts.ret120, SPY_DD252: ts.dd252,
		BTC_ER20:  kaufmanER(s.series.btcPrices, i, s.cfg.ERShortWindow),
		BTC_DD252: trailingDrawdown(s.series.btcPrices, i, s.cfg.DrawdownWindow),
		CorrState: corrState, RawCorrState: rawCorr, CorrSPYTLT60: corrSPYTLT, CorrSPYBTC60: corrSPYBTC,
		CarryState: carryState, RawCarryState: rawCarry, CarryAvailable: hasCarry,
		Funding7dAPRPct: fm.f7APR, Funding30dAPRPct: fm.f30APR,
		HasLiveBasis: hasLiveBasis, AvgBasisBps: avgBasisBps, ActiveFundingSymbols: fm.activeSyms,
		RecommendedWeights: weights,
	}
}

func ComputeRegimes(data MarketData, cfg Config) ([]RegimePoint, error) {
	spyRaw := data.Bars["SPY"]
	if len(spyRaw) < 2 {
		return nil, fmt.Errorf("insufficient SPY bars: need >= 2, got %d", len(spyRaw))
	}
	state := newRegimeState(data, cfg, sortBarsCopy(spyRaw))
	out := make([]RegimePoint, len(state.series.dates))
	for i := range state.series.dates {
		out[i] = state.step(i)
	}
	return out, nil
}
