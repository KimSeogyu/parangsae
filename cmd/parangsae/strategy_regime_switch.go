package main

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type regimeSwitchStrat struct {
	trendWin             int
	volWin               int
	driftBps             int64
	vkospiStressX100     int64
	usdkrwStressX100     int64
	kr3yYieldStressBps   int64
	maxSeriesLagSessions int
	feed                 stratFeedState
	hist                 *barHistory
}

type regimeSwitchSnapshot struct {
	Feed stratFeedState `json:"feed"`
	Hist *barHistory    `json:"hist"`
}

type regimeIndicator struct {
	series    string
	wantUnit  timeline.MetricUnit
	threshold fixed.Int128
}

func newRegimeSwitchStrat(trendWin, volWin int, driftBps int64) *regimeSwitchStrat {
	return &regimeSwitchStrat{
		trendWin:             trendWin,
		volWin:               volWin,
		driftBps:             driftBps,
		vkospiStressX100:     2500,
		usdkrwStressX100:     145000,
		kr3yYieldStressBps:   400,
		maxSeriesLagSessions: 1,
	}
}

func newDefaultRegimeSwitchStrat() runtime.Strategy {
	return newRegimeSwitchStrat(20, 20, defaultRebalanceDriftB)
}

func (s *regimeSwitchStrat) ensureInit() {
	s.feed.ensureInit()
	if s.hist == nil {
		s.hist = newBarHistory(max(s.trendWin, s.volWin) + 2)
	}
}

func (s *regimeSwitchStrat) CanonicalSpec() string {
	return fmt.Sprintf(
		"kr_regime_switch_v1(trend=%d,vol=%d,drift_bps=%d,vkospi_x100=%d,usdkrw_x100=%d,kr3y_bps=%d,lag=%d)",
		s.trendWin, s.volWin, s.driftBps, s.vkospiStressX100, s.usdkrwStressX100, s.kr3yYieldStressBps, s.maxSeriesLagSessions,
	)
}

func (s *regimeSwitchStrat) Ready() bool {
	if s.hist == nil {
		return false
	}
	need := max(s.trendWin, s.volWin)
	for _, seq := range s.hist.BySymbol {
		if len(seq.Closes) > need {
			return true
		}
	}
	return false
}

func (s *regimeSwitchStrat) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	s.ensureInit()
	s.feed.onFact(ev.Value(), ev.AvailableTs(), view)
	return nil
}

func (s *regimeSwitchStrat) OnWarmupFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	if err := s.OnFact(ev, view); err != nil {
		return err
	}
	if ev.Value().Kind == timeline.FactBar {
		s.hist.ingestStep(s.feed.StepBars, true)
		s.feed.clearStep()
	}
	return nil
}

func (s *regimeSwitchStrat) Snapshot() ([]byte, error) {
	s.ensureInit()
	return json.Marshal(regimeSwitchSnapshot{Feed: s.feed, Hist: s.hist})
}

func (s *regimeSwitchStrat) Restore(data []byte) error {
	var snap regimeSwitchSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	s.feed = snap.Feed
	s.hist = snap.Hist
	s.ensureInit()
	s.hist.ensureScratch()
	return nil
}

func regimeThresholdX100(x100 int64) fixed.Int128 {
	v, err := fixed.Int128FromRaw(x100).MulDivTrunc(fixed.ScaleInt128, fixed.Int128FromRaw(100))
	if err != nil {
		return fixed.Int128FromRaw(math.MaxInt64)
	}
	return v
}

func regimeThresholdBps(bps int64) fixed.Int128 {
	v, err := fixed.Int128FromInt(bps)
	if err != nil {
		return fixed.Int128FromRaw(math.MaxInt64)
	}
	return v
}

func (s *regimeSwitchStrat) indicators() [3]regimeIndicator {
	return [3]regimeIndicator{
		{series: "VKOSPI", wantUnit: timeline.UnitINDEX, threshold: regimeThresholdX100(s.vkospiStressX100)},
		{series: "USDKRW", wantUnit: timeline.UnitINDEX, threshold: regimeThresholdX100(s.usdkrwStressX100)},
		{series: "KR_3Y_YIELD", wantUnit: timeline.UnitBPS, threshold: regimeThresholdBps(s.kr3yYieldStressBps)},
	}
}

func (s *regimeSwitchStrat) macroStress(availUs int64) (int, error) {
	stress := 0
	for _, ind := range s.indicators() {
		v, err := latestSeriesInt128(seriesQueryReq{
			feed:           &s.feed,
			seriesName:     ind.series,
			wantUnit:       ind.wantUnit,
			availUs:        availUs,
			maxLagSessions: s.maxSeriesLagSessions,
		})
		if err != nil {
			return 0, err
		}
		if v.Cmp(ind.threshold) >= 0 {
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
	scale := int64(fixed.BpsDenom)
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

func (s *regimeSwitchStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	s.ensureInit()
	s.hist.ingestStep(s.feed.StepBars, true)
	defer s.feed.clearStep()
	syms := s.hist.symbols()
	if len(syms) == 0 {
		return nil, nil
	}
	stress, err := s.macroStress(availUs)
	if err != nil {
		return nil, err
	}
	return rebalanceTargetOrders(availUs, view, rebalanceConfig{
		targetsBps: s.computeTargets(syms, stress),
		ids:        s.hist.IDs,
		scratch:    &s.hist.scratch,
		driftBps:   s.driftBps,
		tif:        spec.TIFMOC,
		feed:       &s.feed,
	})
}

func validateRegimeManifest(meta forward.ManifestMeta) error {
	if len(meta.SeriesIDs) == 0 {
		if slices.Contains(meta.PresentKinds, timeline.FactBar) && !slices.Contains(meta.PresentKinds, timeline.FactSeries) {
			return fmt.Errorf("%w: manifest missing macro series", errRegimeSeriesMissing)
		}
		return nil
	}
	strat := newRegimeSwitchStrat(20, 20, defaultRebalanceDriftB)
	for _, ind := range strat.indicators() {
		if !slices.Contains(meta.SeriesIDs, ind.series) {
			return fmt.Errorf("%w: no %s print in the manifest", errRegimeSeriesMissing, ind.series)
		}
	}
	return nil
}

func barFactIsTradedETF(meta forward.ManifestMeta, f timeline.Fact) bool {
	if meta.Interner == nil {
		return false
	}
	b, has := f.Bar()
	id, found := meta.Interner.InstrumentByKey(f.InstrumentKey)
	if !has || !found || id.MarketType != spec.MarketETF {
		return false
	}
	return isVerifiedTradedBar(stratBar{Flags: b.Flags, Volume: b.Volume, Close: b.Close})
}

func collectRegimeStreamSeries(meta forward.ManifestMeta, src runtime.FactSource) (map[string]bool, bool, error) {
	seen := make(map[string]bool)
	traded := false
	for f, ok := src.Next(); ok; f, ok = src.Next() {
		switch f.Kind {
		case timeline.FactBar:
			traded = traded || barFactIsTradedETF(meta, f)
		case timeline.FactSeries:
			if sm, has := f.SeriesMeta(); has {
				seen[sm.Series] = true
			}
		}
	}
	return seen, traded, src.Err()
}

func validateRegimeDevStream(meta forward.ManifestMeta, src runtime.FactSource) error {
	if src == nil {
		return nil
	}
	seen, traded, err := collectRegimeStreamSeries(meta, src)
	if err != nil {
		return err
	}
	strat := newRegimeSwitchStrat(20, 20, defaultRebalanceDriftB)
	for _, ind := range strat.indicators() {
		if traded && !seen[ind.series] {
			return fmt.Errorf("%w: no %s print in the stream", errRegimeSeriesMissing, ind.series)
		}
	}
	return nil
}
