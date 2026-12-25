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

func buildRightsMarkDataset(sessions int, grantIdx, exerciseIdx, stopUnderlyingAfterIdx int) ([]timeline.Fact, forward.ManifestMeta, spec.InstrumentID, spec.InstrumentID) {
	cal, _ := spec.CalendarByName("KRX")
	interner := spec.NewMutableInternerFrom(nil)
	parentID := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	benchID := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "000660"}
	entID := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930.RT"}
	kParent := interner.Intern(parentID, spec.BoardKOSPI)
	kBench := interner.Intern(benchID, spec.BoardKOSPI)

	var facts []timeline.Fact
	seq := uint64(1)
	d := timeline.MakeDate(2024, time.January, 2)
	subPx := mustInt128(6_000)

	for i := 0; i < sessions; i++ {
		d = cal.NextOrSameTradingDay(d)
		tsUs := cal.SessionCloseMicros(d)
		if i == grantIdx {
			ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs, IngestSeq: seq}
			facts = append(facts, timeline.NewCorpActionFact(ts, kParent, timeline.CorpActionPayload{
				Kind:                    timeline.CorpActionRightsEntitlement,
				EntitlementInstrumentID: entID.String(),
				Num:                     1,
				Den:                     2,
				CashPerShare:            subPx,
			}))
			seq++
		}
		if exerciseIdx >= 0 && i == exerciseIdx {
			ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs, IngestSeq: seq}
			facts = append(facts, timeline.NewCorpActionFact(ts, kParent, timeline.CorpActionPayload{
				Kind:                    timeline.CorpActionRightsExercise,
				EntitlementInstrumentID: entID.String(),
				Num:                     1,
				Den:                     1,
				CashPerShare:            subPx,
			}))
			seq++
		}
		if stopUnderlyingAfterIdx < 0 || i <= stopUnderlyingAfterIdx {
			facts = append(facts, buildKRXBarFact(seq, d, kParent, 10_000+int64(i)*50, timeline.FactFlagBarVerifiedRaw))
			seq++
		}
		facts = append(facts, buildKRXBarFact(seq, d, kBench, 50_000+int64(i)*50, timeline.FactFlagBarVerifiedRaw))
		seq++
		d = d.AddDays(1)
	}
	meta := forward.ManifestMeta{
		Split:                  "dev",
		AssetClass:             spec.AssetKRXEquity,
		BarInterval:            "1d",
		Interner:               interner,
		PresentKinds:           []timeline.FactKind{timeline.FactBar, timeline.FactCorpAction},
		TradableInstrumentKeys: []uint32{kParent, kBench},
	}
	return facts, meta, parentID, entID
}

type rightsHolderStrat struct {
	parentID     spec.InstrumentID
	sellAfterBuy bool
	bought       bool
	sold         bool
}

func (s *rightsHolderStrat) OnFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}
func (s *rightsHolderStrat) OnWarmupFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}
func (s *rightsHolderStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	if !s.bought {
		if _, _, ok := view.MarkPrice(s.parentID); !ok {
			return nil, nil
		}
		s.bought = true
		return []runtime.Intent{{
			IntentID:     "buy-parent",
			Action:       runtime.IntentSubmit,
			Realm:        view.DefaultRealm(),
			InstrumentID: s.parentID,
			Side:         spec.SideBuy,
			OrderType:    spec.OrderMarket,
			TIF:          spec.TIFDay,
			Qty:          mustInt128(10),
		}}, nil
	}
	if s.sellAfterBuy && !s.sold {
		pos := view.Position(view.DefaultRealm(), s.parentID)
		entID := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930.RT"}
		if pos.NetQty.Sign() > 0 && view.Position(view.DefaultRealm(), entID).NetQty.Sign() > 0 {
			s.sold = true
			return []runtime.Intent{{
				IntentID:     "sell-parent",
				Action:       runtime.IntentSubmit,
				Realm:        view.DefaultRealm(),
				InstrumentID: s.parentID,
				Side:         spec.SideSell,
				OrderType:    spec.OrderMarket,
				TIF:          spec.TIFDay,
				Qty:          pos.NetQty,
			}}, nil
		}
	}
	return nil, nil
}
func (s *rightsHolderStrat) Ready() bool               { return true }
func (s *rightsHolderStrat) CanonicalSpec() string     { return "rights_holder" }
func (s *rightsHolderStrat) Snapshot() ([]byte, error) { return nil, nil }
func (s *rightsHolderStrat) Restore([]byte) error      { return nil }

func TestW2P2AcceptsRecentRightsMarkedFromFreshUnderlying(t *testing.T) {
	facts, meta, parentID, _ := buildRightsMarkDataset(8, 6, -1, -1)
	fac := newTestSplitFactFactory()
	fac.addDataset("dev.manifest.json", facts, meta)

	req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	req.StrategyFactory = func() runtime.Strategy { return &rightsHolderStrat{parentID: parentID} }

	v, err := Judge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Propositions[1].Passed {
		t.Fatalf("recent rights entitlement with fresh underlying mark must pass P2, got %+v", v.Propositions[1])
	}
}

func TestW2P2RefutesRightsWithoutExpiryOrFreshUnderlying(t *testing.T) {
	t.Run("old grant without expiry or exercise", func(t *testing.T) {
		facts, meta, parentID, _ := buildRightsMarkDataset(8, 3, -1, -1)
		fac := newTestSplitFactFactory()
		fac.addDataset("dev.manifest.json", facts, meta)

		req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
		req.StrategyFactory = func() runtime.Strategy { return &rightsHolderStrat{parentID: parentID} }

		v, err := Judge(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if v.Status != StatusRefuted || v.Propositions[1].Passed {
			t.Fatalf("old rights entitlement without expiry or exercise must refute P2, got %+v", v.Propositions[1])
		}
		if !strings.Contains(v.Propositions[1].Summary, "without an expiry or exercise record") || !strings.Contains(v.Propositions[1].Counterexample, "granted=") {
			t.Fatalf("expected grant-age counterexample, got %+v", v.Propositions[1])
		}
	})

	t.Run("recent grant with stale underlying mark", func(t *testing.T) {
		facts, meta, parentID, entID := buildRightsMarkDataset(10, 4, -1, 5)
		fac := newTestSplitFactFactory()
		fac.addDataset("dev.manifest.json", facts, meta)

		req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
		req.StrategyFactory = func() runtime.Strategy {
			return &rightsHolderStrat{parentID: parentID, sellAfterBuy: true}
		}

		v, err := Judge(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if v.Status != StatusRefuted || v.Propositions[1].Passed {
			t.Fatalf("rights with stale underlying must refute P2, got %+v", v.Propositions[1])
		}
		wantSub := "symbol=" + entID.String() + " underlying=" + parentID.String()
		if !strings.Contains(v.Propositions[1].Summary, "stale terminal mark") || !strings.Contains(v.Propositions[1].Counterexample, wantSub) {
			t.Fatalf("expected stale terminal mark naming %q, got %+v", wantSub, v.Propositions[1])
		}
	})
}
