package instrpcta

import (
	"fmt"
	"math"
	"sort"
)

type backtestSpec struct {
	market    AlignedMarket
	sig       precomputedSignals
	cfg       EngineConfig
	mode      StrategyMode
	costBpsRT float64
}

func RunBacktest(market AlignedMarket, cfg EngineConfig, mode StrategyMode, costBpsRT float64) (SimResult, error) {
	sig, err := precomputeAllSignals(market, cfg)
	if err != nil {
		return SimResult{}, err
	}
	return runBacktestWithSignals(backtestSpec{
		market:    market,
		sig:       sig,
		cfg:       cfg,
		mode:      mode,
		costBpsRT: costBpsRT,
	})
}

func findEvalBounds(dates []string, startDate, endDate string) (int, int, error) {
	startIdx, endIdx := -1, -1
	for i, d := range dates {
		if d >= startDate && startIdx < 0 {
			startIdx = i
		}
		if d <= endDate {
			endIdx = i
		}
	}
	if startIdx < 0 || endIdx < startIdx {
		return -1, -1, fmt.Errorf("invalid eval date window %s..%s", startDate, endDate)
	}
	return startIdx, endIdx, nil
}

type backtestRunner struct {
	spec           backtestSpec
	liveBook       *ledgerBook
	shadowBook     *ledgerBook
	sar            *StopAndRestartState
	sleeveW        []float64
	sleeveWInited  bool
	evalDates      []string
	dailyRet       []float64
	dailyRf        []float64
	eqCurve        []float64
	targetLog      []map[string]float64
	filledLog      []map[string]float64
	ercMaxErr      float64
	mdiSum         float64
	maxSMT         float64
	smtTriggerDays int
}

func runBacktestWithSignals(spec backtestSpec) (SimResult, error) {
	startIdx, endIdx, err := findEvalBounds(spec.market.Dates, spec.cfg.DevStartDate, spec.cfg.DevEndDate)
	if err != nil {
		return SimResult{}, err
	}
	evalLen := endIdx - startIdx + 1
	r := &backtestRunner{
		spec:      spec,
		liveBook:  newLedgerBook(),
		sar:       &StopAndRestartState{LivePeak: 1.0},
		evalDates: make([]string, 0, evalLen),
		dailyRet:  make([]float64, 0, evalLen),
		dailyRf:   make([]float64, 0, evalLen),
		eqCurve:   make([]float64, 0, evalLen),
		targetLog: make([]map[string]float64, 0, evalLen),
		filledLog: make([]map[string]float64, 0, evalLen),
		maxSMT:    math.Inf(-1),
	}
	if spec.mode == ModeInstRPCTA {
		r.shadowBook = newLedgerBook()
	}
	r.warmUp(startIdx)
	for i := startIdx; i <= endIdx; i++ {
		r.stepEvalDay(i)
	}
	return r.finalize(), nil
}

func (r *backtestRunner) warmUp(startIdx int) {
	for i := 0; i < startIdx; i++ {
		dec, nextSW, nextInited := computeDailyDecision(decisionInput{
			market:       r.spec.market,
			sig:          r.spec.sig,
			idx:          i,
			mode:         r.spec.mode,
			cfg:          r.spec.cfg,
			prevSleeveW:  r.sleeveW,
			sleeveInited: r.sleeveWInited,
		})
		r.sleeveW, r.sleeveWInited = nextSW, nextInited
		if i == startIdx-1 {
			r.liveBook.queue.pushAtClose(dec.unthrottled)
			if r.shadowBook != nil {
				r.shadowBook.queue.pushAtClose(dec.unthrottled)
			}
		}
	}
}

func (r *backtestRunner) stepEvalDay(i int) {
	liveDayRet, filledW := r.liveBook.stepDay(r.spec.market, i, r.spec.costBpsRT)
	sarMult := 1.0
	if r.shadowBook != nil {
		_, _ = r.shadowBook.stepDay(r.spec.market, i, r.spec.costBpsRT)
		sarMult = r.sar.Update(r.liveBook.equity, r.shadowBook.equity, r.spec.cfg)
	}
	dec, nextSW, nextInited := computeDailyDecision(decisionInput{
		market:       r.spec.market,
		sig:          r.spec.sig,
		idx:          i,
		mode:         r.spec.mode,
		cfg:          r.spec.cfg,
		prevSleeveW:  r.sleeveW,
		sleeveInited: r.sleeveWInited,
	})
	r.sleeveW, r.sleeveWInited = nextSW, nextInited

	liveTarget := r.resolveLiveTarget(i, dec.unthrottled, sarMult)
	r.liveBook.queue.pushAtClose(liveTarget)
	if r.shadowBook != nil {
		r.shadowBook.queue.pushAtClose(dec.unthrottled)
	}
	r.recordDay(i, liveDayRet, liveTarget, filledW)
}

func (r *backtestRunner) resolveLiveTarget(i int, unthrottled map[string]float64, sarMult float64) map[string]float64 {
	liveTarget := unthrottled
	if sarMult < 1.0 {
		liveTarget = applyExposureCaps(scaleWeights(unthrottled, sarMult), r.spec.cfg.SingleETFCap, r.spec.cfg.GrossCap)
	}
	if r.spec.mode == ModeBenchmark6040 && !isMonthStart(r.spec.market.Dates, i) {
		return nil
	}
	if r.spec.mode == ModeStandaloneRPERC && !r.spec.sig.rp[i].Rebalanced {
		return nil
	}
	if r.spec.mode == ModeStandaloneQMSector && !r.spec.sig.qm[i].Rebalanced {
		return nil
	}
	return liveTarget
}

func (r *backtestRunner) recordDay(i int, liveDayRet float64, liveTarget, filledW map[string]float64) {
	r.evalDates = append(r.evalDates, r.spec.market.Dates[i])
	r.dailyRet = append(r.dailyRet, liveDayRet)
	r.dailyRf = append(r.dailyRf, r.spec.market.RfAnnual[i]/252.0)
	r.eqCurve = append(r.eqCurve, r.liveBook.equity)
	if liveTarget != nil {
		r.targetLog = append(r.targetLog, cloneWeightMap(liveTarget))
	} else {
		r.targetLog = append(r.targetLog, cloneWeightMap(filledW))
	}
	r.filledLog = append(r.filledLog, filledW)
	if rcErr := r.spec.sig.rp[i].MaxRCErr; rcErr > r.ercMaxErr {
		r.ercMaxErr = rcErr
	}
	r.mdiSum += r.spec.sig.cta[i].MDI100
	smt := r.spec.sig.smtStats[i].SMT
	if smt > r.maxSMT {
		r.maxSMT = smt
	}
	if smt > r.spec.cfg.SMTThreshold {
		r.smtTriggerDays++
	}
}

func (r *backtestRunner) finalize() SimResult {
	if math.IsInf(r.maxSMT, -1) {
		r.maxSMT = 0
	}
	return SimResult{
		Metrics:       r.computeMetrics(),
		Dates:         r.evalDates,
		DailyReturns:  r.dailyRet,
		EquityCurve:   r.eqCurve,
		TargetWeights: r.targetLog,
		FilledWeights: r.filledLog,
	}
}

func (r *backtestRunner) computeMetrics() StrategyMetrics {
	name := string(r.spec.mode)
	costBpsRT := r.spec.costBpsRT
	n := len(r.dailyRet)
	if n == 0 {
		return StrategyMetrics{Name: name, CostBpsRT: costBpsRT}
	}
	finalEq := r.eqCurve[n-1]
	years := float64(n) / 252.0
	cagr := math.Pow(math.Max(finalEq, 1e-12), 1.0/years) - 1.0
	rfIdx := 1.0
	excess := make([]float64, n)
	for i := 0; i < n; i++ {
		rfIdx *= 1.0 + r.dailyRf[i]
		excess[i] = r.dailyRet[i] - r.dailyRf[i]
	}
	rfCAGR := math.Pow(math.Max(rfIdx, 1e-12), 1.0/years) - 1.0
	sharpe := 0.0
	if exStd := sampleStd(excess); exStd > 1e-12 {
		sharpe = (sampleMean(excess) / exStd) * math.Sqrt(252.0)
	}
	cfg := r.spec.cfg
	boot := BlockBootstrapMDD(r.dailyRet, cfg.BootstrapPaths, cfg.BootstrapBlockLen, cfg.BootstrapSeed)
	return StrategyMetrics{
		Name:              name,
		CostBpsRT:         costBpsRT,
		StartDate:         r.evalDates[0],
		EndDate:           r.evalDates[n-1],
		TradingDays:       n,
		CAGR:              cagr,
		RfCAGR:            rfCAGR,
		ExRf:              cagr - rfCAGR,
		AnnVol:            sampleStd(r.dailyRet) * math.Sqrt(252.0),
		SharpeRf:          sharpe,
		MDD:               -MaxDrawdownDepth(r.dailyRet),
		BootstrappedMDD50: -boot.MedianMDD,
		BootstrappedMDD90: -boot.P90MDD,
		ExTop3DaysCAGR:    computeExTop3CAGR(r.dailyRet, years),
		NeweyWestT:        NeweyWestTStat(excess),
		TurnoverPerYr:     r.liveBook.totalTurnover / years,
		AvgGross:          r.liveBook.sumGross / float64(r.liveBook.days),
		MaxSingleETFGross: r.liveBook.maxSingleETF,
		MaxConserveErr:    r.liveBook.maxConserveErr,
		ERCMaxRCErr:       r.ercMaxErr,
		SARTriggerCount:   r.sar.TriggerCount,
		SARRestartCount:   r.sar.RestartCount,
		SARThrottledDays:  r.sar.ThrottledDay,
		AvgMDI100:         r.mdiSum / float64(n),
		MaxSMT:            r.maxSMT,
		SMTTriggerDays:    r.smtTriggerDays,
		YearlyReturns:     computeYearlyReturns(r.evalDates, r.dailyRet),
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
	sort.Slice(idx, func(i, j int) bool { return dailyRet[idx[i]] > dailyRet[idx[j]] })
	skip := make(map[int]bool, 3)
	for k := 0; k < 3 && k < n; k++ {
		skip[idx[k]] = true
	}
	eq := 1.0
	for i, r := range dailyRet {
		if !skip[i] {
			eq *= 1.0 + r
		}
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
