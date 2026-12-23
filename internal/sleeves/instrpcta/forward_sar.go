package instrpcta

import (
	"fmt"
	"math"
	"time"

	regimedetector "github.com/KimSeogyu/parangsae/internal/sleeves/regimedetector"
)

type carryAcc struct {
	sum7, sum30, sumBasis float64
	cnt7, cnt30, cntBasis int
}

func computeCarryOverlayReadout(market AlignedMarket, asOfUTC time.Time, cfg EngineConfig) CarryOverlayReadout {
	endMS := asOfUTC.UnixMilli()
	rfPct := 0.0
	if len(market.RfAnnual) > 0 {
		rfPct = market.RfAnnual[len(market.RfAnnual)-1] * 100.0
	}
	perSym := make([]CarrySymbolStatus, 0, len(FundingSymbols))
	var acc carryAcc
	for _, sym := range FundingSymbols {
		st := computeSymbolCarry(sym, market.RegimeData.Funding[sym], market.RegimeData.LiveBasis[sym], endMS)
		if st.Funding7dAPR != 0 {
			acc.sum7 += st.Funding7dAPR
			acc.cnt7++
		}
		if st.Funding30dAPR != 0 {
			acc.sum30 += st.Funding30dAPR
			acc.cnt30++
		}
		if st.IndexPrice > 0 {
			acc.sumBasis += st.BasisBps
			acc.cntBasis++
		}
		perSym = append(perSym, st)
	}
	return buildCarryReadout(acc, rfPct, perSym, cfg.CarrySpreadGatePct)
}

func computeSymbolCarry(sym string, pts []regimedetector.FundingPoint, bp regimedetector.LiveBasisPoint, endMS int64) CarrySymbolStatus {
	const msPerDay int64 = 24 * 60 * 60 * 1000
	const annFactor = 3.0 * 365.0 * 100.0
	start7MS := endMS - 7*msPerDay
	start30MS := endMS - 30*msPerDay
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
	f7, f30 := 0.0, 0.0
	if n7 > 0 {
		f7 = (s7 / float64(n7)) * annFactor
	}
	if n30 > 0 {
		f30 = (s30 / float64(n30)) * annFactor
	}
	return CarrySymbolStatus{
		Symbol:        sym,
		Funding7dAPR:  f7,
		Funding30dAPR: f30,
		BasisBps:      bp.BasisBps,
		MarkPrice:     bp.MarkPrice,
		IndexPrice:    bp.IndexPrice,
	}
}

func buildCarryReadout(acc carryAcc, rfPct float64, perSym []CarrySymbolStatus, gateMin float64) CarryOverlayReadout {
	avg7 := safeMean(acc.sum7, acc.cnt7)
	avg30 := safeMean(acc.sum30, acc.cnt30)
	avgBasis := safeMean(acc.sumBasis, acc.cntBasis)
	spread := avg7 - rfPct
	return CarryOverlayReadout{
		CarryOverlayGate:   acc.cnt7 > 0 && acc.cntBasis > 0 && spread >= gateMin && avgBasis >= 0.0,
		Binance7dFunding:   avg7,
		Binance30dFunding:  avg30,
		RfPct:              rfPct,
		CarrySpreadAPRPct:  spread,
		LiveBasisBps:       avgBasis,
		SpreadGateMinPct:   gateMin,
		MixedIntoOptimizer: false,
		PerSymbol:          perSym,
	}
}

func safeMean(sum float64, cnt int) float64 {
	if cnt <= 0 {
		return 0.0
	}
	return sum / float64(cnt)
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
		if d > targetDate {
			break
		}
		idx = i
	}
	return idx
}

type mtmReturnInput struct {
	market           AlignedMarket
	prevIdx          int
	currIdx          int
	heldWeights      map[string]float64
	priorFillWeights map[string]float64
	costBpsRT        float64
}

func computeMarkToMarketPeriodReturn(in mtmReturnInput) float64 {
	assetRet := 0.0
	for _, sym := range AllETFSymbols {
		w := in.heldWeights[sym]
		if w == 0 {
			continue
		}
		bars := in.market.Bars[sym]
		p0 := bars[in.prevIdx].AdjClose
		p1 := bars[in.currIdx].AdjClose
		if p0 > 0 && p1 > 0 {
			assetRet += w * (p1/p0 - 1.0)
		}
	}
	rfFactor := 1.0
	for k := in.prevIdx + 1; k <= in.currIdx; k++ {
		rfFactor *= 1.0 + in.market.RfAnnual[k]/252.0
	}
	idle := math.Max(1.0-weightMapGross(in.heldWeights), 0.0)
	rfIncome := idle * (rfFactor - 1.0)
	cost := weightMapTurnover(in.priorFillWeights, in.heldWeights) * ((in.costBpsRT / 2.0) / 10000.0)
	return assetRet + rfIncome - cost
}

type sarAdvanceResult struct {
	liveEq   float64
	shadowEq float64
	sar      StopAndRestartState
	mult     float64
}

func advanceForwardSARState(market AlignedMarket, currIdx int, priorRows []LiveAllocationSnapshot, cfg EngineConfig) (sarAdvanceResult, error) {
	if len(priorRows) == 0 {
		return sarAdvanceResult{
			liveEq:   1.0,
			shadowEq: 1.0,
			sar:      StopAndRestartState{LivePeak: 1.0, ShadowTrough: 1.0},
			mult:     1.0,
		}, nil
	}
	prev := priorRows[len(priorRows)-1]
	prevLiveEq, prevShadowEq, sar := normalizePriorSAR(prev)
	currBarDate := market.Dates[currIdx]
	if prev.LastMarketBarDate == "" || prev.LastMarketBarDate >= currBarDate {
		mult := 1.0
		if sar.Throttled {
			mult = cfg.SARThrottleScale
		}
		return sarAdvanceResult{liveEq: prevLiveEq, shadowEq: prevShadowEq, sar: sar, mult: mult}, nil
	}
	prevIdx := findBarIndexAtOrBefore(market.Dates, prev.LastMarketBarDate)
	if prevIdx < 0 || prevIdx >= currIdx {
		return sarAdvanceResult{}, fmt.Errorf("prior market bar date %s not found before %s in live lookback", prev.LastMarketBarDate, currBarDate)
	}
	priorLiveFill, priorShadowFill := findPriorFills(priorRows, prev.LastMarketBarDate)
	prevShadowW := prev.ShadowTargetWeights
	if len(prevShadowW) == 0 {
		prevShadowW = prev.ETFTargetWeights
	}
	liveRet := computeMarkToMarketPeriodReturn(mtmReturnInput{
		market: market, prevIdx: prevIdx, currIdx: currIdx,
		heldWeights: prev.ETFTargetWeights, priorFillWeights: priorLiveFill, costBpsRT: cfg.ForwardCostBpsRT,
	})
	shadowRet := computeMarkToMarketPeriodReturn(mtmReturnInput{
		market: market, prevIdx: prevIdx, currIdx: currIdx,
		heldWeights: prevShadowW, priorFillWeights: priorShadowFill, costBpsRT: cfg.ForwardCostBpsRT,
	})
	liveEq := math.Max(prevLiveEq*(1.0+liveRet), 1e-12)
	shadowEq := math.Max(prevShadowEq*(1.0+shadowRet), 1e-12)
	mult := sar.Update(liveEq, shadowEq, cfg)
	return sarAdvanceResult{liveEq: liveEq, shadowEq: shadowEq, sar: sar, mult: mult}, nil
}

func normalizePriorSAR(prev LiveAllocationSnapshot) (float64, float64, StopAndRestartState) {
	liveEq := prev.LiveEquity
	if liveEq <= 0 {
		liveEq = 1.0
	}
	shadowEq := prev.ShadowEquity
	if shadowEq <= 0 {
		shadowEq = 1.0
	}
	sar := prev.SARState
	if sar.LivePeak <= 0 {
		sar.LivePeak = liveEq
	}
	if sar.ShadowTrough <= 0 {
		sar.ShadowTrough = shadowEq
	}
	return liveEq, shadowEq, sar
}

func findPriorFills(priorRows []LiveAllocationSnapshot, beforeDate string) (map[string]float64, map[string]float64) {
	for i := len(priorRows) - 2; i >= 0; i-- {
		if priorRows[i].LastMarketBarDate >= beforeDate {
			continue
		}
		liveFill := priorRows[i].ETFTargetWeights
		shadowFill := priorRows[i].ShadowTargetWeights
		if len(shadowFill) == 0 {
			shadowFill = liveFill
		}
		return liveFill, shadowFill
	}
	return nil, nil
}
