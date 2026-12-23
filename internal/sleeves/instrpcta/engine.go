package instrpcta

import (
	"fmt"
	"math"

	regimedetector "github.com/KimSeogyu/parangsae/internal/sleeves/regimedetector"
)

type StrategyMode string

const (
	ModeInstRPCTA           StrategyMode = "INST_RP_CTA"
	ModeInstRPCTANoRiskLens StrategyMode = "INST_RP_CTA_NO_RISK_LENS"
	ModeEqualWeight3Sleeve  StrategyMode = "EQUAL_WEIGHT_3_SLEEVE"
	ModeBenchmark6040       StrategyMode = "60_40_BENCHMARK"
	ModeStandaloneRPERC     StrategyMode = "RP_ERC"
	ModeStandaloneCTASym    StrategyMode = "CTA_SYM_TREND"
	ModeStandaloneQMSector  StrategyMode = "QM_12_1M_SECTOR"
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
	q.closeSlot = fillOrder{weights: cloneWeightMap(target), active: true}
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

type openFillResult struct {
	tradedNotional float64
	cashDelta      float64
	gross          float64
	filledWeights  map[string]float64
}

func (b *ledgerBook) stepDay(market AlignedMarket, idx int, costBpsRT float64) (float64, map[string]float64) {
	prevEq := b.equity
	pnlOvernight := b.calcOvernightPnL(market, idx)
	eqOpen := prevEq + pnlOvernight

	target, hasOrder := b.queue.popForOpen()
	var fill openFillResult
	if hasOrder {
		fill = b.fillOpenOrders(market, idx, eqOpen, target)
	} else {
		fill = b.driftOpenWeights(market, idx, eqOpen)
	}

	cost := fill.tradedNotional * ((costBpsRT / 2.0) / 10000.0)
	b.cash += fill.cashDelta - cost
	if eqOpen > 0 {
		b.totalTurnover += fill.tradedNotional / eqOpen
	}

	idleFrac := math.Max(1.0-fill.gross, 0.0)
	rfIncome := idleFrac * (eqOpen - cost) * (market.RfAnnual[idx] / 252.0)
	b.cash += rfIncome

	pnlIntraday, posValueClose := b.calcCloseMark(market, idx)
	eqFlow := prevEq + pnlOvernight - cost + rfIncome + pnlIntraday
	eqBS := b.cash + posValueClose
	if conserveErr := math.Abs(eqBS - eqFlow); conserveErr > b.maxConserveErr {
		b.maxConserveErr = conserveErr
	}

	b.equity = eqBS
	b.sumGross += fill.gross
	b.days++
	if prevEq <= 0 {
		return 0.0, fill.filledWeights
	}
	return eqBS/prevEq - 1.0, fill.filledWeights
}

func (b *ledgerBook) calcOvernightPnL(market AlignedMarket, idx int) float64 {
	pnl := 0.0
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
		pnl += sh * (openP - prevClose)
	}
	return pnl
}

func (b *ledgerBook) fillOpenOrders(market AlignedMarket, idx int, eqOpen float64, target map[string]float64) openFillResult {
	res := openFillResult{filledWeights: make(map[string]float64, len(AllETFSymbols))}
	newShares := make(map[string]float64, len(AllETFSymbols))
	for _, sym := range AllETFSymbols {
		openP := market.Bars[sym][idx].AdjOpen
		oldSh := b.shares[sym]
		tw := target[sym]
		if oldSh == 0 && tw == 0 {
			continue
		}
		newSh := 0.0
		if openP > 0 && eqOpen > 0 && tw != 0 {
			newSh = (tw * eqOpen) / openP
		}
		deltaSh := newSh - oldSh
		if openP > 0 {
			res.tradedNotional += math.Abs(deltaSh) * openP
			res.cashDelta -= deltaSh * openP
		}
		if newSh != 0 {
			newShares[sym] = newSh
		}
		if tw != 0 {
			res.filledWeights[sym] = tw
		}
		absW := math.Abs(tw)
		res.gross += absW
		if absW > b.maxSingleETF {
			b.maxSingleETF = absW
		}
	}
	b.shares = newShares
	return res
}

func (b *ledgerBook) driftOpenWeights(market AlignedMarket, idx int, eqOpen float64) openFillResult {
	res := openFillResult{filledWeights: make(map[string]float64, len(AllETFSymbols))}
	for _, sym := range AllETFSymbols {
		sh := b.shares[sym]
		if sh == 0 {
			continue
		}
		openP := market.Bars[sym][idx].AdjOpen
		if eqOpen <= 0 || openP <= 0 {
			continue
		}
		w := (sh * openP) / eqOpen
		res.filledWeights[sym] = w
		absW := math.Abs(w)
		res.gross += absW
		if absW > b.maxSingleETF {
			b.maxSingleETF = absW
		}
	}
	return res
}

func (b *ledgerBook) calcCloseMark(market AlignedMarket, idx int) (float64, float64) {
	pnlIntraday, posValueClose := 0.0, 0.0
	for _, sym := range AllETFSymbols {
		sh := b.shares[sym]
		if sh == 0 {
			continue
		}
		bar := market.Bars[sym][idx]
		pnlIntraday += sh * (bar.AdjClose - bar.AdjOpen)
		posValueClose += sh * bar.AdjClose
	}
	return pnlIntraday, posValueClose
}

func (s *StopAndRestartState) Update(liveEq, shadowEq float64, cfg EngineConfig) float64 {
	if s.LivePeak <= 0 {
		s.LivePeak = liveEq
	}
	if !s.Throttled {
		s.updateActive(liveEq, shadowEq, cfg)
	} else {
		s.updateThrottled(liveEq, shadowEq, cfg)
	}
	if s.Throttled {
		s.ThrottledDay++
		return cfg.SARThrottleScale
	}
	return 1.0
}

func (s *StopAndRestartState) updateActive(liveEq, shadowEq float64, cfg EngineConfig) {
	if liveEq > s.LivePeak {
		s.LivePeak = liveEq
	}
	if s.LivePeak <= 0 {
		return
	}
	if liveEq/s.LivePeak-1.0 <= cfg.SARTriggerDD {
		s.Throttled = true
		s.ShadowTrough = shadowEq
		s.TriggerCount++
	}
}

func (s *StopAndRestartState) updateThrottled(liveEq, shadowEq float64, cfg EngineConfig) {
	if shadowEq < s.ShadowTrough || s.ShadowTrough <= 0 {
		s.ShadowTrough = shadowEq
	}
	if s.ShadowTrough <= 0 {
		return
	}
	if shadowEq/s.ShadowTrough-1.0 >= cfg.SARRecoveryPct {
		s.Throttled = false
		s.LivePeak = liveEq
		s.RestartCount++
	}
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
	spec := StructuralBreakSpec{MinW: cfg.SMTMinWindow, MaxW: cfg.SMTMaxWindow, Phi: cfg.SMTPhi}
	smtStats := make([]StructuralBreakStats, len(market.Dates))
	for i := range market.Dates {
		smtStats[i] = ComputeLogPriceStructuralBreak(spyCloses, i, spec)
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
