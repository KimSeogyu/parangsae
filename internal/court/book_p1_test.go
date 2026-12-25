package court

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestBookFactMutationsChangePayload(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.January, 2)
	cal, _ := spec.CalendarByName("NYSE")
	t0 := cal.SessionOpenMicros(d1)
	ts := timeline.Timestamps{SourceEvent: t0, SourceAvailable: t0, LocalReceived: t0, IngestSeq: 1}
	facts := []timeline.Fact{
		timeline.NewTradeTickFact(ts, 1, timeline.TradeTickPayload{Price: mustInt128(100), Qty: mustInt128(10), AggressorSide: 1, Sequence: 1}),
		timeline.NewQuoteL1Fact(ts, 1, timeline.QuoteL1Payload{BidPrice: mustInt128(99), BidQty: mustInt128(5), AskPrice: mustInt128(101), AskQty: mustInt128(5)}),
		timeline.NewBookL2SnapshotFact(ts, 1, 1, timeline.BookL2Payload{
			Bids: []timeline.BookLevel{{Price: mustInt128(99), Qty: mustInt128(5)}},
			Asks: []timeline.BookLevel{{Price: mustInt128(101), Qty: mustInt128(5)}},
		}),
	}
	for i, f := range facts {
		mut, err := mutateFutureFact(f)
		if err != nil {
			t.Fatalf("mutate[%d]: %v", i, err)
		}
		if mut.Slots == f.Slots && i < 2 {
			t.Fatalf("fact[%d] slots did not mutate", i)
		}
		if i == 2 && mut.BookSequence() == f.BookSequence() {
			t.Fatalf("book L2 sequence did not mutate")
		}
	}
}

func TestBookStreamP1CausalityAndP2P3BetaAudit(t *testing.T) {
	cal, _ := spec.CalendarByName("NYSE")
	t0 := cal.SessionOpenMicros(timeline.MakeDate(2024, time.January, 2))
	interner := spec.NewMutableInternerFrom(nil)
	id := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "AAPL"}
	k := interner.Intern(id, spec.BoardUS)
	mkTS := func(us int64, seq uint64) timeline.Timestamps {
		return timeline.Timestamps{SourceEvent: us, SourceAvailable: us, LocalReceived: us, IngestSeq: seq}
	}
	facts := []timeline.Fact{
		timeline.NewBookL2SnapshotFact(mkTS(t0, 1), k, 1, timeline.BookL2Payload{
			Bids: []timeline.BookLevel{{Price: mustInt128(99), Qty: mustInt128(20)}},
			Asks: []timeline.BookLevel{{Price: mustInt128(100), Qty: mustInt128(20)}},
		}),
		timeline.NewBookL2SnapshotFact(mkTS(t0+1_000_000, 2), k, 2, timeline.BookL2Payload{
			Bids: []timeline.BookLevel{{Price: mustInt128(101), Qty: mustInt128(20)}},
			Asks: []timeline.BookLevel{{Price: mustInt128(102), Qty: mustInt128(20)}},
		}),
		timeline.NewQuoteL1Fact(mkTS(t0+2_000_000, 3), k, timeline.QuoteL1Payload{
			BidPrice: mustInt128(105), BidQty: mustInt128(20), AskPrice: mustInt128(107), AskQty: mustInt128(20),
		}),
		timeline.NewTradeTickFact(mkTS(t0+3_000_000, 4), k, timeline.TradeTickPayload{
			Price: mustInt128(108), Qty: mustInt128(10), AggressorSide: 1, Sequence: 3,
		}),
	}
	fac := newTestSplitFactFactory()
	fac.addDataset("book.manifest.json", facts, forward.ManifestMeta{
		Split: "dev", AssetClass: spec.AssetUSEquity, BarInterval: "1d",
		Interner: interner, TradableInstrumentKeys: []uint32{k},
	})
	usRealm := spec.Realm{Env: spec.EnvBacktest, VenueID: spec.VenueIDUS, AccountID: "default"}
	req := defaultCourtTestRequest(t, fac, "book.manifest.json")
	req.Track = TrackBetaAudit
	req.AssetClass = spec.AssetUSEquity
	req.DefaultRealm = usRealm
	req.InitialCapital = map[spec.Realm]map[spec.AssetID]fixed.Int128{usRealm: {spec.AssetUSD: mustInt128(100_000)}}
	req.ReportingCurrency = spec.AssetUSD
	req.StrategyFactory = func() runtime.Strategy {
		step := 0
		return &funcTestStrat{
			name: "book_causal",
			fn: func(int64, runtime.PortfolioView) ([]runtime.Intent, error) {
				cur := step
				step++
				if cur == 0 {
					return []runtime.Intent{{
						IntentID: "buy-0", Action: runtime.IntentSubmit, Realm: usRealm, InstrumentID: id,
						Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustInt128(10),
					}}, nil
				}
				return nil, nil
			},
		}
	}
	v, err := Judge(context.Background(), req)
	if err != nil {
		t.Fatalf("Judge: %v", err)
	}
	if v.Status != StatusAuditPass {
		t.Fatalf("expected StatusAuditPass on pure L1/L2 stream, got %s: %+v", v.Status, v.Propositions)
	}
}

func TestBookStreamP1CatchesLeakyStrategy(t *testing.T) {
	cal, _ := spec.CalendarByName("NYSE")
	t0 := cal.SessionOpenMicros(timeline.MakeDate(2024, time.January, 2))
	interner := spec.NewMutableInternerFrom(nil)
	id := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "AAPL"}
	k := interner.Intern(id, spec.BoardUS)
	mkTS := func(us int64, seq uint64) timeline.Timestamps {
		return timeline.Timestamps{SourceEvent: us, SourceAvailable: us, LocalReceived: us, IngestSeq: seq}
	}
	facts := []timeline.Fact{
		timeline.NewBookL2SnapshotFact(mkTS(t0, 1), k, 1, timeline.BookL2Payload{
			Bids: []timeline.BookLevel{{Price: mustInt128(99), Qty: mustInt128(10)}},
			Asks: []timeline.BookLevel{{Price: mustInt128(100), Qty: mustInt128(10)}},
		}),
		timeline.NewQuoteL1Fact(mkTS(t0+1_000_000, 2), k, timeline.QuoteL1Payload{
			BidPrice: mustInt128(100), BidQty: mustInt128(10), AskPrice: mustInt128(101), AskQty: mustInt128(10),
		}),
		timeline.NewBookL2SnapshotFact(mkTS(t0+2_000_000, 3), k, 2, timeline.BookL2Payload{
			Bids: []timeline.BookLevel{{Price: mustInt128(104), Qty: mustInt128(10)}},
			Asks: []timeline.BookLevel{{Price: mustInt128(106), Qty: mustInt128(10)}},
		}),
	}
	fac := newTestSplitFactFactory()
	fac.addDataset("book.manifest.json", facts, forward.ManifestMeta{
		Split: "dev", AssetClass: spec.AssetUSEquity, BarInterval: "1d",
		Interner: interner, TradableInstrumentKeys: []uint32{k},
	})
	usRealm := spec.Realm{Env: spec.EnvBacktest, VenueID: spec.VenueIDUS, AccountID: "default"}
	var sawFuture atomic.Bool
	req := defaultCourtTestRequest(t, fac, "book.manifest.json")
	req.AssetClass = spec.AssetUSEquity
	req.DefaultRealm = usRealm
	req.InitialCapital = map[spec.Realm]map[spec.AssetID]fixed.Int128{usRealm: {spec.AssetUSD: mustInt128(100_000)}}
	req.ReportingCurrency = spec.AssetUSD
	req.StrategyFactory = func() runtime.Strategy {
		step := 0
		return &funcTestStrat{
			name: "book_leaky",
			onFact: func(ev timeline.Causal[timeline.Fact], _ runtime.PortfolioView) error {
				if bl, ok := ev.Value().BookL2(); ok && len(bl.Asks) > 0 && bl.Asks[0].Price.Cmp(mustInt128(105)) >= 0 {
					sawFuture.Store(true)
				}
				return nil
			},
			fn: func(int64, runtime.PortfolioView) ([]runtime.Intent, error) {
				cur := step
				step++
				if cur == 0 && sawFuture.Load() {
					return []runtime.Intent{{
						IntentID: "peek-buy", Action: runtime.IntentSubmit, Realm: usRealm, InstrumentID: id,
						Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustInt128(5),
					}}, nil
				}
				return nil, nil
			},
		}
	}
	v, err := Judge(context.Background(), req)
	if err != nil {
		t.Fatalf("Judge: %v", err)
	}
	if v.Status != StatusRefuted || v.Propositions[0].Passed {
		t.Fatalf("expected StatusRefuted with P1=false for leaky L2 strategy, got status=%s p1=%+v", v.Status, v.Propositions[0])
	}
}
