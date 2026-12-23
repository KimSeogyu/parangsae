package court

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type renamedMultiTradeStrat struct {
	name  string
	inner multiTradeStrat
}

func (s *renamedMultiTradeStrat) Name() string { return s.name }
func (s *renamedMultiTradeStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	return s.inner.OnDecision(ctx)
}

func TestHardening_HoldoutReplayBlockedOnRenameAndDummyPadding(t *testing.T) {
	devStream := buildSyntheticEdgeStream(2024)
	holdStream := buildSyntheticEdgeStream(2025)
	cfg := defaultCourtTestConfig()
	trialLog := canonicalTestLog(t)

	v1, err := Judge(TrialRequest{
		HypothesisID:    "hyp_1",
		PreregSHA256:    "prereg_1",
		TrialLog:        trialLog,
		Stream:          devStream,
		StrategyFactory: func() engine.Strategy { return &renamedMultiTradeStrat{name: "strat_v1"} },
		Config:          cfg,
		UnlockHoldout:   true,
		HoldoutStream:   holdStream,
	})
	if err != nil || v1.Status != StatusProvenValid {
		t.Fatalf("first unlock expected PROVEN_VALID, got err=%v:\n%s", err, FormatVerdict(v1))
	}

	if _, err := Judge(TrialRequest{
		HypothesisID:    "hyp_2",
		PreregSHA256:    "prereg_2",
		TrialLog:        trialLog,
		Stream:          devStream,
		StrategyFactory: func() engine.Strategy { return &renamedMultiTradeStrat{name: "strat_v2"} },
		Config:          cfg,
		UnlockHoldout:   true,
		HoldoutStream:   holdStream,
	}); !errors.Is(err, forward.ErrHoldoutAlreadyUsed) {
		t.Fatalf("strategy rename replay must fail with ErrHoldoutAlreadyUsed, got %v", err)
	}

	var paddedFacts []timeline.Fact
	lastAv, _ := holdStream.LastAvailable()
	for _, cf := range holdStream.CausalSlice(timeline.NewDecisionTime(lastAv.Micros())) {
		paddedFacts = append(paddedFacts, cf.Value())
	}
	padDate := timeline.MakeDate(2025, time.March, 5)
	paddedFacts = append(paddedFacts, mkCourtBarFact(9999, padDate, "PAD_SYM", 10_000, 10_000, true))
	paddedHold, err := timeline.NewStream(paddedFacts)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := Judge(TrialRequest{
		HypothesisID:    "hyp_3",
		PreregSHA256:    "prereg_3",
		TrialLog:        trialLog,
		Stream:          devStream,
		StrategyFactory: func() engine.Strategy { return &renamedMultiTradeStrat{name: "strat_v1"} },
		Config:          cfg,
		UnlockHoldout:   true,
		HoldoutStream:   paddedHold,
	}); !errors.Is(err, forward.ErrHoldoutAlreadyUsed) {
		t.Fatalf("dummy-padding replay with same strategy must fail with ErrHoldoutAlreadyUsed, got %v", err)
	}

	if _, err := Judge(TrialRequest{
		HypothesisID:    "hyp_4",
		PreregSHA256:    "prereg_4",
		TrialLog:        trialLog,
		Stream:          devStream,
		StrategyFactory: func() engine.Strategy { return &renamedMultiTradeStrat{name: "strat_v3"} },
		Config:          cfg,
		UnlockHoldout:   true,
		HoldoutStream:   paddedHold,
	}); !errors.Is(err, forward.ErrHoldoutAlreadyUsed) {
		t.Fatalf("dummy-padding + strategy rename replay must fail with ErrHoldoutAlreadyUsed, got %v", err)
	}
}

func TestHardening_P3DropTop1RefutesOutlierPlusLosingDustWithIdleInterest(t *testing.T) {
	var facts []timeline.Fact
	seq := uint64(1)
	cur := timeline.MakeDate(2024, time.January, 2)
	var tradingDays []timeline.Date
	for len(tradingDays) < 220 {
		if instrument.IsKRXTradingDay(cur) {
			tradingDays = append(tradingDays, cur)
		}
		cur = cur.AddDays(1)
	}
	for i, d := range tradingDays {
		winPx := int64(10_000)
		if i >= 4 {
			winPx = 50_000
		}
		dustPx := int64(10_000)
		if i >= 12 {
			dustPx = 9_900
		}
		facts = append(facts, mkCourtBarFact(seq, d, "WIN_A", winPx, winPx, true))
		seq++
		facts = append(facts, mkCourtBarFact(seq, d, "DUST_B", dustPx, dustPx, true))
		seq++
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	cfg := defaultCourtTestConfig()
	cfg.IdleCashRateBps = fixed.NewBps(500)
	q400, _ := fixed.QtyFromInt(400)
	q1, _ := fixed.QtyFromInt(1)

	stratFactory := func() engine.Strategy {
		return &funcTestStrat{
			name: "outlier_plus_dust",
			fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
				switch ctx.Date() {
				case tradingDays[0]:
					return []execution.OrderRequest{{ClientOrderID: "buy-win", Symbol: "WIN_A", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q400}}, nil
				case tradingDays[4]:
					return []execution.OrderRequest{{ClientOrderID: "sell-win", Symbol: "WIN_A", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q400}}, nil
				case tradingDays[8]:
					return []execution.OrderRequest{{ClientOrderID: "buy-dust", Symbol: "DUST_B", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q1}}, nil
				case tradingDays[12]:
					return []execution.OrderRequest{{ClientOrderID: "sell-dust", Symbol: "DUST_B", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q1}}, nil
				}
				return nil, nil
			},
		}
	}
	v, err := Judge(TrialRequest{
		HypothesisID:      "H_OUTLIER",
		PreregSHA256:      "sha_outlier",
		CumulativeTrialsM: 1,
		Stream:            stream,
		StrategyFactory:   stratFactory,
		Config:            cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if v.Propositions[2].Passed {
		t.Fatalf("single lucky outlier + losing dust trade must fail P3 drop-top-1:\n%s", FormatVerdict(v))
	}
}

func TestHardening_HoldoutDSREnforcedWithEffectiveM(t *testing.T) {
	devStream := buildSyntheticEdgeStream(2024)
	cfg := defaultCourtTestConfig()
	trialLog := canonicalTestLog(t)

	var holdFacts []timeline.Fact
	seq := uint64(1)
	cur := timeline.MakeDate(2025, time.March, 4)
	syms := []string{"001010", "001110"}
	cycle := []int64{10_000, 10_000, 10_000, 10_200, 10_200, 10_200, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000}
	for _, sym := range syms {
		for i, px := range cycle {
			for !instrument.IsKRXTradingDay(cur) {
				cur = cur.AddDays(1)
			}
			holdFacts = append(holdFacts, mkCourtBarFact(seq, cur, sym, px, px, true))
			seq++
			if i == 0 {
				ts := timeline.Timestamps{Event: timeline.NewEventTs(cur.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(cur.KSTMarketCloseMicros())}
				holdFacts = append(holdFacts, timeline.Fact{
					TS: ts, Seq: seq, Symbol: sym, Kind: timeline.FactDisclosure,
					Payload: pit.DisclosureRecord{RceptNo: "HR-" + sym + "-" + cur.Compact(), StockCode: sym, EventTs: ts.Event, AvailableTs: ts.Available},
				})
				seq++
			}
			cur = cur.AddDays(1)
		}
	}
	weakHold, err := timeline.NewStream(holdFacts)
	if err != nil {
		t.Fatal(err)
	}

	lowSellStrat := func() engine.Strategy {
		var held string
		var seen int
		return &funcTestStrat{
			name: "weak_hold_dsr",
			fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
				discs := ctx.ActiveDisclosures()
				if held == "" && len(discs) > seen {
					held = discs[len(discs)-1].StockCode
					seen = len(discs)
					q, _ := fixed.QtyFromInt(100)
					return []execution.OrderRequest{{ClientOrderID: "b-" + held + "-" + ctx.Date().Compact(), Symbol: held, Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q}}, nil
				}
				if held != "" {
					if b, ok := ctx.LatestBar(held); ok && b.RawClose.Ticks() >= 10_150*fixed.Scale {
						sym := held
						held = ""
						q, _ := fixed.QtyFromInt(100)
						return []execution.OrderRequest{{ClientOrderID: "s-" + sym + "-" + ctx.Date().Compact(), Symbol: sym, Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q}}, nil
					}
				}
				return nil, nil
			},
		}
	}

	v, err := Judge(TrialRequest{
		HypothesisID:    "H_WEAK_HOLD_DSR",
		PreregSHA256:    "prereg_weak_hold",
		TrialLog:        trialLog,
		Stream:          devStream,
		StrategyFactory: lowSellStrat,
		Config:          cfg,
		UnlockHoldout:   true,
		HoldoutStream:   weakHold,
	})
	if err != nil {
		t.Fatal(err)
	}
	if v.Holdout == nil || !v.Holdout.Evaluated {
		t.Fatalf("expected holdout to be evaluated, got:\n%s", FormatVerdict(v))
	}
	if v.Holdout.Appendix.DSR >= MinDeflatedSharpeProb {
		t.Fatalf("expected weak holdout stream to have DSR < %.2f, got %.4f", MinDeflatedSharpeProb, v.Holdout.Appendix.DSR)
	}
	if v.Status == StatusProvenValid || v.Propositions[3].Passed || !strings.Contains(v.Propositions[3].Summary, "holdout deflated sharpe") {
		t.Fatalf("Judge must refute holdout when Holdout.Appendix.DSR=%.4f < %.2f:\n%s", v.Holdout.Appendix.DSR, MinDeflatedSharpeProb, FormatVerdict(v))
	}
}

type collisionTypeA struct {
	V int `json:"v"`
}

type collisionTypeB struct {
	V int `json:"v"`
}

type unexportedFieldPayload struct {
	secret int
}

func TestHardening_MutateFutureFactPointersMeta_CanonicalHash_Overlap_And_DenseP1(t *testing.T) {
	d := timeline.MakeDate(2025, time.January, 2)
	av := timeline.NewAvailableTs(d.KSTMarketCloseMicros())
	p10, _ := fixed.PriceFromInt(10_000)
	v10, _ := fixed.QtyFromInt(10)

	origBar := pit.MarketBar{
		Date: d, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
		Interval: instrument.Interval1D, Session: instrument.SessionRegular, BarStartUs: d.KSTMarketOpenMicros(),
		RawOpen: p10, RawHigh: p10, RawLow: p10, RawClose: p10, PrevClose: p10, Volume: v10, VerifiedRaw: true,
	}
	ptrBar := origBar
	mutPtrBar := mutateFutureFact(timeline.Fact{Kind: timeline.FactBar, Symbol: "005930", Payload: &ptrBar}).Payload.(*pit.MarketBar)
	if ptrBar.RawClose != p10 {
		t.Fatalf("mutateFutureFact mutated caller *MarketBar in-place")
	}
	if mutPtrBar.RawClose == origBar.RawClose || mutPtrBar.Date == origBar.Date || mutPtrBar.Market == origBar.Market ||
		mutPtrBar.Interval == origBar.Interval || mutPtrBar.Session == origBar.Session || mutPtrBar.BarStartUs == origBar.BarStartUs {
		t.Fatalf("mutateFutureFact missed *MarketBar metadata: %+v", mutPtrBar)
	}

	origCA := ledger.CorpAction{Date: d, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: ledger.CorpSplit, Num: 2, Den: 1}
	mutCA := mutateFutureFact(timeline.Fact{Kind: timeline.FactCorpAction, Symbol: "005930", Payload: &origCA}).Payload.(*ledger.CorpAction)
	if mutCA.Date == origCA.Date || mutCA.Market == origCA.Market {
		t.Fatalf("mutateFutureFact missed *CorpAction metadata: %+v", mutCA)
	}

	origFund := pit.FundamentalRecord{Symbol: "005930", Metric: "OP", PeriodStart: d, PeriodEnd: d, ReportCode: "11011", FilingID: "", Unit: pit.UnitKRW, Value: 100, AvailableTs: av}
	mutFund := mutateFutureFact(timeline.Fact{Kind: timeline.FactFundamental, Symbol: "005930", Payload: &origFund}).Payload.(*pit.FundamentalRecord)
	if mutFund.PeriodStart == origFund.PeriodStart || mutFund.PeriodEnd == origFund.PeriodEnd || mutFund.Unit == origFund.Unit || mutFund.FilingID == "" {
		t.Fatalf("mutateFutureFact missed *FundamentalRecord metadata: %+v", mutFund)
	}

	origSer := pit.SeriesRecord{Date: d, Series: "VKOSPI", Unit: pit.UnitIndex, Value: 100, RevisionID: "r1", AvailableTs: av}
	mutSer := mutateFutureFact(timeline.Fact{Kind: timeline.FactSeries, Payload: &origSer}).Payload.(*pit.SeriesRecord)
	if mutSer.Date == origSer.Date || mutSer.Unit == origSer.Unit {
		t.Fatalf("mutateFutureFact missed *SeriesRecord metadata: %+v", mutSer)
	}

	ts := timeline.Timestamps{Event: timeline.NewEventTs(av.Micros()), Available: av}
	sTypeA, _ := timeline.NewStream([]timeline.Fact{{TS: ts, Seq: 1, Symbol: "A", Kind: timeline.FactDisclosure, Payload: collisionTypeA{V: 1}}})
	sTypeB, _ := timeline.NewStream([]timeline.Fact{{TS: ts, Seq: 1, Symbol: "A", Kind: timeline.FactDisclosure, Payload: collisionTypeB{V: 1}}})
	if canonicalStreamSHA256(sTypeA) == canonicalStreamSHA256(sTypeB) {
		t.Fatalf("canonicalStreamSHA256 collided distinct Go types with same JSON")
	}
	sSec1, _ := timeline.NewStream([]timeline.Fact{{TS: ts, Seq: 1, Symbol: "A", Kind: timeline.FactDisclosure, Payload: unexportedFieldPayload{secret: 1}}})
	sSec2, _ := timeline.NewStream([]timeline.Fact{{TS: ts, Seq: 1, Symbol: "A", Kind: timeline.FactDisclosure, Payload: unexportedFieldPayload{secret: 999}}})
	if canonicalStreamSHA256(sSec1) == canonicalStreamSHA256(sSec2) {
		t.Fatalf("canonicalStreamSHA256 ignored unexported struct fields")
	}

	dDev := timeline.MakeDate(2024, time.June, 1)
	devTs := timeline.Timestamps{Event: timeline.NewEventTs(dDev.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(dDev.KSTMarketCloseMicros())}
	devS, _ := timeline.NewStream([]timeline.Fact{{
		TS: devTs, Seq: 1, Symbol: "005930", Kind: timeline.FactDisclosure,
		Payload: pit.DisclosureRecord{RceptNo: "20240601000001", StockCode: "005930", EventTs: devTs.Event, AvailableTs: devTs.Available},
	}})
	holdPadRcept, _ := timeline.NewStream([]timeline.Fact{{
		TS: ts, Seq: 1, Symbol: "005930", Kind: timeline.FactDisclosure,
		Payload: pit.DisclosureRecord{RceptNo: " 20240601000001 ", StockCode: "005930", EventTs: ts.Event, AvailableTs: ts.Available},
	}})
	holdSup, _ := timeline.NewStream([]timeline.Fact{{
		TS: ts, Seq: 1, Symbol: "005930", Kind: timeline.FactDisclosure,
		Payload: event.ParsedDisclosure{RceptNo: "20250102000009", Supersedes: " 20240601000001 ", StockCode: "005930", EventDate: d, AvailableTs: ts.Available},
	}})
	holdStart := timeline.MakeDate(2025, time.January, 1)
	if pre := prevalidateHoldout(TrialRequest{HypothesisID: "h", PreregSHA256: "p", Config: engine.RunConfig{HoldoutStart: holdStart}, HoldoutStream: holdPadRcept}, devS); pre.ok {
		t.Fatalf("prevalidateHoldout missed whitespace-padded RceptNo overlap")
	}
	if pre := prevalidateHoldout(TrialRequest{HypothesisID: "h", PreregSHA256: "p", Config: engine.RunConfig{HoldoutStart: holdStart}, HoldoutStream: holdSup}, devS); pre.ok {
		t.Fatalf("prevalidateHoldout missed Supersedes overlap on ParsedDisclosure")
	}

	var twelveFacts []timeline.Fact
	cur := timeline.MakeDate(2024, time.May, 2)
	var dates []timeline.Date
	for len(dates) < 12 {
		if instrument.IsKRXTradingDay(cur) {
			dates = append(dates, cur)
			twelveFacts = append(twelveFacts, mkCourtBarFact(uint64(len(dates)), cur, "005930", 10_000+int64(len(dates))*100, 10_000, true))
		}
		cur = cur.AddDays(1)
	}
	twelveStream, err := timeline.NewStream(twelveFacts)
	if err != nil {
		t.Fatal(err)
	}
	var peekedLast atomic.Bool
	q1, _ := fixed.QtyFromInt(1)
	peekLastFactory := func() engine.Strategy {
		return &funcTestStrat{
			name: "peek_step_11",
			fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
				if ctx.Date() == dates[11] {
					if b, ok := ctx.LatestBar("005930"); ok && b.RawClose.Ticks() == (10_000+12*100)*fixed.Scale {
						peekedLast.Store(true)
					}
				}
				if ctx.Date() == dates[10] && peekedLast.Load() {
					return []execution.OrderRequest{{ClientOrderID: "peek-11", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q1}}, nil
				}
				return nil, nil
			},
		}
	}
	vPeek, err := Judge(TrialRequest{
		HypothesisID:      "H_PEEK_11",
		PreregSHA256:      "sha_peek_11",
		CumulativeTrialsM: 1,
		Stream:            twelveStream,
		Config:            defaultCourtTestConfig(),
		StrategyFactory:   peekLastFactory,
	})
	if err != nil {
		t.Fatal(err)
	}
	if vPeek.Propositions[0].Passed || !strings.Contains(vPeek.Propositions[0].Summary, "prefix changed") {
		t.Fatalf("dense P1 cutoff check must catch lookahead at step 11:\n%s", FormatVerdict(vPeek))
	}
}

func TestR2_03_CourtP3DropTop1DeterministicOnTiedSymbolPnL(t *testing.T) {
	p10k, _ := fixed.PriceFromInt(10_000)
	p20k, _ := fixed.PriceFromInt(20_000)
	q100, _ := fixed.QtyFromInt(100)
	qVol, _ := fixed.QtyFromInt(100_000)

	var facts []timeline.Fact
	var dates []timeline.Date
	cur := timeline.MakeDate(2024, time.January, 2)
	seq := uint64(1)
	for i := 0; i < 60; i++ {
		if i > 0 {
			cur = cur.AddDays(3)
		}
		dates = append(dates, cur)
		av := timeline.NewAvailableTs(cur.KSTMarketCloseMicros())
		pA := p10k
		if i >= 2 {
			pA = p20k
		}
		pB := p10k
		if i >= 55 {
			pB = p20k
		}
		for _, pair := range []struct {
			sym string
			px  fixed.Price
		}{{"SYM_A", pA}, {"SYM_B", pB}} {
			facts = append(facts, timeline.Fact{
				TS:     timeline.Timestamps{Event: timeline.NewEventTs(av.Micros()), Available: av},
				Seq:    seq,
				Symbol: pair.sym,
				Kind:   timeline.FactBar,
				Payload: pit.MarketBar{
					Date: cur, Symbol: pair.sym, Market: instrument.MarketKRXKOSPI,
					RawOpen: pair.px, RawHigh: pair.px, RawLow: pair.px, RawClose: pair.px, PrevClose: pair.px,
					Volume: qVol, VerifiedRaw: true,
				},
			})
			seq++
		}
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	cfg := defaultCourtTestConfig()
	cfg.IdleCashRateBps = fixed.NewBps(500)
	factory := func() engine.Strategy {
		return &funcTestStrat{
			name: "tied_symbols_r2_03",
			fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
				switch ctx.Date() {
				case dates[0]:
					return []execution.OrderRequest{{ClientOrderID: "a-b", Symbol: "SYM_A", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q100}}, nil
				case dates[2]:
					return []execution.OrderRequest{{ClientOrderID: "a-s", Symbol: "SYM_A", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q100}}, nil
				case dates[53]:
					return []execution.OrderRequest{{ClientOrderID: "b-b", Symbol: "SYM_B", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q100}}, nil
				case dates[55]:
					return []execution.OrderRequest{{ClientOrderID: "b-s", Symbol: "SYM_B", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q100}}, nil
				}
				return nil, nil
			},
		}
	}
	var firstSummary string
	for run := 0; run < 20; run++ {
		v, err := Judge(TrialRequest{
			HypothesisID:      "H_R2_03",
			PreregSHA256:      "sha_r2_03",
			CumulativeTrialsM: 1,
			Stream:            stream,
			Config:            cfg,
			StrategyFactory:   factory,
		})
		if err != nil {
			t.Fatal(err)
		}
		s := v.Propositions[2].Summary + "|" + v.Propositions[2].Counterexample
		if run == 0 {
			firstSummary = s
		} else if s != firstSummary {
			t.Fatalf("P3 drop-top-1 nondeterministic across runs: run0=%q vs run%d=%q", firstSummary, run, s)
		}
	}
}
