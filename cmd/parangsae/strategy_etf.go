package main

import (
	"encoding/json"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type etfCTAStrat struct {
	shortWin    int
	longWin     int
	volWin      int
	trailBps    int64
	feed        stratFeedState
	hist        *barHistory
	peaks       map[string]fixed.Int128
	stoppedPeak map[string]fixed.Int128
}

type etfCTASnapshot struct {
	Feed        stratFeedState          `json:"feed"`
	Hist        *barHistory             `json:"hist"`
	Peaks       map[string]fixed.Int128 `json:"peaks"`
	StoppedPeak map[string]fixed.Int128 `json:"stopped_peak"`
}

func newETFCTAStrat(shortWin, longWin, volWin int, trailBps int64) *etfCTAStrat {
	return &etfCTAStrat{shortWin: shortWin, longWin: longWin, volWin: volWin, trailBps: trailBps}
}

func newDefaultETFCTAStrat() runtime.Strategy {
	return newETFCTAStrat(5, 20, 20, 800)
}

func (s *etfCTAStrat) ensureInit() {
	s.feed.ensureInit()
	if s.hist == nil {
		s.hist = newBarHistory(max(s.longWin, s.volWin) + 2)
	}
	if s.peaks == nil {
		s.peaks = make(map[string]fixed.Int128)
	}
	if s.stoppedPeak == nil {
		s.stoppedPeak = make(map[string]fixed.Int128)
	}
}

func (s *etfCTAStrat) CanonicalSpec() string {
	return fmt.Sprintf("kr_etf_cta_v1(short=%d,long=%d,vol=%d,trail_bps=%d)", s.shortWin, s.longWin, s.volWin, s.trailBps)
}

func (s *etfCTAStrat) Ready() bool {
	if s.hist == nil {
		return false
	}
	need := max(s.longWin, s.volWin)
	for _, seq := range s.hist.BySymbol {
		if len(seq.Closes) > need {
			return true
		}
	}
	return false
}

func (s *etfCTAStrat) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	s.ensureInit()
	s.feed.onFact(ev.Value(), ev.AvailableTs(), view)
	return nil
}

func (s *etfCTAStrat) OnWarmupFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	if err := s.OnFact(ev, view); err != nil {
		return err
	}
	if ev.Value().Kind == timeline.FactBar {
		s.hist.ingestStep(s.feed.StepBars, true)
		s.feed.clearStep()
	}
	return nil
}

func (s *etfCTAStrat) Snapshot() ([]byte, error) {
	s.ensureInit()
	return json.Marshal(etfCTASnapshot{
		Feed:        s.feed,
		Hist:        s.hist,
		Peaks:       s.peaks,
		StoppedPeak: s.stoppedPeak,
	})
}

func (s *etfCTAStrat) Restore(data []byte) error {
	var snap etfCTASnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	s.feed = snap.Feed
	s.hist = snap.Hist
	s.peaks = snap.Peaks
	s.stoppedPeak = snap.StoppedPeak
	s.ensureInit()
	s.hist.ensureScratch()
	return nil
}

func (s *etfCTAStrat) checkCTATrailStop(sym string, closePx fixed.Int128, held bool) bool {
	if held {
		if peak, seen := s.peaks[sym]; !seen || closePx.Cmp(peak) > 0 {
			s.peaks[sym] = closePx
		}
		if peak := s.peaks[sym]; peak.Sign() > 0 {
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
	if closePx.Cmp(sp) < 0 {
		return true
	}
	delete(s.stoppedPeak, sym)
	return false
}

func (s *etfCTAStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	s.ensureInit()
	s.hist.ingestStep(s.feed.StepBars, true)
	defer s.feed.clearStep()
	syms := s.hist.symbols()
	active := s.hist.scratch.eligible[:0]
	vols := make(map[string]int64, len(syms))
	for _, sym := range syms {
		id := s.hist.IDs[sym]
		bar, ok := s.feed.LatestBars[id]
		if !ok || bar.Close.Sign() <= 0 || s.checkCTATrailStop(sym, bar.Close, longPositionQty(view, id).Sign() > 0) {
			continue
		}
		seq := s.hist.BySymbol[sym]
		sr, okS := seq.windowReturnBps(s.shortWin, 0)
		lr, okL := seq.windowReturnBps(s.longWin, 0)
		vol, okV := seq.realizedVolBps(s.volWin)
		if okS && okL && okV && vol > 0 && sr > 0 && lr > 0 {
			active = append(active, sym)
			vols[sym] = vol
		}
	}
	return rebalanceTargetOrders(availUs, view, rebalanceConfig{
		targetsBps: s.hist.scratch.inverseVolWeightsBps(vols, active),
		ids:        s.hist.IDs,
		scratch:    &s.hist.scratch,
		driftBps:   defaultRebalanceDriftB,
		tif:        spec.TIFMOC,
		feed:       &s.feed,
	})
}

type etfRiskParityStrat struct {
	volWin   int
	driftBps int64
	feed     stratFeedState
	hist     *barHistory
}

type etfRiskParitySnapshot struct {
	Feed stratFeedState `json:"feed"`
	Hist *barHistory    `json:"hist"`
}

func newETFRiskParityStrat(volWin int, driftBps int64) *etfRiskParityStrat {
	return &etfRiskParityStrat{volWin: volWin, driftBps: driftBps}
}

func newDefaultETFRiskParityStrat() runtime.Strategy {
	return newETFRiskParityStrat(20, defaultRebalanceDriftB)
}

func (s *etfRiskParityStrat) ensureInit() {
	s.feed.ensureInit()
	if s.hist == nil {
		s.hist = newBarHistory(s.volWin + 2)
	}
}

func (s *etfRiskParityStrat) CanonicalSpec() string {
	return fmt.Sprintf("kr_etf_risk_parity_v1(vol=%d,drift_bps=%d)", s.volWin, s.driftBps)
}

func (s *etfRiskParityStrat) Ready() bool {
	if s.hist == nil {
		return false
	}
	for _, seq := range s.hist.BySymbol {
		if len(seq.Closes) > s.volWin {
			return true
		}
	}
	return false
}

func (s *etfRiskParityStrat) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	s.ensureInit()
	s.feed.onFact(ev.Value(), ev.AvailableTs(), view)
	return nil
}

func (s *etfRiskParityStrat) OnWarmupFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	if err := s.OnFact(ev, view); err != nil {
		return err
	}
	if ev.Value().Kind == timeline.FactBar {
		s.hist.ingestStep(s.feed.StepBars, true)
		s.feed.clearStep()
	}
	return nil
}

func (s *etfRiskParityStrat) Snapshot() ([]byte, error) {
	s.ensureInit()
	return json.Marshal(etfRiskParitySnapshot{Feed: s.feed, Hist: s.hist})
}

func (s *etfRiskParityStrat) Restore(data []byte) error {
	var snap etfRiskParitySnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	s.feed = snap.Feed
	s.hist = snap.Hist
	s.ensureInit()
	s.hist.ensureScratch()
	return nil
}

func (s *etfRiskParityStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	s.ensureInit()
	s.hist.ingestStep(s.feed.StepBars, true)
	defer s.feed.clearStep()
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
	return rebalanceTargetOrders(availUs, view, rebalanceConfig{
		targetsBps: s.hist.scratch.inverseVolWeightsBps(vols, eligible),
		ids:        s.hist.IDs,
		scratch:    &s.hist.scratch,
		driftBps:   s.driftBps,
		tif:        spec.TIFMOC,
		feed:       &s.feed,
	})
}
