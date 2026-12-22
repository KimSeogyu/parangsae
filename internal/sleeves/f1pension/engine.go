package f1pension

import (
	"fmt"
	"math"
)

type bookStepSpec struct {
	ms             *MarketSeries
	t              int
	pendingWeights map[string]float64
	costBpsRT      float64
}

func zeroBook() BookState {
	shares := make(map[string]float64, len(TradeSymbols))
	for _, s := range TradeSymbols {
		shares[s] = 0.0
	}
	return BookState{
		Equity: 1.0,
		Cash:   1.0,
		Shares: shares,
	}
}

func cloneBook(b BookState) (BookState, error) {
	if !isFinitePos(b.Equity) {
		return BookState{}, fmt.Errorf("non-positive persisted book equity: %.12f", b.Equity)
	}
	shares := make(map[string]float64, len(TradeSymbols))
	for _, s := range TradeSymbols {
		shares[s] = b.Shares[s]
	}
	return BookState{
		Equity: b.Equity,
		Cash:   b.Cash,
		Shares: shares,
	}, nil
}

func stepBookBar(book *BookState, spec bookStepSpec) (float64, float64, error) {
	equityPrev := book.Equity
	equityOpen, overnightPnL := markBookOpen(spec.ms, spec.t, book)
	maxErr := math.Abs(equityOpen - (equityPrev + overnightPnL))
	if !isFinitePos(equityOpen) {
		return 0.0, maxErr, fmt.Errorf("non-positive open equity %.12f on %s", equityOpen, spec.ms.Dates[spec.t])
	}

	tradedNotional, tradeCost := executePendingTrades(book, spec, equityOpen)
	turnover := tradedNotional / equityOpen

	equityPostOpen, grossNotional := markBookPostOpen(spec.ms, spec.t, book)
	if !isFinitePos(equityPostOpen) {
		return turnover, maxErr, fmt.Errorf("non-positive post-open equity %.12f on %s", equityPostOpen, spec.ms.Dates[spec.t])
	}
	maxErr = math.Max(maxErr, math.Abs(equityPostOpen-(equityOpen-tradeCost)))

	rfIncome := math.Max(0.0, equityPostOpen-grossNotional) * spec.ms.RfDaily[spec.t]
	book.Cash += rfIncome

	equityClose, intradayPnL := markBookClose(spec.ms, spec.t, book)
	if !isFinitePos(equityClose) {
		return turnover, maxErr, fmt.Errorf("non-positive close equity %.12f on %s", equityClose, spec.ms.Dates[spec.t])
	}
	expectedClose := equityPrev + overnightPnL - tradeCost + rfIncome + intradayPnL
	maxErr = math.Max(maxErr, math.Abs(equityClose-expectedClose))
	book.Equity = equityClose
	return turnover, maxErr, nil
}

func markBookOpen(ms *MarketSeries, t int, book *BookState) (float64, float64) {
	overnightPnL := 0.0
	equityOpen := book.Cash
	for _, s := range TradeSymbols {
		idx := ms.SymIndex[s]
		sh := book.Shares[s]
		if sh == 0.0 {
			continue
		}
		if t > 0 {
			overnightPnL += sh * (ms.AdjOpen[idx][t] - ms.AdjClose[idx][t-1])
		}
		equityOpen += sh * ms.AdjOpen[idx][t]
	}
	return equityOpen, overnightPnL
}

func executePendingTrades(book *BookState, spec bookStepSpec, equityOpen float64) (float64, float64) {
	if spec.pendingWeights == nil {
		return 0.0, 0.0
	}
	tradedNotional := 0.0
	for _, s := range TradeSymbols {
		idx := spec.ms.SymIndex[s]
		openPx := spec.ms.AdjOpen[idx][spec.t]
		deltaVal := spec.pendingWeights[s]*equityOpen - book.Shares[s]*openPx
		if deltaVal != 0.0 {
			book.Shares[s] += deltaVal / openPx
			book.Cash -= deltaVal
			tradedNotional += math.Abs(deltaVal)
		}
	}
	tradeCost := tradedNotional * ((spec.costBpsRT / 2.0) / 10000.0)
	book.Cash -= tradeCost
	return tradedNotional, tradeCost
}

func markBookPostOpen(ms *MarketSeries, t int, book *BookState) (float64, float64) {
	equityPostOpen := book.Cash
	grossNotional := 0.0
	for _, s := range TradeSymbols {
		idx := ms.SymIndex[s]
		posVal := book.Shares[s] * ms.AdjOpen[idx][t]
		equityPostOpen += posVal
		grossNotional += math.Abs(posVal)
	}
	return equityPostOpen, grossNotional
}

func markBookClose(ms *MarketSeries, t int, book *BookState) (float64, float64) {
	intradayPnL := 0.0
	equityClose := book.Cash
	for _, s := range TradeSymbols {
		idx := ms.SymIndex[s]
		sh := book.Shares[s]
		if sh != 0.0 {
			intradayPnL += sh * (ms.AdjClose[idx][t] - ms.AdjOpen[idx][t])
			equityClose += sh * ms.AdjClose[idx][t]
		}
	}
	return equityClose, intradayPnL
}
