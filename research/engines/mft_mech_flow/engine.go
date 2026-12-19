package mft_mech_flow

import "math"

func SimulateWeights(md *MarketData, name string, costBpsRT float64, signalFn func(t int) []float64) SimResult {
	n := len(md.Dates)
	nSym := len(md.Symbols)
	oneWayCost := (costBpsRT / 2.0) / 10000.0

	shares := make([]float64, nSym)
	cash := 1.0
	equityPrev := 1.0

	var queue CausalFillQueue

	dailyRet := make([]float64, n)
	dailyTurnover := make([]float64, n)
	dailyGross := make([]float64, n)
	dailyActive := make([]bool, n)
	dailyCostDrag := make([]float64, n)
	heldWeights := make([][]float64, n)
	closeWeights := make([][]float64, n)

	maxConserveErr := 0.0
	maxSingleGross := 0.0

	for t := 0; t < n; t++ {
		if queue.CloseSlot.Active {
			queue.OpenSlot = queue.CloseSlot
			queue.CloseSlot = FillSlot{}
		}

		overnightPnL := 0.0
		if t > 0 {
			for s := 0; s < nSym; s++ {
				if shares[s] != 0.0 {
					overnightPnL += shares[s] * (md.AdjOpen[s][t] - md.AdjClose[s][t-1])
				}
			}
		}

		equityOpen := cash
		for s := 0; s < nSym; s++ {
			if shares[s] != 0.0 {
				equityOpen += shares[s] * md.AdjOpen[s][t]
			}
		}

		openErr := math.Abs(equityOpen - (equityPrev + overnightPnL))
		if openErr > maxConserveErr {
			maxConserveErr = openErr
		}

		if equityOpen <= 0.0 {
			panic("non-positive open equity in " + name)
		}

		tradedNotional := 0.0
		tradeCost := 0.0
		if queue.OpenSlot.Active {
			for s := 0; s < nSym; s++ {
				targetVal := queue.OpenSlot.Weights[s] * equityOpen
				curVal := shares[s] * md.AdjOpen[s][t]
				deltaVal := targetVal - curVal
				if deltaVal != 0.0 {
					shares[s] += deltaVal / md.AdjOpen[s][t]
					cash -= deltaVal
					tradedNotional += math.Abs(deltaVal)
				}
			}
			tradeCost = tradedNotional * oneWayCost
			cash -= tradeCost
			dailyTurnover[t] = tradedNotional / equityOpen
			dailyCostDrag[t] = tradeCost / equityOpen
			queue.OpenSlot = FillSlot{}
		}

		equityPostOpen := cash
		grossNotional := 0.0
		wRow := make([]float64, nSym)
		for s := 0; s < nSym; s++ {
			posVal := shares[s] * md.AdjOpen[s][t]
			equityPostOpen += posVal
			grossNotional += math.Abs(posVal)
			wRow[s] = posVal
		}
		if equityPostOpen <= 0.0 {
			panic("non-positive post-open equity in " + name)
		}
		for s := 0; s < nSym; s++ {
			wRow[s] /= equityPostOpen
			if t >= md.DevStartIdx && t <= md.DevEndIdx {
				aw := math.Abs(wRow[s])
				if aw > maxSingleGross {
					maxSingleGross = aw
				}
			}
		}
		dailyGross[t] = grossNotional / equityPostOpen
		heldWeights[t] = wRow
		dailyActive[t] = dailyGross[t] > 1e-6

		postOpenErr := math.Abs(equityPostOpen - (equityOpen - tradeCost))
		if postOpenErr > maxConserveErr {
			maxConserveErr = postOpenErr
		}

		idleCash := math.Max(0.0, equityPostOpen-grossNotional)
		rfIncome := idleCash * md.RfDaily[t]
		cash += rfIncome

		intradayPnL := 0.0
		equityClose := cash
		cRow := make([]float64, nSym)
		for s := 0; s < nSym; s++ {
			if shares[s] != 0.0 {
				intradayPnL += shares[s] * (md.AdjClose[s][t] - md.AdjOpen[s][t])
				posClose := shares[s] * md.AdjClose[s][t]
				equityClose += posClose
				cRow[s] = posClose
			}
		}
		if equityClose <= 0.0 {
			panic("non-positive close equity in " + name)
		}
		for s := 0; s < nSym; s++ {
			cRow[s] /= equityClose
		}
		closeWeights[t] = cRow

		expectedClose := equityPrev + overnightPnL - tradeCost + rfIncome + intradayPnL
		conserveErr := math.Abs(equityClose - expectedClose)
		if conserveErr > maxConserveErr {
			maxConserveErr = conserveErr
		}

		dailyRet[t] = equityClose/equityPrev - 1.0
		equityPrev = equityClose

		nextW := signalFn(t)
		if nextW != nil {
			copied := make([]float64, nSym)
			copy(copied, nextW)
			queue.CloseSlot = FillSlot{Active: true, Weights: copied}
		}
	}

	return SimResult{
		Name:           name,
		CostBpsRT:      costBpsRT,
		DailyRet:       dailyRet,
		DailyTurnover:  dailyTurnover,
		DailyGross:     dailyGross,
		DailyActive:    dailyActive,
		HeldWeights:    heldWeights,
		CloseWeights:   closeWeights,
		DailyCostDrag:  dailyCostDrag,
		MaxConserveErr: maxConserveErr,
		MaxSingleGross: maxSingleGross,
	}
}

func SimulateSeparateNoCross(md *MarketData, name string, costBpsRT float64, sleeveCount int, signalFn func(t int) [][]float64) SimResult {
	n := len(md.Dates)
	nSym := len(md.Symbols)
	oneWayCost := (costBpsRT / 2.0) / 10000.0

	subShares := make([][]float64, sleeveCount)
	for k := 0; k < sleeveCount; k++ {
		subShares[k] = make([]float64, nSym)
	}
	cash := 1.0
	equityPrev := 1.0

	var queue MultiSleeveFillQueue

	dailyRet := make([]float64, n)
	dailyTurnover := make([]float64, n)
	dailyGross := make([]float64, n)
	dailyActive := make([]bool, n)
	dailyCostDrag := make([]float64, n)
	heldWeights := make([][]float64, n)
	closeWeights := make([][]float64, n)

	maxConserveErr := 0.0
	maxSingleGross := 0.0

	for t := 0; t < n; t++ {
		if queue.CloseSlot.Active {
			queue.OpenSlot = queue.CloseSlot
			queue.CloseSlot = MultiSleeveSlot{}
		}

		overnightPnL := 0.0
		if t > 0 {
			for k := 0; k < sleeveCount; k++ {
				for s := 0; s < nSym; s++ {
					if subShares[k][s] != 0.0 {
						overnightPnL += subShares[k][s] * (md.AdjOpen[s][t] - md.AdjClose[s][t-1])
					}
				}
			}
		}

		equityOpen := cash
		for k := 0; k < sleeveCount; k++ {
			for s := 0; s < nSym; s++ {
				if subShares[k][s] != 0.0 {
					equityOpen += subShares[k][s] * md.AdjOpen[s][t]
				}
			}
		}

		openErr := math.Abs(equityOpen - (equityPrev + overnightPnL))
		if openErr > maxConserveErr {
			maxConserveErr = openErr
		}

		if equityOpen <= 0.0 {
			panic("non-positive open equity in " + name)
		}

		tradedNotional := 0.0
		tradeCost := 0.0
		if queue.OpenSlot.Active {
			for k := 0; k < sleeveCount; k++ {
				for s := 0; s < nSym; s++ {
					targetVal := queue.OpenSlot.SleeveWeights[k][s] * equityOpen
					curVal := subShares[k][s] * md.AdjOpen[s][t]
					deltaVal := targetVal - curVal
					if deltaVal != 0.0 {
						subShares[k][s] += deltaVal / md.AdjOpen[s][t]
						cash -= deltaVal
						tradedNotional += math.Abs(deltaVal)
					}
				}
			}
			tradeCost = tradedNotional * oneWayCost
			cash -= tradeCost
			dailyTurnover[t] = tradedNotional / equityOpen
			dailyCostDrag[t] = tradeCost / equityOpen
			queue.OpenSlot = MultiSleeveSlot{}
		}

		netPos := make([]float64, nSym)
		equityPostOpen := cash
		for k := 0; k < sleeveCount; k++ {
			for s := 0; s < nSym; s++ {
				if subShares[k][s] != 0.0 {
					v := subShares[k][s] * md.AdjOpen[s][t]
					netPos[s] += v
					equityPostOpen += v
				}
			}
		}
		if equityPostOpen <= 0.0 {
			panic("non-positive post-open equity in " + name)
		}

		grossNotional := 0.0
		wRow := make([]float64, nSym)
		for s := 0; s < nSym; s++ {
			grossNotional += math.Abs(netPos[s])
			wRow[s] = netPos[s] / equityPostOpen
			if t >= md.DevStartIdx && t <= md.DevEndIdx {
				aw := math.Abs(wRow[s])
				if aw > maxSingleGross {
					maxSingleGross = aw
				}
			}
		}
		dailyGross[t] = grossNotional / equityPostOpen
		heldWeights[t] = wRow
		dailyActive[t] = dailyGross[t] > 1e-6

		postOpenErr := math.Abs(equityPostOpen - (equityOpen - tradeCost))
		if postOpenErr > maxConserveErr {
			maxConserveErr = postOpenErr
		}

		idleCash := math.Max(0.0, equityPostOpen-grossNotional)
		rfIncome := idleCash * md.RfDaily[t]
		cash += rfIncome

		intradayPnL := 0.0
		equityClose := cash
		cRow := make([]float64, nSym)
		for k := 0; k < sleeveCount; k++ {
			for s := 0; s < nSym; s++ {
				if subShares[k][s] != 0.0 {
					intradayPnL += subShares[k][s] * (md.AdjClose[s][t] - md.AdjOpen[s][t])
					posClose := subShares[k][s] * md.AdjClose[s][t]
					equityClose += posClose
					cRow[s] += posClose
				}
			}
		}
		if equityClose <= 0.0 {
			panic("non-positive close equity in " + name)
		}
		for s := 0; s < nSym; s++ {
			cRow[s] /= equityClose
		}
		closeWeights[t] = cRow

		expectedClose := equityPrev + overnightPnL - tradeCost + rfIncome + intradayPnL
		conserveErr := math.Abs(equityClose - expectedClose)
		if conserveErr > maxConserveErr {
			maxConserveErr = conserveErr
		}

		dailyRet[t] = equityClose/equityPrev - 1.0
		equityPrev = equityClose

		nextSW := signalFn(t)
		copied := make([][]float64, sleeveCount)
		for k := 0; k < sleeveCount; k++ {
			copied[k] = make([]float64, nSym)
			copy(copied[k], nextSW[k])
		}
		queue.CloseSlot = MultiSleeveSlot{Active: true, SleeveWeights: copied}
	}

	return SimResult{
		Name:           name,
		CostBpsRT:      costBpsRT,
		DailyRet:       dailyRet,
		DailyTurnover:  dailyTurnover,
		DailyGross:     dailyGross,
		DailyActive:    dailyActive,
		HeldWeights:    heldWeights,
		CloseWeights:   closeWeights,
		DailyCostDrag:  dailyCostDrag,
		MaxConserveErr: maxConserveErr,
		MaxSingleGross: maxSingleGross,
	}
}
