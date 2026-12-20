package regimedetector

import (
	"fmt"
	"math"
	"sort"
	"time"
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
	var med float64
	if len(absVals)%2 == 1 {
		med = absVals[mid]
	} else {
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

func ComputeRegimes(data MarketData, cfg Config) ([]RegimePoint, error) {
	spyRaw := data.Bars["SPY"]
	if len(spyRaw) < 2 {
		return nil, fmt.Errorf("insufficient SPY bars: need >= 2, got %d", len(spyRaw))
	}
	spyBars := sortBarsCopy(spyRaw)
	dates := make([]string, len(spyBars))
	for i, b := range spyBars {
		dates[i] = b.Date
	}

	spyPrices := extractTotalReturnPrices(spyBars)
	tltPrices := alignPricesCausal(dates, sortBarsCopy(data.Bars["TLT"]), true)
	vixLevels := alignPricesCausal(dates, sortBarsCopy(data.Bars["^VIX"]), false)
	vix3mLevels := alignPricesCausal(dates, sortBarsCopy(data.Bars["^VIX3M"]), false)
	btcPrices := alignPricesCausal(dates, sortBarsCopy(data.Bars["BTC-USD"]), true)

	spyRet := computeSimpleReturns(spyPrices)
	tltRet := computeSimpleReturns(tltPrices)
	btcRet := computeSimpleReturns(btcPrices)

	sortedFunding := make(map[string][]FundingPoint, len(cfg.FundingSymbols))
	fundingCursor := make(map[string]int, len(cfg.FundingSymbols))
	for _, sym := range cfg.FundingSymbols {
		sortedFunding[sym] = sortFundingCopy(data.Funding[sym])
		fundingCursor[sym] = 0
	}

	ham := newHamiltonVolFilter(cfg)
	volHyst := newHysteresisTracker[VolRegime](cfg.MinDwellDays)
	trendHyst := newHysteresisTracker[TrendRegime](cfg.MinDwellDays)
	corrHyst := newHysteresisTracker[CorrRegime](cfg.MinDwellDays)
	carryHyst := newHysteresisTracker[CarryRegime](cfg.MinDwellDays)

	out := make([]RegimePoint, len(dates))
	lastIdx := len(dates) - 1

	for i, date := range dates {
		var hamProb float64
		if i == 0 {
			hamProb = ham.alphaHigh
		} else {
			hamProb = ham.Update(spyRet[i])
		}

		rv20 := rollingAnnualizedVol(spyRet, i, cfg.RVShortWindow)
		rv120 := rollingAnnualizedVol(spyRet, i, cfg.RVLongWindow)
		volRatio := 1.0
		if rv120 > 1e-9 && rv20 > 0 {
			volRatio = rv20 / rv120
		}

		vix := vixLevels[i]
		vix3m := vix3mLevels[i]
		vixSlope := 0.90
		if vix > 0 && vix3m > 0 {
			vixSlope = vix / vix3m
		}

		crisisProb := computeCrisisProb(hamProb, vix, vixSlope, volRatio)
		rawVol := classifyVolRegime(crisisProb, hamProb, vix, vixSlope, volRatio)
		volState := volHyst.Update(rawVol)

		spyER20 := kaufmanER(spyPrices, i, cfg.ERShortWindow)
		spyER60 := kaufmanER(spyPrices, i, cfg.ERLongWindow)
		spyRet20 := trailingReturn(spyPrices, i, 20)
		spyRet60 := trailingReturn(spyPrices, i, 60)
		spyRet120 := trailingReturn(spyPrices, i, 120)
		spyDD252 := trailingDrawdown(spyPrices, i, cfg.DrawdownWindow)

		btcER20 := kaufmanER(btcPrices, i, cfg.ERShortWindow)
		btcDD252 := trailingDrawdown(btcPrices, i, cfg.DrawdownWindow)

		rawTrend := classifyTrendRegime(spyER20, spyER60, spyRet20, spyRet60, spyRet120, spyDD252)
		trendState := trendHyst.Update(rawTrend)

		corrSPYTLT := rollingCorrelation(spyRet, tltRet, i, cfg.CorrWindow)
		corrSPYBTC := rollingCorrelation(spyRet, btcRet, i, cfg.CorrWindow)
		rawCorr := classifyCorrRegime(corrSPYTLT, corrSPYBTC, cfg)
		corrState := corrHyst.Update(rawCorr)

		endMS := endOfDayUTCMS(date)
		f7, f30, activeSyms, hasCarry := causalFundingMetrics(sortedFunding, fundingCursor, cfg.FundingSymbols, endMS)

		hasLiveBasis := false
		avgBasisBps := 0.0
		if i == lastIdx && len(data.LiveBasis) > 0 {
			avgBasisBps, hasLiveBasis = averageLiveBasisBps(data.LiveBasis, cfg.FundingSymbols)
		}

		rawCarry := classifyCarryRegime(hasCarry, f7, f30, hasLiveBasis, avgBasisBps, cfg)
		carryState := CarryUnavailable
		if hasCarry {
			carryState = carryHyst.Update(rawCarry)
		}

		weights := RecommendWeights(volState, trendState, corrState, carryState, crisisProb)

		out[i] = RegimePoint{
			Date:                 date,
			VolState:             volState,
			RawVolState:          rawVol,
			CrisisProb:           crisisProb,
			HamiltonHighVolProb:  hamProb,
			RV20:                 rv20,
			RV120:                rv120,
			VolRatio:             volRatio,
			VIX:                  vix,
			VIX3M:                vix3m,
			VIXTermSlope:         vixSlope,
			TrendState:           trendState,
			RawTrendState:        rawTrend,
			SPY_ER20:             spyER20,
			SPY_ER60:             spyER60,
			SPY_Ret20:            spyRet20,
			SPY_Ret60:            spyRet60,
			SPY_Ret120:           spyRet120,
			SPY_DD252:            spyDD252,
			BTC_ER20:             btcER20,
			BTC_DD252:            btcDD252,
			CorrState:            corrState,
			RawCorrState:         rawCorr,
			CorrSPYTLT60:         corrSPYTLT,
			CorrSPYBTC60:         corrSPYBTC,
			CarryState:           carryState,
			RawCarryState:        rawCarry,
			CarryAvailable:       hasCarry,
			Funding7dAPRPct:      f7,
			Funding30dAPRPct:     f30,
			HasLiveBasis:         hasLiveBasis,
			AvgBasisBps:          avgBasisBps,
			ActiveFundingSymbols: activeSyms,
			RecommendedWeights:   weights,
		}
	}

	return out, nil
}

func computeCrisisProb(hamProb, vix, vixSlope, volRatio float64) float64 {
	sHam := clamp01(hamProb)
	sVix := 0.0
	if vix > 0 {
		sVix = clamp01((vix - 16.0) / 20.0)
	}
	sSlope := clamp01((vixSlope - 0.88) / 0.22)
	sRatio := clamp01((volRatio - 0.90) / 0.85)
	return clamp01(0.35*sHam + 0.25*sVix + 0.25*sSlope + 0.15*sRatio)
}

func classifyVolRegime(crisisProb, hamProb, vix, vixSlope, volRatio float64) VolRegime {
	if crisisProb >= 0.60 || (vix >= 28.0 && vixSlope >= 1.00) || (vixSlope >= 1.04 && hamProb >= 0.70) {
		return VolCrisis
	}
	if crisisProb >= 0.30 || vix >= 20.0 || volRatio >= 1.25 || hamProb >= 0.50 {
		return VolElevated
	}
	return VolCalm
}

func classifyTrendRegime(er20, er60, ret20, ret60, ret120, dd252 float64) TrendRegime {
	posCount := 0
	negCount := 0
	for _, r := range []float64{ret20, ret60, ret120} {
		if r > 0 {
			posCount++
		} else if r < 0 {
			negCount++
		}
	}
	if (negCount >= 2 && (dd252 <= -0.08 || (er20 >= 0.25 && ret20 < -0.02) || (er60 >= 0.20 && ret60 < -0.04))) || (dd252 <= -0.15 && ret60 < 0) {
		return TrendDown
	}
	if posCount >= 2 && (er20 >= 0.25 || er60 >= 0.20) && dd252 > -0.08 && ret60 > 0.01 {
		return TrendUp
	}
	return ChopMR
}

func classifyCorrRegime(corrSPYTLT, corrSPYBTC float64, cfg Config) CorrRegime {
	if corrSPYTLT > cfg.InflationCorrThreshold {
		return CorrInflationShock
	}
	if corrSPYBTC > cfg.RiskOffBTCStockThreshold {
		return CorrRiskOffConvergence
	}
	return CorrDiversified
}

func classifyCarryRegime(hasCarry bool, f7APR, f30APR float64, hasLiveBasis bool, avgBasisBps float64, cfg Config) CarryRegime {
	if !hasCarry {
		return CarryUnavailable
	}
	if hasLiveBasis && avgBasisBps < 0.0 {
		return CarryCompressed
	}
	if f7APR < 0.0 {
		return CarryCompressed
	}
	blended := 0.5*f7APR + 0.5*f30APR
	if blended >= cfg.CarryRichAPRPct {
		return CarryRich
	}
	if blended < cfg.CarryNeutralFloorAPRPct {
		return CarryCompressed
	}
	return CarryNeutral
}

func RecommendWeights(vol VolRegime, trend TrendRegime, corr CorrRegime, carry CarryRegime, crisisProb float64) SleeveWeights {
	w := SleeveWeights{
		EquityTrend:    0.35,
		BondDuration:   0.25,
		GoldCommodity:  0.15,
		CryptoMomentum: 0.10,
		CryptoCarry:    0.10,
		CashDefensive:  0.05,
	}

	switch trend {
	case TrendUp:
		w.EquityTrend += 0.10
		w.CryptoMomentum += 0.05
	case TrendDown:
		w.EquityTrend = 0.05
		w.CryptoMomentum = 0.00
		w.CashDefensive += 0.25
		w.GoldCommodity += 0.05
	case ChopMR:
		w.EquityTrend -= 0.10
		w.CryptoMomentum -= 0.05
		w.CashDefensive += 0.10
	}

	switch corr {
	case CorrInflationShock:
		w.BondDuration = 0.05
		w.GoldCommodity += 0.15
		w.CashDefensive += 0.10
	case CorrRiskOffConvergence:
		w.CryptoMomentum *= 0.40
		w.CashDefensive += 0.05
	}

	switch carry {
	case CarryRich:
		w.CryptoCarry = 0.20
	case CarryNeutral:
		w.CryptoCarry = 0.10
	case CarryCompressed, CarryUnavailable:
		w.CryptoCarry = 0.00
	}

	switch vol {
	case VolElevated:
		w.EquityTrend *= 0.70
		w.CryptoMomentum *= 0.50
		w.CashDefensive += 0.15
	case VolCrisis:
		w.EquityTrend = 0.00
		w.CryptoMomentum = 0.00
		w.CryptoCarry *= 0.25
		w.GoldCommodity += 0.10
		w.CashDefensive += 0.40
	}

	stressTilt := clamp01(crisisProb) * 0.20
	w.CashDefensive += stressTilt

	return normalizeWeights(w)
}

func normalizeWeights(w SleeveWeights) SleeveWeights {
	w.EquityTrend = math.Max(0, w.EquityTrend)
	w.BondDuration = math.Max(0, w.BondDuration)
	w.GoldCommodity = math.Max(0, w.GoldCommodity)
	w.CryptoMomentum = math.Max(0, w.CryptoMomentum)
	w.CryptoCarry = math.Max(0, w.CryptoCarry)
	w.CashDefensive = math.Max(0, w.CashDefensive)

	sum := w.EquityTrend + w.BondDuration + w.GoldCommodity + w.CryptoMomentum + w.CryptoCarry + w.CashDefensive
	if sum <= 1e-12 {
		return SleeveWeights{CashDefensive: 1.0}
	}
	w.EquityTrend /= sum
	w.BondDuration /= sum
	w.GoldCommodity /= sum
	w.CryptoMomentum /= sum
	w.CryptoCarry /= sum
	w.CashDefensive /= sum
	return w
}

func sortBarsCopy(bars []DailyBar) []DailyBar {
	if len(bars) == 0 {
		return nil
	}
	cp := make([]DailyBar, len(bars))
	copy(cp, bars)
	sort.Slice(cp, func(i, j int) bool {
		return cp[i].Date < cp[j].Date
	})
	dedup := cp[:0]
	for _, b := range cp {
		if len(dedup) > 0 && dedup[len(dedup)-1].Date == b.Date {
			dedup[len(dedup)-1] = b
			continue
		}
		dedup = append(dedup, b)
	}
	return dedup
}

func sortFundingCopy(pts []FundingPoint) []FundingPoint {
	if len(pts) == 0 {
		return nil
	}
	cp := make([]FundingPoint, len(pts))
	copy(cp, pts)
	sort.Slice(cp, func(i, j int) bool {
		return cp[i].TimeMS < cp[j].TimeMS
	})
	dedup := cp[:0]
	for _, p := range cp {
		if len(dedup) > 0 && dedup[len(dedup)-1].TimeMS == p.TimeMS {
			dedup[len(dedup)-1] = p
			continue
		}
		dedup = append(dedup, p)
	}
	return dedup
}

func extractTotalReturnPrices(bars []DailyBar) []float64 {
	prices := make([]float64, len(bars))
	for i, b := range bars {
		if b.AdjClose > 0 {
			prices[i] = b.AdjClose
		} else {
			prices[i] = b.Close
		}
	}
	return prices
}

func alignPricesCausal(masterDates []string, bars []DailyBar, useAdjClose bool) []float64 {
	out := make([]float64, len(masterDates))
	if len(bars) == 0 {
		return out
	}
	j := 0
	lastPrice := 0.0
	for i, d := range masterDates {
		for j < len(bars) && bars[j].Date <= d {
			p := bars[j].Close
			if useAdjClose && bars[j].AdjClose > 0 {
				p = bars[j].AdjClose
			}
			if p > 0 {
				lastPrice = p
			}
			j++
		}
		out[i] = lastPrice
	}
	return out
}

func computeSimpleReturns(prices []float64) []float64 {
	ret := make([]float64, len(prices))
	for i := 1; i < len(prices); i++ {
		if prices[i-1] > 0 && prices[i] > 0 {
			ret[i] = prices[i]/prices[i-1] - 1.0
		} else {
			ret[i] = math.NaN()
		}
	}
	if len(ret) > 0 {
		ret[0] = math.NaN()
	}
	return ret
}

func rollingAnnualizedVol(ret []float64, idx, window int) float64 {
	start := idx - window + 1
	if start < 1 {
		start = 1
	}
	var vals []float64
	for k := start; k <= idx; k++ {
		if !math.IsNaN(ret[k]) {
			vals = append(vals, ret[k])
		}
	}
	if len(vals) < 2 {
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
	variance := sumSq / float64(len(vals)-1)
	return math.Sqrt(variance) * math.Sqrt(252.0)
}

func kaufmanER(prices []float64, idx, window int) float64 {
	if idx < window || prices[idx] <= 0 || prices[idx-window] <= 0 {
		return 0
	}
	change := math.Abs(prices[idx] - prices[idx-window])
	volatility := 0.0
	for k := idx - window + 1; k <= idx; k++ {
		if prices[k] <= 0 || prices[k-1] <= 0 {
			return 0
		}
		volatility += math.Abs(prices[k] - prices[k-1])
	}
	if volatility <= 1e-12 {
		return 0
	}
	return clamp01(change / volatility)
}

func trailingReturn(prices []float64, idx, window int) float64 {
	if idx < window || prices[idx] <= 0 || prices[idx-window] <= 0 {
		return 0
	}
	return prices[idx]/prices[idx-window] - 1.0
}

func trailingDrawdown(prices []float64, idx, window int) float64 {
	if prices[idx] <= 0 {
		return 0
	}
	start := idx - window + 1
	if start < 0 {
		start = 0
	}
	peak := 0.0
	for k := start; k <= idx; k++ {
		if prices[k] > peak {
			peak = prices[k]
		}
	}
	if peak <= 0 {
		return 0
	}
	return prices[idx]/peak - 1.0
}

func rollingCorrelation(x, y []float64, idx, window int) float64 {
	start := idx - window + 1
	if start < 1 {
		start = 1
	}
	var xs, ys []float64
	for k := start; k <= idx; k++ {
		if !math.IsNaN(x[k]) && !math.IsNaN(y[k]) {
			xs = append(xs, x[k])
			ys = append(ys, y[k])
		}
	}
	n := len(xs)
	if n < 20 {
		return 0
	}
	var mx, my float64
	for i := 0; i < n; i++ {
		mx += xs[i]
		my += ys[i]
	}
	mx /= float64(n)
	my /= float64(n)

	var cov, vx, vy float64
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

func endOfDayUTCMS(date string) int64 {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return 0
	}
	return t.UTC().Add(24*time.Hour - time.Millisecond).UnixMilli()
}

func causalFundingMetrics(sortedFunding map[string][]FundingPoint, cursors map[string]int, symbols []string, endMS int64) (float64, float64, int, bool) {
	const msPerDay int64 = 24 * 60 * 60 * 1000
	const annualizeFactor = 3.0 * 365.0 * 100.0
	start7MS := endMS - 7*msPerDay
	start30MS := endMS - 30*msPerDay

	sum7 := 0.0
	sum30 := 0.0
	active := 0

	for _, sym := range symbols {
		pts := sortedFunding[sym]
		c := cursors[sym]
		for c < len(pts) && pts[c].TimeMS <= endMS {
			c++
		}
		cursors[sym] = c

		var s7, s30 float64
		var n7, n30 int
		for k := c - 1; k >= 0; k-- {
			ts := pts[k].TimeMS
			if ts <= start30MS {
				break
			}
			s30 += pts[k].Rate
			n30++
			if ts > start7MS {
				s7 += pts[k].Rate
				n7++
			}
		}
		if n7 >= 3 && n30 >= 3 {
			sum7 += (s7 / float64(n7)) * annualizeFactor
			sum30 += (s30 / float64(n30)) * annualizeFactor
			active++
		}
	}
	if active == 0 {
		return 0, 0, 0, false
	}
	return sum7 / float64(active), sum30 / float64(active), active, true
}

func averageLiveBasisBps(liveBasis map[string]LiveBasisPoint, symbols []string) (float64, bool) {
	sum := 0.0
	cnt := 0
	for _, sym := range symbols {
		if bp, ok := liveBasis[sym]; ok && bp.IndexPrice > 0 {
			sum += bp.BasisBps
			cnt++
		}
	}
	if cnt == 0 {
		return 0, false
	}
	return sum / float64(cnt), true
}

func clamp01(v float64) float64 {
	if math.IsNaN(v) || v < 0.0 {
		return 0.0
	}
	if v > 1.0 {
		return 1.0
	}
	return v
}
