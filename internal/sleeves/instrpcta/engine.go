package instrpcta

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	regimedetector "parangsae/internal/sleeves/regimedetector"
)

type StrategyMode string

const (
	ModeInstRPCTA            StrategyMode = "INST_RP_CTA"
	ModeInstRPCTANoRiskLens  StrategyMode = "INST_RP_CTA_NO_RISK_LENS"
	ModeEqualWeight3Sleeve   StrategyMode = "EQUAL_WEIGHT_3_SLEEVE"
	ModeBenchmark6040        StrategyMode = "60_40_BENCHMARK"
	ModeStandaloneRPERC      StrategyMode = "RP_ERC"
	ModeStandaloneCTASym     StrategyMode = "CTA_SYM_TREND"
	ModeStandaloneQMSector   StrategyMode = "QM_12_1M_SECTOR"
)

type fillOrder struct {
	weights map[string]float64
	active  bool
}

type twoSlotFillQueue struct {
	openSlot  fillOrder
	closeSlot fillOrder
}

func (q *twoSlotFillQueue) popForOpen() (map[string]float64, bool) {
	q.openSlot = q.closeSlot
	q.closeSlot = fillOrder{}
	if !q.openSlot.active {
		return nil, false
	}
	w := q.openSlot.weights
	q.openSlot = fillOrder{}
	return w, true
}

func (q *twoSlotFillQueue) pushAtClose(target map[string]float64) {
	if target == nil {
		q.closeSlot = fillOrder{}
		return
	}
	q.closeSlot = fillOrder{
		weights: cloneWeightMap(target),
		active:  true,
	}
}

type ledgerBook struct {
	equity         float64
	cash           float64
	shares         map[string]float64
	queue          twoSlotFillQueue
	maxConserveErr float64
	totalTurnover  float64
	sumGross       float64
	maxSingleETF   float64
	days           int
}

func newLedgerBook() *ledgerBook {
	return &ledgerBook{
		equity: 1.0,
		cash:   1.0,
		shares: make(map[string]float64, len(AllETFSymbols)),
	}
}

func (b *ledgerBook) stepDay(market AlignedMarket, idx int, costBpsRT float64) (float64, map[string]float64) {
	prevEq := b.equity
	pnlOvernight := 0.0
	for _, sym := range AllETFSymbols {
		sh := b.shares[sym]
		if sh == 0 {
			continue
		}
		bars := market.Bars[sym]
		openP := bars[idx].AdjOpen
		prevClose := openP
		if idx > 0 && bars[idx-1].AdjClose > 0 {
			prevClose = bars[idx-1].AdjClose
		}
		pnlOvernight += sh * (openP - prevClose)
	}
	eqOpen := prevEq + pnlOvernight

	target, hasOrder := b.queue.popForOpen()
	oneWayRate := (costBpsRT / 2.0) / 10000.0
	tradedNotional := 0.0
	cashDelta := 0.0
	gross := 0.0
	filledWeights := make(map[string]float64, len(AllETFSymbols))

	if hasOrder {
		newShares := make(map[string]float64, len(AllETFSymbols))
		for _, sym := range AllETFSymbols {
			bars := market.Bars[sym]
			openP := bars[idx].AdjOpen
			oldSh := b.shares[sym]
			tw := target[sym]
			if oldSh == 0 && tw == 0 {
				continue
			}
			var newSh float64
			if openP > 0 && eqOpen > 0 && tw != 0 {
				newSh = (tw * eqOpen) / openP
			}
			deltaSh := newSh - oldSh
			if openP > 0 {
				tradedNotional += math.Abs(deltaSh) * openP
				cashDelta -= deltaSh * openP
			}
			if newSh != 0 {
				newShares[sym] = newSh
			}
			if tw != 0 {
				filledWeights[sym] = tw
			}
			absW := math.Abs(tw)
			gross += absW
			if absW > b.maxSingleETF {
				b.maxSingleETF = absW
			}
		}
		b.shares = newShares
	} else {
		for _, sym := range AllETFSymbols {
			sh := b.shares[sym]
			if sh == 0 {
				continue
			}
			openP := market.Bars[sym][idx].AdjOpen
			if eqOpen > 0 && openP > 0 {
				w := (sh * openP) / eqOpen
				filledWeights[sym] = w
				absW := math.Abs(w)
				gross += absW
				if absW > b.maxSingleETF {
					b.maxSingleETF = absW
				}
			}
		}
	}

	cost := tradedNotional * oneWayRate
	b.cash += cashDelta - cost

	if eqOpen > 0 {
		b.totalTurnover += tradedNotional / eqOpen
	}

	eqAfterFill := eqOpen - cost
	idleFrac := 1.0 - gross
	if idleFrac < 0 {
		idleFrac = 0
	}
	rfIncome := idleFrac * eqAfterFill * (market.RfAnnual[idx] / 252.0)
	b.cash += rfIncome

	pnlIntraday := 0.0
	posValueClose := 0.0
	for _, sym := range AllETFSymbols {
		sh := b.shares[sym]
		if sh == 0 {
			continue
		}
		bars := market.Bars[sym]
		openP := bars[idx].AdjOpen
		closeP := bars[idx].AdjClose
		pnlIntraday += sh * (closeP - openP)
		posValueClose += sh * closeP
	}

	eqFlow := prevEq + pnlOvernight - cost + rfIncome + pnlIntraday
	eqBS := b.cash + posValueClose
	conserveErr := math.Abs(eqBS - eqFlow)
	if conserveErr > b.maxConserveErr {
		b.maxConserveErr = conserveErr
	}

	b.equity = eqBS
	b.sumGross += gross
	b.days++

	dayRet := 0.0
	if prevEq > 0 {
		dayRet = eqBS/prevEq - 1.0
	}
	return dayRet, filledWeights
}

func (s *StopAndRestartState) Update(liveEq, shadowEq float64, cfg EngineConfig) float64 {
	if s.LivePeak <= 0 {
		s.LivePeak = liveEq
	}
	if !s.Throttled {
		if liveEq > s.LivePeak {
			s.LivePeak = liveEq
		}
		dd := 0.0
		if s.LivePeak > 0 {
			dd = liveEq/s.LivePeak - 1.0
		}
		if dd <= cfg.SARTriggerDD {
			s.Throttled = true
			s.ShadowTrough = shadowEq
			s.TriggerCount++
		}
	} else {
		if shadowEq < s.ShadowTrough || s.ShadowTrough <= 0 {
			s.ShadowTrough = shadowEq
		}
		recovery := 0.0
		if s.ShadowTrough > 0 {
			recovery = shadowEq/s.ShadowTrough - 1.0
		}
		if recovery >= cfg.SARRecoveryPct {
			s.Throttled = false
			s.LivePeak = liveEq
			s.RestartCount++
		}
	}
	if s.Throttled {
		s.ThrottledDay++
		return cfg.SARThrottleScale
	}
	return 1.0
}

type precomputedSignals struct {
	rp       []RPERCDay
	cta      []CTADay
	qm       []QMDay
	regimes  []regimedetector.RegimePoint
	smtStats []StructuralBreakStats
}

func precomputeAllSignals(market AlignedMarket, cfg EngineConfig) (precomputedSignals, error) {
	regimes, err := regimedetector.ComputeRegimes(market.RegimeData, regimedetector.DefaultConfig())
	if err != nil {
		return precomputedSignals{}, err
	}
	if len(regimes) != len(market.Dates) {
		return precomputedSignals{}, fmt.Errorf("regime length mismatch: %d vs %d", len(regimes), len(market.Dates))
	}

	spyBars := market.Bars["SPY"]
	spyCloses := make([]float64, len(spyBars))
	for i, b := range spyBars {
		spyCloses[i] = b.AdjClose
	}
	smtStats := make([]StructuralBreakStats, len(market.Dates))
	for i := range market.Dates {
		smtStats[i] = ComputeLogPriceStructuralBreak(spyCloses, i, cfg.SMTMinWindow, cfg.SMTMaxWindow, cfg.SMTPhi)
	}

	rpSeries, err := ComputeRPERCSeries(market, cfg)
	if err != nil {
		return precomputedSignals{}, err
	}

	return precomputedSignals{
		rp:       rpSeries,
		cta:      ComputeCTASymSeries(market, cfg),
		qm:       ComputeQMSectorSeries(market),
		regimes:  regimes,
		smtStats: smtStats,
	}, nil
}

func sleeveProxyVol(weights map[string]float64, fallbackSyms []string, cov [][]float64) float64 {
	gross := 0.0
	for _, sym := range AllETFSymbols {
		gross += math.Abs(weights[sym])
	}
	var v float64
	if gross >= 0.05 {
		v = AnnualizedPortfolioVol(weights, AllETFSymbols, cov)
	} else {
		eq := make(map[string]float64, len(fallbackSyms))
		w := 1.0 / float64(len(fallbackSyms))
		for _, sym := range fallbackSyms {
			eq[sym] = w
		}
		v = AnnualizedPortfolioVol(eq, AllETFSymbols, cov)
	}
	if v < 0.03 {
		v = 0.03
	}
	return v
}

func riskLensMultiplier(rp regimedetector.RegimePoint, sb StructuralBreakStats, cfg EngineConfig) float64 {
	if rp.VolState == regimedetector.VolCrisis || sb.SMT > cfg.SMTThreshold {
		return 0.60
	}
	if rp.VolState == regimedetector.VolElevated {
		return 0.85
	}
	return 1.00
}

func applyExposureCaps(weights map[string]float64, singleCap, grossCap float64) map[string]float64 {
	out := make(map[string]float64, len(weights))
	gross := 0.0
	for _, sym := range AllETFSymbols {
		w := weights[sym]
		if w > singleCap {
			w = singleCap
		} else if w < -singleCap {
			w = -singleCap
		}
		if math.Abs(w) > 1e-12 {
			out[sym] = w
			gross += math.Abs(w)
		}
	}
	if gross > grossCap && gross > 0 {
		scale := grossCap / gross
		for _, sym := range AllETFSymbols {
			if _, ok := out[sym]; ok {
				out[sym] *= scale
			}
		}
	}
	return out
}

func scaleWeights(weights map[string]float64, mult float64) map[string]float64 {
	out := make(map[string]float64, len(weights))
	for sym, w := range weights {
		v := w * mult
		if math.Abs(v) > 1e-12 {
			out[sym] = v
		}
	}
	return out
}

func combineSleeves(sw []float64, rp, cta, qm map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(AllETFSymbols))
	for sym, w := range rp {
		out[sym] += sw[0] * w
	}
	for sym, w := range cta {
		out[sym] += sw[1] * w
	}
	for sym, w := range qm {
		out[sym] += sw[2] * w
	}
	for sym, w := range out {
		if math.Abs(w) <= 1e-12 {
			delete(out, sym)
		}
	}
	return out
}

type dailyAllocationDecision struct {
	unthrottled   map[string]float64
	sleeveWeights map[string]float64
	sleeveVols    map[string]float64
	riskLensMult  float64
	volScalar     float64
	exAnteVol     float64
}

func computeDailyDecision(
	market AlignedMarket,
	sig precomputedSignals,
	idx int,
	mode StrategyMode,
	cfg EngineConfig,
	prevSleeveW []float64,
	sleeveWInitialized bool,
) (dailyAllocationDecision, []float64, bool) {
	switch mode {
	case ModeBenchmark6040:
		w := map[string]float64{"SPY": 0.60, "IEF": 0.40}
		return dailyAllocationDecision{unthrottled: w, riskLensMult: 1.0, volScalar: 1.0}, prevSleeveW, sleeveWInitialized
	case ModeStandaloneRPERC:
		return dailyAllocationDecision{unthrottled: cloneWeightMap(sig.rp[idx].Weights), riskLensMult: 1.0, volScalar: 1.0}, prevSleeveW, sleeveWInitialized
	case ModeStandaloneCTASym:
		return dailyAllocationDecision{unthrottled: cloneWeightMap(sig.cta[idx].Weights), riskLensMult: 1.0, volScalar: 1.0}, prevSleeveW, sleeveWInitialized
	case ModeStandaloneQMSector:
		return dailyAllocationDecision{unthrottled: cloneWeightMap(sig.qm[idx].Weights), riskLensMult: 1.0, volScalar: 1.0}, prevSleeveW, sleeveWInitialized
	}

	ewmaWindow := cfg.SleeveVolSpan * 3
	rows := ExtractReturnMatrix(market.SimpleRet, AllETFSymbols, idx, ewmaWindow)
	var cov [][]float64
	if len(rows) >= 20 {
		cov = EWMACovariance(rows, cfg.SleeveVolSpan)
	}

	volRP := 0.08
	volCTA := 0.08
	volQM := 0.14
	if cov != nil {
		volRP = sleeveProxyVol(sig.rp[idx].Weights, RPSymbols, cov)
		volCTA = sleeveProxyVol(sig.cta[idx].Weights, CTASymbols, cov)
		volQM = sleeveProxyVol(sig.qm[idx].Weights, SectorSymbols, cov)
	}

	sleeveW := prevSleeveW
	inited := sleeveWInitialized
	if mode == ModeEqualWeight3Sleeve {
		sleeveW = []float64{1.0 / 3.0, 1.0 / 3.0, 1.0 / 3.0}
		inited = true
	} else if !inited || isMonthStart(market.Dates, idx) {
		raw := []float64{1.0 / volRP, 1.0 / volCTA, 1.0 / volQM}
		sleeveW = ProjectBoxSimplex(raw, cfg.SleeveWeightMin, cfg.SleeveWeightMax)
		inited = true
	}

	combined := combineSleeves(sleeveW, sig.rp[idx].Weights, sig.cta[idx].Weights, sig.qm[idx].Weights)
	combGross := 0.0
	for _, sym := range AllETFSymbols {
		combGross += math.Abs(combined[sym])
	}

	exAnteVol := 0.0
	if cov != nil {
		exAnteVol = AnnualizedPortfolioVol(combined, AllETFSymbols, cov)
	}

	if mode == ModeEqualWeight3Sleeve {
		capped := applyExposureCaps(combined, 1.0, cfg.GrossCap)
		return dailyAllocationDecision{
			unthrottled: capped,
			sleeveWeights: map[string]float64{
				"RP_ERC":           sleeveW[0],
				"CTA_SYM_TREND":    sleeveW[1],
				"QM_12_1M_SECTOR":  sleeveW[2],
			},
			sleeveVols: map[string]float64{
				"RP_ERC":           volRP,
				"CTA_SYM_TREND":    volCTA,
				"QM_12_1M_SECTOR":  volQM,
			},
			riskLensMult: 1.0,
			volScalar:    1.0,
			exAnteVol:    exAnteVol,
		}, sleeveW, inited
	}

	volScalar := 1.0
	if exAnteVol > 1e-6 {
		volScalar = cfg.TargetVol / math.Max(exAnteVol, 0.02)
		if combGross > 0 && volScalar*combGross > cfg.GrossCap {
			volScalar = cfg.GrossCap / combGross
		}
	}

	lensMult := 1.0
	if mode == ModeInstRPCTA {
		lensMult = riskLensMultiplier(sig.regimes[idx], sig.smtStats[idx], cfg)
	}

	scaled := scaleWeights(combined, volScalar*lensMult)
	capped := applyExposureCaps(scaled, cfg.SingleETFCap, cfg.GrossCap)

	return dailyAllocationDecision{
		unthrottled: capped,
		sleeveWeights: map[string]float64{
			"RP_ERC":           sleeveW[0],
			"CTA_SYM_TREND":    sleeveW[1],
			"QM_12_1M_SECTOR":  sleeveW[2],
		},
		sleeveVols: map[string]float64{
			"RP_ERC":           volRP,
			"CTA_SYM_TREND":    volCTA,
			"QM_12_1M_SECTOR":  volQM,
		},
		riskLensMult: lensMult,
		volScalar:    volScalar,
		exAnteVol:    exAnteVol,
	}, sleeveW, inited
}

func RunBacktest(market AlignedMarket, cfg EngineConfig, mode StrategyMode, costBpsRT float64) (SimResult, error) {
	sig, err := precomputeAllSignals(market, cfg)
	if err != nil {
		return SimResult{}, err
	}
	return runBacktestWithSignals(market, sig, cfg, mode, costBpsRT)
}

func runBacktestWithSignals(
	market AlignedMarket,
	sig precomputedSignals,
	cfg EngineConfig,
	mode StrategyMode,
	costBpsRT float64,
) (SimResult, error) {
	startIdx := -1
	endIdx := -1
	for i, d := range market.Dates {
		if d >= cfg.DevStartDate && startIdx < 0 {
			startIdx = i
		}
		if d <= cfg.DevEndDate {
			endIdx = i
		}
	}
	if startIdx < 0 || endIdx < startIdx {
		return SimResult{}, fmt.Errorf("invalid eval date window %s..%s", cfg.DevStartDate, cfg.DevEndDate)
	}

	liveBook := newLedgerBook()
	var shadowBook *ledgerBook
	if mode == ModeInstRPCTA {
		shadowBook = newLedgerBook()
	}
	sar := &StopAndRestartState{LivePeak: 1.0}

	var sleeveW []float64
	sleeveWInited := false

	for i := 0; i < startIdx; i++ {
		dec, nextSW, nextInited := computeDailyDecision(market, sig, i, mode, cfg, sleeveW, sleeveWInited)
		sleeveW = nextSW
		sleeveWInited = nextInited
		if i == startIdx-1 {
			liveBook.queue.pushAtClose(dec.unthrottled)
			if shadowBook != nil {
				shadowBook.queue.pushAtClose(dec.unthrottled)
			}
		}
	}

	evalLen := endIdx - startIdx + 1
	evalDates := make([]string, 0, evalLen)
	dailyRet := make([]float64, 0, evalLen)
	dailyRf := make([]float64, 0, evalLen)
	eqCurve := make([]float64, 0, evalLen)
	targetLog := make([]map[string]float64, 0, evalLen)
	filledLog := make([]map[string]float64, 0, evalLen)

	ercMaxErr := 0.0
	mdiSum := 0.0
	maxSMT := math.Inf(-1)
	smtTriggerDays := 0

	for i := startIdx; i <= endIdx; i++ {
		liveDayRet, filledW := liveBook.stepDay(market, i, costBpsRT)

		sarMult := 1.0
		if shadowBook != nil {
			_, _ = shadowBook.stepDay(market, i, costBpsRT)
			sarMult = sar.Update(liveBook.equity, shadowBook.equity, cfg)
		}

		dec, nextSW, nextInited := computeDailyDecision(market, sig, i, mode, cfg, sleeveW, sleeveWInited)
		sleeveW = nextSW
		sleeveWInited = nextInited

		liveTarget := dec.unthrottled
		if sarMult < 1.0 {
			liveTarget = applyExposureCaps(scaleWeights(dec.unthrottled, sarMult), cfg.SingleETFCap, cfg.GrossCap)
		}

		if mode == ModeBenchmark6040 && !isMonthStart(market.Dates, i) {
			liveTarget = nil
		}
		if mode == ModeStandaloneRPERC && !sig.rp[i].Rebalanced {
			liveTarget = nil
		}
		if mode == ModeStandaloneQMSector && !sig.qm[i].Rebalanced {
			liveTarget = nil
		}

		liveBook.queue.pushAtClose(liveTarget)
		if shadowBook != nil {
			shadowBook.queue.pushAtClose(dec.unthrottled)
		}

		evalDates = append(evalDates, market.Dates[i])
		dailyRet = append(dailyRet, liveDayRet)
		dailyRf = append(dailyRf, market.RfAnnual[i]/252.0)
		eqCurve = append(eqCurve, liveBook.equity)
		if liveTarget != nil {
			targetLog = append(targetLog, cloneWeightMap(liveTarget))
		} else {
			targetLog = append(targetLog, cloneWeightMap(filledW))
		}
		filledLog = append(filledLog, filledW)

		if sig.rp[i].MaxRCErr > ercMaxErr {
			ercMaxErr = sig.rp[i].MaxRCErr
		}
		mdiSum += sig.cta[i].MDI100
		if sig.smtStats[i].SMT > maxSMT {
			maxSMT = sig.smtStats[i].SMT
		}
		if sig.smtStats[i].SMT > cfg.SMTThreshold {
			smtTriggerDays++
		}
	}

	if math.IsInf(maxSMT, -1) {
		maxSMT = 0
	}

	metrics := computeStrategyMetrics(
		string(mode),
		costBpsRT,
		evalDates,
		dailyRet,
		dailyRf,
		eqCurve,
		liveBook,
		sar,
		ercMaxErr,
		mdiSum/float64(len(evalDates)),
		maxSMT,
		smtTriggerDays,
		cfg,
	)

	return SimResult{
		Metrics:       metrics,
		Dates:         evalDates,
		DailyReturns:  dailyRet,
		EquityCurve:   eqCurve,
		TargetWeights: targetLog,
		FilledWeights: filledLog,
	}, nil
}

func computeStrategyMetrics(
	name string,
	costBpsRT float64,
	dates []string,
	dailyRet []float64,
	dailyRf []float64,
	eqCurve []float64,
	book *ledgerBook,
	sar *StopAndRestartState,
	ercMaxErr float64,
	avgMDI float64,
	maxSMT float64,
	smtTriggerDays int,
	cfg EngineConfig,
) StrategyMetrics {
	n := len(dailyRet)
	if n == 0 {
		return StrategyMetrics{Name: name, CostBpsRT: costBpsRT}
	}

	finalEq := eqCurve[n-1]
	years := float64(n) / 252.0
	cagr := math.Pow(math.Max(finalEq, 1e-12), 1.0/years) - 1.0

	rfIdx := 1.0
	excess := make([]float64, n)
	for i := 0; i < n; i++ {
		rfIdx *= 1.0 + dailyRf[i]
		excess[i] = dailyRet[i] - dailyRf[i]
	}
	rfCAGR := math.Pow(math.Max(rfIdx, 1e-12), 1.0/years) - 1.0
	exRf := cagr - rfCAGR

	annVol := sampleStd(dailyRet) * math.Sqrt(252.0)
	exStd := sampleStd(excess)
	sharpe := 0.0
	if exStd > 1e-12 {
		sharpe = (sampleMean(excess) / exStd) * math.Sqrt(252.0)
	}

	mddDepth := MaxDrawdownDepth(dailyRet)
	boot := BlockBootstrapMDD(dailyRet, cfg.BootstrapPaths, cfg.BootstrapBlockLen, cfg.BootstrapSeed)

	exTop3CAGR := computeExTop3CAGR(dailyRet, years)
	tNW := NeweyWestTStat(excess)
	turnoverYr := book.totalTurnover / years
	avgGross := book.sumGross / float64(book.days)

	yearly := computeYearlyReturns(dates, dailyRet)

	return StrategyMetrics{
		Name:              name,
		CostBpsRT:         costBpsRT,
		StartDate:         dates[0],
		EndDate:           dates[n-1],
		TradingDays:       n,
		CAGR:              cagr,
		RfCAGR:            rfCAGR,
		ExRf:              exRf,
		AnnVol:            annVol,
		SharpeRf:          sharpe,
		MDD:               -mddDepth,
		BootstrappedMDD50: -boot.MedianMDD,
		BootstrappedMDD90: -boot.P90MDD,
		ExTop3DaysCAGR:    exTop3CAGR,
		NeweyWestT:        tNW,
		TurnoverPerYr:     turnoverYr,
		AvgGross:          avgGross,
		MaxSingleETFGross: book.maxSingleETF,
		MaxConserveErr:    book.maxConserveErr,
		ERCMaxRCErr:       ercMaxErr,
		SARTriggerCount:   sar.TriggerCount,
		SARRestartCount:   sar.RestartCount,
		SARThrottledDays:  sar.ThrottledDay,
		AvgMDI100:         avgMDI,
		MaxSMT:            maxSMT,
		SMTTriggerDays:    smtTriggerDays,
		YearlyReturns:     yearly,
		FinalEquity:       finalEq,
	}
}

func sampleMean(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := 0.0
	for _, v := range xs {
		s += v
	}
	return s / float64(len(xs))
}

func sampleStd(xs []float64) float64 {
	n := len(xs)
	if n < 2 {
		return 0
	}
	m := sampleMean(xs)
	sumSq := 0.0
	for _, v := range xs {
		d := v - m
		sumSq += d * d
	}
	return math.Sqrt(sumSq / float64(n-1))
}

func computeExTop3CAGR(dailyRet []float64, years float64) float64 {
	n := len(dailyRet)
	if n == 0 || years <= 0 {
		return 0
	}
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(i, j int) bool {
		return dailyRet[idx[i]] > dailyRet[idx[j]]
	})
	skip := make(map[int]bool, 3)
	for k := 0; k < 3 && k < n; k++ {
		skip[idx[k]] = true
	}
	eq := 1.0
	for i, r := range dailyRet {
		if skip[i] {
			continue
		}
		eq *= 1.0 + r
	}
	return math.Pow(math.Max(eq, 1e-12), 1.0/years) - 1.0
}

func computeYearlyReturns(dates []string, dailyRet []float64) map[string]float64 {
	eqByYear := make(map[string]float64)
	for i, d := range dates {
		if len(d) < 4 {
			continue
		}
		yr := d[:4]
		if _, ok := eqByYear[yr]; !ok {
			eqByYear[yr] = 1.0
		}
		eqByYear[yr] *= 1.0 + dailyRet[i]
	}
	out := make(map[string]float64, len(eqByYear))
	for yr, eq := range eqByYear {
		out[yr] = eq - 1.0
	}
	return out
}

func RunDevVerification(cacheDir, outDir, moduleDir string, cfg EngineConfig) (DevVerificationReport, error) {
	market, audit, err := LoadDevMarketData(cacheDir)
	if err != nil {
		return DevVerificationReport{}, err
	}
	sig, err := precomputeAllSignals(market, cfg)
	if err != nil {
		return DevVerificationReport{}, err
	}

	strategies := []StrategyMode{
		ModeInstRPCTA,
		ModeInstRPCTANoRiskLens,
		ModeEqualWeight3Sleeve,
		ModeBenchmark6040,
	}
	stress20 := make(map[string]StrategyMetrics, len(strategies))
	severe40 := make(map[string]StrategyMetrics, len(strategies))
	for _, mode := range strategies {
		res20, err := runBacktestWithSignals(market, sig, cfg, mode, 20.0)
		if err != nil {
			return DevVerificationReport{}, err
		}
		stress20[string(mode)] = res20.Metrics

		res40, err := runBacktestWithSignals(market, sig, cfg, mode, 40.0)
		if err != nil {
			return DevVerificationReport{}, err
		}
		severe40[string(mode)] = res40.Metrics
	}

	sleeveModes := []StrategyMode{
		ModeStandaloneRPERC,
		ModeStandaloneCTASym,
		ModeStandaloneQMSector,
	}
	standalone := make(map[string]StrategyMetrics, len(sleeveModes))
	sleeveRets := make(map[string][]float64, len(sleeveModes))
	for _, sm := range sleeveModes {
		res, err := runBacktestWithSignals(market, sig, cfg, sm, 20.0)
		if err != nil {
			return DevVerificationReport{}, err
		}
		standalone[string(sm)] = res.Metrics
		sleeveRets[string(sm)] = res.DailyReturns
	}

	corr3x3 := make(map[string]map[string]float64, len(sleeveModes))
	for _, a := range sleeveModes {
		row := make(map[string]float64, len(sleeveModes))
		for _, b := range sleeveModes {
			row[string(b)] = PearsonCorr(sleeveRets[string(a)], sleeveRets[string(b)])
		}
		corr3x3[string(a)] = row
	}

	srcHashes, combinedHash, err := ComputeSourceHashes(moduleDir)
	if err != nil {
		return DevVerificationReport{}, err
	}

	report := DevVerificationReport{
		GeneratedAtUTC:      time.Now().UTC().Format(time.RFC3339),
		DevRange:            cfg.DevStartDate + ".." + cfg.DevEndDate,
		FenceAudit:          audit,
		EngineSourceSHA256:  srcHashes,
		CombinedSourceHash:  combinedHash,
		Stress20Bps:         stress20,
		Severe40Bps:         severe40,
		StandaloneSleeves20: standalone,
		SleeveCorr3x3:       corr3x3,
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return DevVerificationReport{}, err
	}
	rawJSON, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return DevVerificationReport{}, err
	}
	if err := os.WriteFile(filepath.Join(outDir, "dev_verification_2015_2024.json"), append(rawJSON, '\n'), 0o644); err != nil {
		return DevVerificationReport{}, err
	}
	if err := writeDevSummaryCSV(filepath.Join(outDir, "dev_summary.csv"), report); err != nil {
		return DevVerificationReport{}, err
	}

	return report, nil
}

func writeDevSummaryCSV(path string, report DevVerificationReport) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	w := csv.NewWriter(f)
	header := []string{
		"strategy", "cost_bps_rt", "cagr", "rf_cagr", "ex_rf", "ann_vol", "sharpe_rf",
		"mdd", "bootstrapped_mdd_50", "bootstrapped_mdd_90", "ex_top3_days_cagr", "t_nw",
		"turnover_per_yr", "avg_gross", "max_single_etf_gross", "erc_max_rc_err",
		"max_conserve_err", "sar_trigger_count", "sar_restart_count", "avg_mdi_100",
	}
	if err := w.Write(header); err != nil {
		return err
	}

	order := []string{
		string(ModeInstRPCTA),
		string(ModeInstRPCTANoRiskLens),
		string(ModeEqualWeight3Sleeve),
		string(ModeBenchmark6040),
	}
	writeRow := func(m StrategyMetrics) error {
		return w.Write([]string{
			m.Name,
			strconv.FormatFloat(m.CostBpsRT, 'f', 1, 64),
			strconv.FormatFloat(m.CAGR, 'f', 6, 64),
			strconv.FormatFloat(m.RfCAGR, 'f', 6, 64),
			strconv.FormatFloat(m.ExRf, 'f', 6, 64),
			strconv.FormatFloat(m.AnnVol, 'f', 6, 64),
			strconv.FormatFloat(m.SharpeRf, 'f', 4, 64),
			strconv.FormatFloat(m.MDD, 'f', 6, 64),
			strconv.FormatFloat(m.BootstrappedMDD50, 'f', 6, 64),
			strconv.FormatFloat(m.BootstrappedMDD90, 'f', 6, 64),
			strconv.FormatFloat(m.ExTop3DaysCAGR, 'f', 6, 64),
			strconv.FormatFloat(m.NeweyWestT, 'f', 4, 64),
			strconv.FormatFloat(m.TurnoverPerYr, 'f', 4, 64),
			strconv.FormatFloat(m.AvgGross, 'f', 4, 64),
			strconv.FormatFloat(m.MaxSingleETFGross, 'f', 4, 64),
			strconv.FormatFloat(m.ERCMaxRCErr, 'e', 3, 64),
			strconv.FormatFloat(m.MaxConserveErr, 'e', 3, 64),
			strconv.Itoa(m.SARTriggerCount),
			strconv.Itoa(m.SARRestartCount),
			strconv.FormatFloat(m.AvgMDI100, 'f', 4, 64),
		})
	}

	for _, name := range order {
		if err := writeRow(report.Stress20Bps[name]); err != nil {
			return err
		}
	}
	for _, name := range order {
		if err := writeRow(report.Severe40Bps[name]); err != nil {
			return err
		}
	}
	for _, name := range []string{string(ModeStandaloneRPERC), string(ModeStandaloneCTASym), string(ModeStandaloneQMSector)} {
		if err := writeRow(report.StandaloneSleeves20[name]); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func computeCarryOverlayReadout(market AlignedMarket, asOfUTC time.Time, cfg EngineConfig) CarryOverlayReadout {
	const msPerDay int64 = 24 * 60 * 60 * 1000
	const annFactor = 3.0 * 365.0 * 100.0
	endMS := asOfUTC.UnixMilli()
	start7MS := endMS - 7*msPerDay
	start30MS := endMS - 30*msPerDay

	rfPct := 0.0
	if len(market.RfAnnual) > 0 {
		rfPct = market.RfAnnual[len(market.RfAnnual)-1] * 100.0
	}

	perSym := make([]CarrySymbolStatus, 0, len(FundingSymbols))
	sum7, sum30, sumBasis := 0.0, 0.0, 0.0
	cnt7, cnt30, cntBasis := 0, 0, 0

	for _, sym := range FundingSymbols {
		pts := market.RegimeData.Funding[sym]
		var s7, s30 float64
		var n7, n30 int
		for _, p := range pts {
			if p.TimeMS > endMS {
				continue
			}
			if p.TimeMS > start30MS {
				s30 += p.Rate
				n30++
			}
			if p.TimeMS > start7MS {
				s7 += p.Rate
				n7++
			}
		}
		f7 := 0.0
		f30 := 0.0
		if n7 > 0 {
			f7 = (s7 / float64(n7)) * annFactor
			sum7 += f7
			cnt7++
		}
		if n30 > 0 {
			f30 = (s30 / float64(n30)) * annFactor
			sum30 += f30
			cnt30++
		}
		bp := market.RegimeData.LiveBasis[sym]
		if bp.IndexPrice > 0 {
			sumBasis += bp.BasisBps
			cntBasis++
		}
		perSym = append(perSym, CarrySymbolStatus{
			Symbol:        sym,
			Funding7dAPR:  f7,
			Funding30dAPR: f30,
			BasisBps:      bp.BasisBps,
			MarkPrice:     bp.MarkPrice,
			IndexPrice:    bp.IndexPrice,
		})
	}

	avg7 := 0.0
	if cnt7 > 0 {
		avg7 = sum7 / float64(cnt7)
	}
	avg30 := 0.0
	if cnt30 > 0 {
		avg30 = sum30 / float64(cnt30)
	}
	avgBasis := 0.0
	if cntBasis > 0 {
		avgBasis = sumBasis / float64(cntBasis)
	}
	spread := avg7 - rfPct
	gate := cnt7 > 0 && cntBasis > 0 && (spread >= cfg.CarrySpreadGatePct) && (avgBasis >= 0.0)

	return CarryOverlayReadout{
		CarryOverlayGate:   gate,
		Binance7dFunding:   avg7,
		Binance30dFunding:  avg30,
		RfPct:              rfPct,
		CarrySpreadAPRPct:  spread,
		LiveBasisBps:       avgBasis,
		SpreadGateMinPct:   cfg.CarrySpreadGatePct,
		MixedIntoOptimizer: false,
		PerSymbol:          perSym,
	}
}

func weightMapGross(weights map[string]float64) float64 {
	gross := 0.0
	for _, sym := range AllETFSymbols {
		gross += math.Abs(weights[sym])
	}
	return gross
}

func weightMapTurnover(prevW, currW map[string]float64) float64 {
	turn := 0.0
	for _, sym := range AllETFSymbols {
		turn += math.Abs(currW[sym] - prevW[sym])
	}
	return turn
}

func findBarIndexAtOrBefore(dates []string, targetDate string) int {
	idx := -1
	for i, d := range dates {
		if d <= targetDate {
			idx = i
		} else {
			break
		}
	}
	return idx
}

func computeMarkToMarketPeriodReturn(
	market AlignedMarket,
	prevIdx int,
	currIdx int,
	heldWeights map[string]float64,
	priorFillWeights map[string]float64,
	costBpsRT float64,
) float64 {
	assetRet := 0.0
	for _, sym := range AllETFSymbols {
		w := heldWeights[sym]
		if w == 0 {
			continue
		}
		bars := market.Bars[sym]
		p0 := bars[prevIdx].AdjClose
		p1 := bars[currIdx].AdjClose
		if p0 > 0 && p1 > 0 {
			assetRet += w * (p1/p0 - 1.0)
		}
	}

	rfFactor := 1.0
	for k := prevIdx + 1; k <= currIdx; k++ {
		rfFactor *= 1.0 + market.RfAnnual[k]/252.0
	}
	rfPeriod := rfFactor - 1.0

	gross := weightMapGross(heldWeights)
	idle := 1.0 - gross
	if idle < 0 {
		idle = 0
	}
	rfIncome := idle * rfPeriod

	oneWayRate := (costBpsRT / 2.0) / 10000.0
	turnover := weightMapTurnover(priorFillWeights, heldWeights)
	cost := turnover * oneWayRate

	return assetRet + rfIncome - cost
}

func advanceForwardSARState(
	market AlignedMarket,
	currIdx int,
	priorRows []LiveAllocationSnapshot,
	cfg EngineConfig,
) (float64, float64, StopAndRestartState, float64, error) {
	if len(priorRows) == 0 {
		return 1.0, 1.0, StopAndRestartState{
			LivePeak:     1.0,
			ShadowTrough: 1.0,
		}, 1.0, nil
	}

	prev := priorRows[len(priorRows)-1]
	prevLiveEq := prev.LiveEquity
	if prevLiveEq <= 0 {
		prevLiveEq = 1.0
	}
	prevShadowEq := prev.ShadowEquity
	if prevShadowEq <= 0 {
		prevShadowEq = 1.0
	}
	sar := prev.SARState
	if sar.LivePeak <= 0 {
		sar.LivePeak = prevLiveEq
	}
	if sar.ShadowTrough <= 0 {
		sar.ShadowTrough = prevShadowEq
	}

	currBarDate := market.Dates[currIdx]
	if prev.LastMarketBarDate == "" || prev.LastMarketBarDate >= currBarDate {
		mult := 1.0
		if sar.Throttled {
			mult = cfg.SARThrottleScale
		}
		return prevLiveEq, prevShadowEq, sar, mult, nil
	}

	prevIdx := findBarIndexAtOrBefore(market.Dates, prev.LastMarketBarDate)
	if prevIdx < 0 || prevIdx >= currIdx {
		return 0, 0, StopAndRestartState{}, 0, fmt.Errorf(
			"prior market bar date %s not found before %s in live lookback",
			prev.LastMarketBarDate, currBarDate,
		)
	}

	var priorLiveFill map[string]float64
	var priorShadowFill map[string]float64
	for i := len(priorRows) - 2; i >= 0; i-- {
		if priorRows[i].LastMarketBarDate < prev.LastMarketBarDate {
			priorLiveFill = priorRows[i].ETFTargetWeights
			priorShadowFill = priorRows[i].ShadowTargetWeights
			if len(priorShadowFill) == 0 {
				priorShadowFill = priorRows[i].ETFTargetWeights
			}
			break
		}
	}

	prevShadowW := prev.ShadowTargetWeights
	if len(prevShadowW) == 0 {
		prevShadowW = prev.ETFTargetWeights
	}

	livePeriodRet := computeMarkToMarketPeriodReturn(
		market, prevIdx, currIdx, prev.ETFTargetWeights, priorLiveFill, cfg.ForwardCostBpsRT,
	)
	shadowPeriodRet := computeMarkToMarketPeriodReturn(
		market, prevIdx, currIdx, prevShadowW, priorShadowFill, cfg.ForwardCostBpsRT,
	)

	liveEq := prevLiveEq * (1.0 + livePeriodRet)
	if liveEq < 1e-12 {
		liveEq = 1e-12
	}
	shadowEq := prevShadowEq * (1.0 + shadowPeriodRet)
	if shadowEq < 1e-12 {
		shadowEq = 1e-12
	}

	sarMult := sar.Update(liveEq, shadowEq, cfg)
	return liveEq, shadowEq, sar, sarMult, nil
}

func BuildLiveForwardSnapshot(
	market AlignedMarket,
	asOfDate string,
	asOfUTC time.Time,
	moduleDir string,
	cfg EngineConfig,
	priorRows []LiveAllocationSnapshot,
) (LiveAllocationSnapshot, error) {
	sig, err := precomputeAllSignals(market, cfg)
	if err != nil {
		return LiveAllocationSnapshot{}, err
	}
	lastIdx := len(market.Dates) - 1
	if lastIdx < 252 {
		return LiveAllocationSnapshot{}, fmt.Errorf("insufficient live lookback bars: got %d, need >= 253", len(market.Dates))
	}

	var sleeveW []float64
	sleeveWInited := false
	var dec dailyAllocationDecision
	for i := 0; i <= lastIdx; i++ {
		dec, sleeveW, sleeveWInited = computeDailyDecision(market, sig, i, ModeInstRPCTA, cfg, sleeveW, sleeveWInited)
	}

	liveEq, shadowEq, sarState, sarMult, err := advanceForwardSARState(market, lastIdx, priorRows, cfg)
	if err != nil {
		return LiveAllocationSnapshot{}, err
	}

	shadowTarget := cloneWeightMap(dec.unthrottled)
	finalTarget := cloneWeightMap(dec.unthrottled)
	if sarMult < 1.0 {
		finalTarget = applyExposureCaps(scaleWeights(dec.unthrottled, sarMult), cfg.SingleETFCap, cfg.GrossCap)
	}

	gross := 0.0
	net := 0.0
	maxSingle := 0.0
	for _, sym := range AllETFSymbols {
		w := finalTarget[sym]
		absW := math.Abs(w)
		gross += absW
		net += w
		if absW > maxSingle {
			maxSingle = absW
		}
	}
	cashW := 1.0 - gross
	if cashW < 0 {
		cashW = 0
	}

	srcHashes, combinedHash, err := ComputeSourceHashes(moduleDir)
	if err != nil {
		return LiveAllocationSnapshot{}, err
	}

	carry := computeCarryOverlayReadout(market, asOfUTC, cfg)
	rpDay := sig.rp[lastIdx]
	ctaDay := sig.cta[lastIdx]
	qmDay := sig.qm[lastIdx]

	return LiveAllocationSnapshot{
		AsOfDate:             asOfDate,
		LastMarketBarDate:    market.Dates[lastIdx],
		GeneratedAtUTC:       time.Now().UTC().Format(time.RFC3339),
		Mode:                 string(ModeInstRPCTA),
		ForwardPaperDay:      len(priorRows),
		ETFTargetWeights:     finalTarget,
		ShadowTargetWeights:  shadowTarget,
		GrossExposure:        gross,
		NetExposure:          net,
		TBillCashWeight:      cashW,
		TBillProxy:           "SGOV/SHV",
		MaxSingleETFGross:    maxSingle,
		SleeveWeights:        dec.sleeveWeights,
		SleeveEWMAVols:       dec.sleeveVols,
		RPERCWeights:         rpDay.Weights,
		RPERCRiskContrib:     rpDay.RiskContrib,
		RPERCTargetBudgets:   rpDay.TargetBudgets,
		RPERCMaxRCErr:        rpDay.MaxRCErr,
		RPERCInflationShock:  rpDay.InflationShock,
		CTASymWeights:        ctaDay.Weights,
		CTASymSignals:        ctaDay.DecayedSignals,
		MDI100d:              ctaDay.MDI100,
		QMSectorWeights:      qmDay.Weights,
		QMSectorPicks:        qmDay.Picks,
		QMCashWeight:         qmDay.CashWeight,
		Regime:               sig.regimes[lastIdx],
		StructuralBreak:      sig.smtStats[lastIdx],
		RiskLensMultiplier:   dec.riskLensMult,
		VolTargetScalar:      dec.volScalar,
		ExAntePortfolioVol:   dec.exAnteVol,
		LiveEquity:           liveEq,
		ShadowEquity:         shadowEq,
		StopAndRestartMult:   sarMult,
		SARState:             sarState,
		CarryOverlay:         carry,
		EngineSourceSHA256:   srcHashes,
		CombinedSourceSHA256: combinedHash,
	}, nil
}

func ReadForwardLedger(ledgerPath string) ([]LiveAllocationSnapshot, error) {
	f, err := os.Open(ledgerPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var rows []LiveAllocationSnapshot
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var row LiveAllocationSnapshot
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, fmt.Errorf("corrupt ledger row: %w", err)
		}
		rows = append(rows, row)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func snapshotFilePath(outDir, asOfDate string) string {
	dateTag := strings.ReplaceAll(asOfDate, "-", "_")
	return filepath.Join(outDir, fmt.Sprintf("latest_allocation_%s.json", dateTag))
}

func writeSnapshotIfNeeded(snapPath string, snap LiveAllocationSnapshot, appended bool) error {
	if !appended {
		if _, err := os.Stat(snapPath); err == nil {
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	rawJSON, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(snapPath, append(rawJSON, '\n'), 0o644)
}

func AppendForwardLedgerIdempotent(ledgerPath string, snapshot *LiveAllocationSnapshot) (bool, error) {
	if snapshot == nil || snapshot.AsOfDate == "" {
		return false, errors.New("snapshot missing as_of_date")
	}
	rows, err := ReadForwardLedger(ledgerPath)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.AsOfDate == snapshot.AsOfDate {
			*snapshot = row
			return false, nil
		}
	}

	snapshot.ForwardPaperDay = len(rows)
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(ledgerPath), 0o755); err != nil {
		return false, err
	}
	f, err := os.OpenFile(ledgerPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return false, err
	}
	defer f.Close()
	if _, err := f.Write(append(raw, '\n')); err != nil {
		return false, err
	}
	return true, nil
}

func RunForwardLiveFromMarket(
	market AlignedMarket,
	outDir string,
	moduleDir string,
	asOfDate string,
	asOfUTC time.Time,
	cfg EngineConfig,
) (LiveAllocationSnapshot, bool, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	ledgerPath := filepath.Join(outDir, "forward_ledger.jsonl")
	snapPath := snapshotFilePath(outDir, asOfDate)

	priorRows, err := ReadForwardLedger(ledgerPath)
	if err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	for _, row := range priorRows {
		if row.AsOfDate == asOfDate {
			if err := writeSnapshotIfNeeded(snapPath, row, false); err != nil {
				return LiveAllocationSnapshot{}, false, err
			}
			return row, false, nil
		}
	}

	snap, err := BuildLiveForwardSnapshot(market, asOfDate, asOfUTC, moduleDir, cfg, priorRows)
	if err != nil {
		return LiveAllocationSnapshot{}, false, err
	}

	appended, err := AppendForwardLedgerIdempotent(ledgerPath, &snap)
	if err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	if err := writeSnapshotIfNeeded(snapPath, snap, appended); err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	return snap, appended, nil
}

func RunForwardLive(outDir, moduleDir, asOfDate string, cfg EngineConfig) (LiveAllocationSnapshot, bool, error) {
	asOfUTC, err := time.Parse("2006-01-02", asOfDate)
	if err != nil {
		return LiveAllocationSnapshot{}, false, fmt.Errorf("invalid as-of date %q: %w", asOfDate, err)
	}
	nowUTC := time.Now().UTC()
	if asOfDate == nowUTC.Format("2006-01-02") {
		asOfUTC = nowUTC
	} else {
		asOfUTC = asOfUTC.Add(23*time.Hour + 59*time.Minute)
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	ledgerPath := filepath.Join(outDir, "forward_ledger.jsonl")
	snapPath := snapshotFilePath(outDir, asOfDate)
	priorRows, err := ReadForwardLedger(ledgerPath)
	if err != nil {
		return LiveAllocationSnapshot{}, false, err
	}
	for _, row := range priorRows {
		if row.AsOfDate == asOfDate {
			if err := writeSnapshotIfNeeded(snapPath, row, false); err != nil {
				return LiveAllocationSnapshot{}, false, err
			}
			return row, false, nil
		}
	}

	liveCacheDir := filepath.Join(outDir, "live_cache")
	market, err := FetchAndCacheLiveLookback(liveCacheDir, asOfUTC)
	if err != nil {
		return LiveAllocationSnapshot{}, false, err
	}

	return RunForwardLiveFromMarket(market, outDir, moduleDir, asOfDate, asOfUTC, cfg)
}
