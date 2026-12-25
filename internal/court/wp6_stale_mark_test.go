package court

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func buildStaleMarkDataset(totalSessions, holdSessions int) ([]timeline.Fact, forward.ManifestMeta, spec.InstrumentID) {
	cal, _ := spec.CalendarByName("KRX")
	interner := spec.NewMutableInternerFrom(nil)
	staleID := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "000001"}
	freshID := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "000002"}
	kStale := interner.Intern(staleID, spec.BoardKOSPI)
	kFresh := interner.Intern(freshID, spec.BoardKOSPI)

	var facts []timeline.Fact
	seq := uint64(1)
	d := timeline.MakeDate(2024, time.January, 2)
	for i := 0; i < totalSessions; i++ {
		d = cal.NextOrSameTradingDay(d)
		if i < holdSessions {
			facts = append(facts, buildKRXBarFact(seq, d, kStale, 10_000+int64(i)*100, timeline.FactFlagBarVerifiedRaw))
			seq++
		}
		facts = append(facts, buildKRXBarFact(seq, d, kFresh, 20_000+int64(i)*100, timeline.FactFlagBarVerifiedRaw))
		seq++
		d = d.AddDays(1)
	}
	meta := forward.ManifestMeta{
		Split:                  "dev",
		AssetClass:             spec.AssetKRXEquity,
		BarInterval:            "1d",
		Interner:               interner,
		PresentKinds:           []timeline.FactKind{timeline.FactBar},
		TradableInstrumentKeys: []uint32{kStale, kFresh},
	}
	return facts, meta, staleID
}

type buySingleSymbolStrat struct {
	id     spec.InstrumentID
	bought bool
}

func (s *buySingleSymbolStrat) OnFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}
func (s *buySingleSymbolStrat) OnWarmupFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}
func (s *buySingleSymbolStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	if s.bought {
		return nil, nil
	}
	if _, _, ok := view.MarkPrice(s.id); !ok {
		return nil, nil
	}
	s.bought = true
	return []runtime.Intent{{
		IntentID:     "buy-" + s.id.NativeSymbol,
		Action:       runtime.IntentSubmit,
		Realm:        view.DefaultRealm(),
		InstrumentID: s.id,
		Side:         spec.SideBuy,
		OrderType:    spec.OrderMarket,
		TIF:          spec.TIFDay,
		Qty:          mustInt128(100),
	}}, nil
}
func (s *buySingleSymbolStrat) Ready() bool               { return true }
func (s *buySingleSymbolStrat) CanonicalSpec() string     { return "buy_single_symbol" }
func (s *buySingleSymbolStrat) Snapshot() ([]byte, error) { return nil, nil }
func (s *buySingleSymbolStrat) Restore([]byte) error      { return nil }

func TestWP6P2RejectsStaleVerifiedTerminalMark(t *testing.T) {
	facts, meta, staleID := buildStaleMarkDataset(10, 5)
	fac := newTestSplitFactFactory()
	fac.addDataset("dev.manifest.json", facts, meta)

	req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	req.StrategyFactory = func() runtime.Strategy { return &buySingleSymbolStrat{id: staleID} }

	v, err := Judge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != StatusRefuted || v.Propositions[1].Passed {
		t.Fatalf("stale terminal mark must refute P2, got status=%s p2=%+v", v.Status, v.Propositions[1])
	}
	if !strings.Contains(v.Propositions[1].Summary, "stale terminal mark") || !strings.Contains(v.Propositions[1].Counterexample, staleID.String()) {
		t.Fatalf("P2 failure must name stale terminal mark and %s, got %+v", staleID.String(), v.Propositions[1])
	}
}

func TestWP6P2StaleTerminalMarkBoundaryInKRXSessions(t *testing.T) {
	const totalSessions = 10
	limit := defaultMaxMarkSessions

	runWithHoldSessions := func(holdSessions int) Verdict {
		facts, meta, staleID := buildStaleMarkDataset(totalSessions, holdSessions)
		fac := newTestSplitFactFactory()
		fac.addDataset("dev.manifest.json", facts, meta)
		req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
		req.StrategyFactory = func() runtime.Strategy { return &buySingleSymbolStrat{id: staleID} }
		v, err := Judge(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	atBoundary := runWithHoldSessions(totalSessions - limit)
	if !atBoundary.Propositions[1].Passed {
		t.Fatalf("mark exactly %d sessions behind run_end must pass P2, got %+v", limit, atBoundary.Propositions[1])
	}

	beyondBoundary := runWithHoldSessions(totalSessions - limit - 1)
	if beyondBoundary.Status != StatusRefuted || beyondBoundary.Propositions[1].Passed {
		t.Fatalf("mark %d sessions behind run_end (> %d) must refute P2, got %+v", limit+1, limit, beyondBoundary.Propositions[1])
	}
	if !strings.Contains(beyondBoundary.Propositions[1].Summary, "stale terminal mark") {
		t.Fatalf("expected stale terminal mark summary, got %+v", beyondBoundary.Propositions[1])
	}
}
