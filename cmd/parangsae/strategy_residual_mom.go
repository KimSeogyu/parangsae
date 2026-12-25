package main

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type residualMomStrat struct {
	lookback int
	skip     int
	topK     int
	feed     stratFeedState
	hist     *barHistory
}

type residualMomSnapshot struct {
	Feed stratFeedState `json:"feed"`
	Hist *barHistory    `json:"hist"`
}

func newResidualMomStrat(lookback, skip, topK int) *residualMomStrat {
	return &residualMomStrat{lookback: lookback, skip: skip, topK: topK}
}

func newDefaultResidualMomStrat() runtime.Strategy {
	return newResidualMomStrat(20, 2, 3)
}

func (s *residualMomStrat) ensureInit() {
	s.feed.ensureInit()
	if s.hist == nil {
		s.hist = newBarHistory(s.lookback + s.skip + 2)
	}
}

func (s *residualMomStrat) CanonicalSpec() string {
	return fmt.Sprintf("kr_residual_mom_v1(lookback=%d,skip=%d,top_k=%d)", s.lookback, s.skip, s.topK)
}

func (s *residualMomStrat) Ready() bool {
	if s.hist == nil {
		return false
	}
	need := s.lookback + s.skip
	for _, seq := range s.hist.BySymbol {
		if len(seq.Closes) > need {
			return true
		}
	}
	return false
}

func (s *residualMomStrat) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	s.ensureInit()
	s.feed.onFact(ev.Value(), ev.AvailableTs(), view)
	return nil
}

func (s *residualMomStrat) OnWarmupFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	if err := s.OnFact(ev, view); err != nil {
		return err
	}
	if ev.Value().Kind == timeline.FactBar {
		s.hist.ingestStep(s.feed.StepBars, false)
		s.feed.clearStep()
	}
	return nil
}

func (s *residualMomStrat) Snapshot() ([]byte, error) {
	s.ensureInit()
	return json.Marshal(residualMomSnapshot{Feed: s.feed, Hist: s.hist})
}

func (s *residualMomStrat) Restore(data []byte) error {
	var snap residualMomSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	s.feed = snap.Feed
	s.hist = snap.Hist
	s.ensureInit()
	s.hist.ensureScratch()
	return nil
}

func (s *residualMomStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	s.ensureInit()
	s.hist.ingestStep(s.feed.StepBars, false)
	defer s.feed.clearStep()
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
	return rebalanceTargetOrders(availUs, view, rebalanceConfig{
		targetsBps: targets,
		ids:        s.hist.IDs,
		scratch:    &s.hist.scratch,
		driftBps:   defaultRebalanceDriftB,
		tif:        spec.TIFDay,
		feed:       &s.feed,
	})
}
