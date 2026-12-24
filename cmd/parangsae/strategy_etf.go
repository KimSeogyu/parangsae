package main

import (
	"math"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/pit"
)

type etfCTAStrat struct {
	shortWin    int
	longWin     int
	volWin      int
	trailBps    int64
	hist        *barHistory
	peaks       map[string]fixed.Price
	stoppedPeak map[string]fixed.Price
}

func (*etfCTAStrat) Name() string { return "kr_etf_cta_v1" }

func (s *etfCTAStrat) checkCTATrailStop(sym string, closePx fixed.Price, held bool) bool {
	if held {
		if peak, seen := s.peaks[sym]; !seen || closePx.Ticks() > peak.Ticks() {
			s.peaks[sym] = closePx
		}
		if peak := s.peaks[sym]; peak.Ticks() > 0 {
			dd, ok := clampedReturnBps(closePx, peak)
			if ok && dd <= -s.trailBps {
				s.stoppedPeak[sym] = peak
				return true
			}
		}
		return false
	}
	delete(s.peaks, sym)
	sp, stopped := s.stoppedPeak[sym]
	if !stopped {
		return false
	}
	if closePx.Ticks() < sp.Ticks() {
		return true
	}
	delete(s.stoppedPeak, sym)
	return false
}

func (s *etfCTAStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.hist == nil {
		s.hist = newBarHistory(max(s.longWin, s.volWin) + 2)
		s.peaks = make(map[string]fixed.Price)
		s.stoppedPeak = make(map[string]fixed.Price)
	}
	s.hist.ingest(ctx, true)
	syms := s.hist.symbols()
	active := s.hist.scratch.eligible[:0]
	vols := make(map[string]int64, len(syms))
	for _, sym := range syms {
		bar, ok := ctx.LatestBar(sym)
		if !ok || bar.RawClose.Ticks() <= 0 || s.checkCTATrailStop(sym, bar.RawClose, !ctx.PositionQty(sym).IsZero()) {
			continue
		}
		seq := s.hist.bySymbol[sym]
		sr, okS := seq.windowReturnBps(s.shortWin, 0)
		lr, okL := seq.windowReturnBps(s.longWin, 0)
		vol, okV := seq.realizedVolBps(s.volWin)
		if okS && okL && okV && vol > 0 && sr > 0 && lr > 0 {
			active = append(active, sym)
			vols[sym] = vol
		}
	}
	return rebalanceTargetOrders(ctx, rebalanceConfig{
		targetsBps: s.hist.scratch.inverseVolWeightsBps(vols, active),
		markets:    s.hist.markets,
		scratch:    &s.hist.scratch,
		driftBps:   defaultRebalanceDriftB,
		tif:        execution.TIFMOC,
	})
}

type etfRiskParityStrat struct {
	volWin   int
	driftBps int64
	hist     *barHistory
}

func (*etfRiskParityStrat) Name() string { return "kr_etf_risk_parity_v1" }

func (s *etfRiskParityStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.hist == nil {
		s.hist = newBarHistory(s.volWin + 2)
	}
	s.hist.ingest(ctx, true)
	syms := s.hist.symbols()
	vols := make(map[string]int64, len(syms))
	eligible := s.hist.scratch.eligible[:0]
	for _, sym := range syms {
		vol, ok := s.hist.realizedVolBps(sym, s.volWin)
		if !ok || vol <= 0 {
			continue
		}
		vols[sym] = vol
		eligible = append(eligible, sym)
	}
	return rebalanceTargetOrders(ctx, rebalanceConfig{
		targetsBps: s.hist.scratch.inverseVolWeightsBps(vols, eligible),
		markets:    s.hist.markets,
		scratch:    &s.hist.scratch,
		driftBps:   s.driftBps,
		tif:        execution.TIFMOC,
	})
}

type regimeSwitchStrat struct {
	trendWin             int
	volWin               int
	driftBps             int64
	vkospiStressX100     int64
	usdkrwStressX100     int64
	kr3yYieldStressBps   int64
	maxSeriesLagSessions int
	hist                 *barHistory
}

func (*regimeSwitchStrat) Name() string { return "kr_regime_switch_v1" }

type regimeIndicator struct {
	query     seriesQuery
	threshold int64
}

func (s *regimeSwitchStrat) indicators() [3]regimeIndicator {
	return [3]regimeIndicator{
		{seriesQuery{series: "VKOSPI", wantUnit: pit.UnitIndex, targetExp: -2}, s.vkospiStressX100},
		{seriesQuery{series: "USDKRW", wantUnit: pit.UnitIndex, targetExp: -2}, s.usdkrwStressX100},
		{seriesQuery{series: "KR_3Y_YIELD", wantUnit: pit.UnitBps, targetExp: 0}, s.kr3yYieldStressBps},
	}
}

func (s *regimeSwitchStrat) macroStress(ctx *engine.CausalContext) (int, error) {
	stress := 0
	for _, ind := range s.indicators() {
		v, err := latestSeriesScaled(ctx, ind.query, s.maxSeriesLagSessions)
		if err != nil {
			return 0, err
		}
		if v >= ind.threshold {
			stress++
		}
	}
	return stress, nil
}

func (s *regimeSwitchStrat) selectLowVolTarget(syms []string) map[string]int64 {
	targets := make(map[string]int64)
	lowSym, lowVol := "", int64(math.MaxInt64)
	for _, sym := range syms {
		if vol, ok := s.hist.realizedVolBps(sym, s.volWin); ok && vol > 0 && vol < lowVol {
			lowVol, lowSym = vol, sym
		}
	}
	if lowSym != "" {
		targets[lowSym] = 9000
	}
	return targets
}

func (s *regimeSwitchStrat) computeTargets(syms []string, stress int) map[string]int64 {
	if stress >= 2 {
		return s.selectLowVolTarget(syms)
	}
	var bull []string
	vols := make(map[string]int64)
	for _, sym := range syms {
		ret, okR := s.hist.windowReturnBps(sym, s.trendWin, 0)
		vol, okV := s.hist.realizedVolBps(sym, s.volWin)
		if okR && okV && vol > 0 && ret > 0 {
			bull = append(bull, sym)
			vols[sym] = vol
		}
	}
	scale := int64(10000)
	if stress == 1 {
		scale = 5000
	}
	targets := make(map[string]int64)
	for sym, w := range inverseVolWeightsBps(vols, bull) {
		if scaled := (w * scale) / fixed.BpsDenom; scaled > 0 {
			targets[sym] = scaled
		}
	}
	return targets
}

func (s *regimeSwitchStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.hist == nil {
		s.hist = newBarHistory(max(s.trendWin, s.volWin) + 2)
	}
	s.hist.ingest(ctx, true)
	syms := s.hist.symbols()
	if len(syms) == 0 {
		return nil, nil
	}
	stress, err := s.macroStress(ctx)
	if err != nil {
		return nil, err
	}
	return rebalanceTargetOrders(ctx, rebalanceConfig{
		targetsBps: s.computeTargets(syms, stress),
		markets:    s.hist.markets,
		scratch:    &s.hist.scratch,
		driftBps:   s.driftBps,
		tif:        execution.TIFMOC,
	})
}

type residualMomStrat struct {
	lookback int
	skip     int
	topK     int
	hist     *barHistory
}

func (*residualMomStrat) Name() string { return "kr_residual_mom_v1" }

func (s *residualMomStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.hist == nil {
		s.hist = newBarHistory(s.lookback + s.skip + 2)
	}
	s.hist.ingest(ctx, false)
	type scored struct {
		sym   string
		score int64
	}
	syms := s.hist.symbols()
	raw := make([]scored, 0, len(syms))
	var sum int64
	for _, sym := range syms {
		if ret, ok := s.hist.windowReturnBps(sym, s.lookback, s.skip); ok {
			raw = append(raw, scored{sym: sym, score: ret})
			sum += ret
		}
	}
	if len(raw) == 0 {
		return nil, nil
	}
	bench := sum / int64(len(raw))
	for i := range raw {
		raw[i].score -= bench
	}
	sort.Slice(raw, func(i, j int) bool {
		if raw[i].score != raw[j].score {
			return raw[i].score > raw[j].score
		}
		return raw[i].sym < raw[j].sym
	})
	k := min(s.topK, len(raw))
	targets := make(map[string]int64, k)
	weight := fixed.BpsDenom / int64(k)
	for i := 0; i < k; i++ {
		if raw[i].score > 0 {
			targets[raw[i].sym] = weight
		}
	}
	return rebalanceTargetOrders(ctx, rebalanceConfig{
		targetsBps: targets,
		markets:    s.hist.markets,
		scratch:    &s.hist.scratch,
		driftBps:   defaultRebalanceDriftB,
		tif:        execution.TIFDay,
	})
}
