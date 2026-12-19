package f1_pension_rebal_forward

import (
	"errors"
	"fmt"
	"math"
)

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

	eqIdx := make([]int, len(EquityBasket))
	for i, s := range EquityBasket {
		idx, ok := ms.SymIndex[s]
		if !ok {
			return SignalState{}, fmt.Errorf("missing equity symbol %s", s)
		}
		eqIdx[i] = idx
	}
	bdIdx := make([]int, len(BondBasket))
	for i, s := range BondBasket {
		idx, ok := ms.SymIndex[s]
		if !ok {
			return SignalState{}, fmt.Errorf("missing bond symbol %s", s)
		}
		bdIdx[i] = idx
	}

	dateToIdx := make(map[string]int, t+1)
	for i := 0; i <= t; i++ {
		dateToIdx[ms.Dates[i]] = i
	}

	spreadRet := make([]float64, t+1)
	for i := 1; i <= t; i++ {
		eqR := 0.0
		for _, s := range eqIdx {
			eqR += ms.AdjClose[s][i]/ms.AdjClose[s][i-1] - 1.0
		}
		eqR /= float64(len(eqIdx))

		bdR := 0.0
		for _, s := range bdIdx {
			bdR += ms.AdjClose[s][i]/ms.AdjClose[s][i-1] - 1.0
		}
		bdR /= float64(len(bdIdx))
		spreadRet[i] = eqR - bdR
	}

	lastDate := ms.Dates[t]
	nextTD, err := NextNYSETradingDay(lastDate)
	if err != nil {
		return SignalState{}, err
	}
	tdToEnd, err := TDToMonthEnd(nextTD)
	if err != nil {
		return SignalState{}, err
	}
	tdFromStart, err := TDFromMonthStart(nextTD)
	if err != nil {
		return SignalState{}, err
	}
	nextTM, err := parseDateUTC(nextTD)
	if err != nil {
		return SignalState{}, err
	}

	active := tdToEnd <= 4 || tdFromStart <= 2
	w := zeroWeightsMap()
	state := SignalState{
		LastBarDate:      lastDate,
		NextTradingDay:   nextTD,
		TDToMonthEnd:     tdToEnd,
		TDFromMonthStart: tdFromStart,
		ActiveWindow:     active,
		TargetWeights:    w,
		GrossExposure:    0.0,
		CashWeight:       1.0,
	}

	var baseDate string
	var endIdx int
	var rebalMonth int
	if tdToEnd <= 4 {
		baseDate, err = PrevMonthEndTradingDay(nextTD)
		if err != nil {
			if errors.Is(err, ErrBeforeCalendarBounds) {
				return state, nil
			}
			return SignalState{}, err
		}
		endIdx = t
		rebalMonth = int(nextTM.Month())
	} else if tdFromStart <= 2 {
		prevEndDate, pErr := PrevMonthEndTradingDay(nextTD)
		if pErr != nil {
			if errors.Is(pErr, ErrBeforeCalendarBounds) {
				return state, nil
			}
			return SignalState{}, pErr
		}
		prevEndIdx, ok := dateToIdx[prevEndDate]
		if !ok {
			return state, nil
		}
		baseDate, err = PrevMonthEndTradingDay(prevEndDate)
		if err != nil {
			if errors.Is(err, ErrBeforeCalendarBounds) {
				return state, nil
			}
			return SignalState{}, err
		}
		prevTM, pErr := parseDateUTC(prevEndDate)
		if pErr != nil {
			return SignalState{}, pErr
		}
		endIdx = prevEndIdx
		rebalMonth = int(prevTM.Month())
	} else {
		diagBase, pErr := PrevMonthEndTradingDay(lastDate)
		if pErr != nil {
			return state, nil
		}
		diagBaseIdx, ok := dateToIdx[diagBase]
		if !ok || t < 20 {
			return state, nil
		}
		mtdSpread, sigma20d := computeSpreadAndSigma(ms, eqIdx, bdIdx, spreadRet, diagBaseIdx, t)
		state.MTDSpread = mtdSpread
		state.Sigma20d = sigma20d
		if sigma20d > 0.0 {
			state.SignalZ = mtdSpread / sigma20d
		}
		return state, nil
	}

	state.RebalMonth = rebalMonth
	baseIdx, ok := dateToIdx[baseDate]
	if !ok || endIdx < 20 || baseIdx >= endIdx {
		return state, nil
	}

	mtdSpread, sigma20d := computeSpreadAndSigma(ms, eqIdx, bdIdx, spreadRet, baseIdx, endIdx)
	state.MTDSpread = mtdSpread
	state.Sigma20d = sigma20d
	if sigma20d > 0.0 {
		state.SignalZ = mtdSpread / sigma20d
	}
	if sigma20d <= 0.0 || math.Abs(mtdSpread) <= sigma20d {
		return state, nil
	}

	gross := EquityGrossNonQ
	if rebalMonth == 3 || rebalMonth == 6 || rebalMonth == 9 || rebalMonth == 12 {
		gross = EquityGrossQtr
	}
	side := 0.5 * gross

	if mtdSpread > sigma20d {
		for _, s := range BondBasket {
			w[s] = side / float64(len(BondBasket))
		}
		for _, s := range EquityBasket {
			w[s] = -side / float64(len(EquityBasket))
		}
	} else {
		for _, s := range EquityBasket {
			w[s] = side / float64(len(EquityBasket))
		}
		for _, s := range BondBasket {
			w[s] = -side / float64(len(BondBasket))
		}
	}

	grossOut := 0.0
	for _, v := range w {
		grossOut += math.Abs(v)
	}
	state.Triggered = true
	state.TargetWeights = w
	state.GrossExposure = grossOut
	state.CashWeight = math.Max(0.0, 1.0-grossOut)
	return state, nil
}

func computeSpreadAndSigma(
	ms *MarketSeries,
	eqIdx []int,
	bdIdx []int,
	spreadRet []float64,
	baseIdx int,
	endIdx int,
) (float64, float64) {
	mtdEq := 0.0
	for _, s := range eqIdx {
		mtdEq += ms.AdjClose[s][endIdx]/ms.AdjClose[s][baseIdx] - 1.0
	}
	mtdEq /= float64(len(eqIdx))

	mtdBd := 0.0
	for _, s := range bdIdx {
		mtdBd += ms.AdjClose[s][endIdx]/ms.AdjClose[s][baseIdx] - 1.0
	}
	mtdBd /= float64(len(bdIdx))

	mtdSpread := mtdEq - mtdBd
	sigma20d := sampleStd(spreadRet[endIdx-19:endIdx+1]) * math.Sqrt(20.0)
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
