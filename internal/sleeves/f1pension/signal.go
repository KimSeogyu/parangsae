package f1pension

import (
	"errors"
	"fmt"
	"math"
)

type spreadSpec struct {
	ms        *MarketSeries
	eqIdx     []int
	bdIdx     []int
	spreadRet []float64
	baseIdx   int
	endIdx    int
}

type rebalWindow struct {
	baseDate   string
	endIdx     int
	rebalMonth int
	diagOnly   bool
	skip       bool
}

func zeroWeightsMap() map[string]float64 {
	m := make(map[string]float64, len(TradeSymbols))
	for _, s := range TradeSymbols {
		m[s] = 0.0
	}
	return m
}

func EvaluateF1AtClose(ms *MarketSeries, t int) (SignalState, error) {
	if t < 0 || t >= len(ms.Dates) {
		return SignalState{}, fmt.Errorf("index %d out of range [0, %d)", t, len(ms.Dates))
	}
	eqIdx, err := resolveBasketIndices(ms, EquityBasket, "equity")
	if err != nil {
		return SignalState{}, err
	}
	bdIdx, err := resolveBasketIndices(ms, BondBasket, "bond")
	if err != nil {
		return SignalState{}, err
	}
	dateToIdx := buildDateIndex(ms.Dates[:t+1])
	spreadRet := computeDailySpreadReturns(ms, eqIdx, bdIdx, t)

	state, nextTD, err := initSignalState(ms.Dates[t])
	if err != nil {
		return SignalState{}, err
	}
	win, err := resolveRebalWindow(state, nextTD, t, dateToIdx)
	if err != nil || win.skip {
		return state, err
	}
	if win.diagOnly {
		return applyDiagStats(state, spreadSpec{
			ms:        ms,
			eqIdx:     eqIdx,
			bdIdx:     bdIdx,
			spreadRet: spreadRet,
			endIdx:    t,
		}, dateToIdx), nil
	}
	return applyRebalSignal(state, spreadSpec{
		ms:        ms,
		eqIdx:     eqIdx,
		bdIdx:     bdIdx,
		spreadRet: spreadRet,
		endIdx:    win.endIdx,
	}, win, dateToIdx), nil
}

func resolveBasketIndices(ms *MarketSeries, syms []string, label string) ([]int, error) {
	out := make([]int, len(syms))
	for i, s := range syms {
		idx, ok := ms.SymIndex[s]
		if !ok {
			return nil, fmt.Errorf("missing %s symbol %s", label, s)
		}
		out[i] = idx
	}
	return out, nil
}

func buildDateIndex(dates []string) map[string]int {
	dateToIdx := make(map[string]int, len(dates))
	for i, d := range dates {
		dateToIdx[d] = i
	}
	return dateToIdx
}

func computeDailySpreadReturns(ms *MarketSeries, eqIdx, bdIdx []int, t int) []float64 {
	spreadRet := make([]float64, t+1)
	for i := 1; i <= t; i++ {
		spreadRet[i] = basketReturn(ms, eqIdx, i-1, i) - basketReturn(ms, bdIdx, i-1, i)
	}
	return spreadRet
}

func basketReturn(ms *MarketSeries, idxs []int, baseIdx, endIdx int) float64 {
	sum := 0.0
	for _, s := range idxs {
		sum += ms.AdjClose[s][endIdx]/ms.AdjClose[s][baseIdx] - 1.0
	}
	return sum / float64(len(idxs))
}

func initSignalState(lastDate string) (SignalState, string, error) {
	nextTD, err := NextNYSETradingDay(lastDate)
	if err != nil {
		return SignalState{}, "", err
	}
	tdToEnd, err := TDToMonthEnd(nextTD)
	if err != nil {
		return SignalState{}, "", err
	}
	tdFromStart, err := TDFromMonthStart(nextTD)
	if err != nil {
		return SignalState{}, "", err
	}
	return SignalState{
		LastBarDate:      lastDate,
		NextTradingDay:   nextTD,
		TDToMonthEnd:     tdToEnd,
		TDFromMonthStart: tdFromStart,
		ActiveWindow:     tdToEnd <= 4 || tdFromStart <= 2,
		TargetWeights:    zeroWeightsMap(),
		CashWeight:       1.0,
	}, nextTD, nil
}

func resolveRebalWindow(state SignalState, nextTD string, t int, dateToIdx map[string]int) (rebalWindow, error) {
	if state.TDToMonthEnd <= 4 {
		return resolveMonthEndWindow(nextTD, t)
	}
	if state.TDFromMonthStart <= 2 {
		return resolveMonthStartWindow(nextTD, dateToIdx)
	}
	return rebalWindow{diagOnly: true}, nil
}

func resolveMonthEndWindow(nextTD string, t int) (rebalWindow, error) {
	baseDate, err := PrevMonthEndTradingDay(nextTD)
	if err != nil {
		return skipIfBeforeBounds(err)
	}
	nextTM, err := parseDateUTC(nextTD)
	if err != nil {
		return rebalWindow{}, err
	}
	return rebalWindow{baseDate: baseDate, endIdx: t, rebalMonth: int(nextTM.Month())}, nil
}

func resolveMonthStartWindow(nextTD string, dateToIdx map[string]int) (rebalWindow, error) {
	prevEndDate, err := PrevMonthEndTradingDay(nextTD)
	if err != nil {
		return skipIfBeforeBounds(err)
	}
	prevEndIdx, ok := dateToIdx[prevEndDate]
	if !ok {
		return rebalWindow{skip: true}, nil
	}
	baseDate, err := PrevMonthEndTradingDay(prevEndDate)
	if err != nil {
		return skipIfBeforeBounds(err)
	}
	prevTM, err := parseDateUTC(prevEndDate)
	if err != nil {
		return rebalWindow{}, err
	}
	return rebalWindow{baseDate: baseDate, endIdx: prevEndIdx, rebalMonth: int(prevTM.Month())}, nil
}

func skipIfBeforeBounds(err error) (rebalWindow, error) {
	if errors.Is(err, ErrBeforeCalendarBounds) {
		return rebalWindow{skip: true}, nil
	}
	return rebalWindow{}, err
}

func applyDiagStats(state SignalState, spec spreadSpec, dateToIdx map[string]int) SignalState {
	diagBase, err := PrevMonthEndTradingDay(state.LastBarDate)
	if err != nil {
		return state
	}
	diagBaseIdx, ok := dateToIdx[diagBase]
	if !ok || spec.endIdx < 20 {
		return state
	}
	spec.baseIdx = diagBaseIdx
	mtdSpread, sigma20d := computeSpreadAndSigma(spec)
	state.MTDSpread = mtdSpread
	state.Sigma20d = sigma20d
	if sigma20d > 0.0 {
		state.SignalZ = mtdSpread / sigma20d
	}
	return state
}

func applyRebalSignal(state SignalState, spec spreadSpec, win rebalWindow, dateToIdx map[string]int) SignalState {
	state.RebalMonth = win.rebalMonth
	baseIdx, ok := dateToIdx[win.baseDate]
	if !ok || win.endIdx < 20 || baseIdx >= win.endIdx {
		return state
	}
	spec.baseIdx = baseIdx
	mtdSpread, sigma20d := computeSpreadAndSigma(spec)
	state.MTDSpread = mtdSpread
	state.Sigma20d = sigma20d
	if sigma20d > 0.0 {
		state.SignalZ = mtdSpread / sigma20d
	}
	if sigma20d <= 0.0 || math.Abs(mtdSpread) <= sigma20d {
		return state
	}
	w, grossOut := buildContrarianWeights(mtdSpread > sigma20d, win.rebalMonth)
	state.Triggered = true
	state.TargetWeights = w
	state.GrossExposure = grossOut
	state.CashWeight = math.Max(0.0, 1.0-grossOut)
	return state
}

func buildContrarianWeights(shortEquity bool, rebalMonth int) (map[string]float64, float64) {
	gross := EquityGrossNonQ
	if rebalMonth == 3 || rebalMonth == 6 || rebalMonth == 9 || rebalMonth == 12 {
		gross = EquityGrossQtr
	}
	side := 0.5 * gross
	eqSign := 1.0
	bdSign := -1.0
	if shortEquity {
		eqSign = -1.0
		bdSign = 1.0
	}
	w := zeroWeightsMap()
	for _, s := range EquityBasket {
		w[s] = eqSign * side / float64(len(EquityBasket))
	}
	for _, s := range BondBasket {
		w[s] = bdSign * side / float64(len(BondBasket))
	}
	grossOut := 0.0
	for _, v := range w {
		grossOut += math.Abs(v)
	}
	return w, grossOut
}

func computeSpreadAndSigma(spec spreadSpec) (float64, float64) {
	mtdEq := basketReturn(spec.ms, spec.eqIdx, spec.baseIdx, spec.endIdx)
	mtdBd := basketReturn(spec.ms, spec.bdIdx, spec.baseIdx, spec.endIdx)
	mtdSpread := mtdEq - mtdBd
	sigma20d := sampleStd(spec.spreadRet[spec.endIdx-19:spec.endIdx+1]) * math.Sqrt(20.0)
	return mtdSpread, sigma20d
}

func sampleStd(xs []float64) float64 {
	n := len(xs)
	if n < 2 {
		return 0.0
	}
	mean := 0.0
	for _, v := range xs {
		mean += v
	}
	mean /= float64(n)
	ss := 0.0
	for _, v := range xs {
		d := v - mean
		ss += d * d
	}
	return math.Sqrt(ss / float64(n-1))
}
