package court

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type bookCausalTestStrat struct {
	step int
}

func (s *bookCausalTestStrat) Name() string { return "book-causal-p1" }
func (s *bookCausalTestStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	cur := s.step
	s.step++
	if cur == 0 {
		return []execution.OrderRequest{{
			ClientOrderID: "buy-0", Symbol: "AAPL", Market: instrument.MarketUS,
			Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: execution.TIFIOC, Qty: mustQtyTest(10),
		}}, nil
	}
	if cur == 1 {
		if ob, ok := ctx.OrderBook("AAPL"); ok && len(ob.Bids) > 0 && ctx.PositionQty("AAPL").Ticks() > 0 {
			return []execution.OrderRequest{{
				ClientOrderID: "sell-1", Symbol: "AAPL", Market: instrument.MarketUS,
				Side: ledger.SideSell, Type: execution.OrderMarket, TIF: execution.TIFDay, Qty: mustQtyTest(5), ReduceOnly: true,
			}}, nil
		}
	}
	return nil, nil
}

func mustPxTest(v int64) fixed.Price {
	p, _ := fixed.PriceFromInt(v)
	return p
}

func mustQtyTest(v int64) fixed.Qty {
	q, _ := fixed.QtyFromInt(v)
	return q
}

func TestBookStreamDigestAndMutationSensitivity(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.January, 2)
	t0 := d1.USMarketOpenMicros()
	ts := timeline.Timestamps{Event: timeline.NewEventTs(t0), Available: timeline.NewAvailableTs(t0), Received: timeline.NewReceivedTs(t0)}
	facts := []timeline.Fact{
		{TS: ts, Seq: 1, Symbol: "AAPL", Kind: timeline.FactTradeTick, Payload: pit.TradeTick{Symbol: "AAPL", Market: instrument.MarketUS, Price: mustPxTest(100), Qty: mustQtyTest(10), AggressorSide: pit.AggressorBuy, TradeID: "t1", TimestampUs: t0}},
		{TS: ts, Seq: 2, Symbol: "AAPL", Kind: timeline.FactQuoteL1, Payload: pit.QuoteL1{Symbol: "AAPL", Market: instrument.MarketUS, BidPrice: mustPxTest(99), BidQty: mustQtyTest(5), AskPrice: mustPxTest(101), AskQty: mustQtyTest(5), TimestampUs: t0}},
		{TS: ts, Seq: 3, Symbol: "AAPL", Kind: timeline.FactOrderBookL2, Payload: pit.OrderBookL2{Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: true, Sequence: 1, Bids: []pit.BookLevel{{Price: mustPxTest(99), Qty: mustQtyTest(5)}}, Asks: []pit.BookLevel{{Price: mustPxTest(101), Qty: mustQtyTest(5)}}, TimestampUs: t0}},
	}
	origStream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	origDigest := canonicalStreamSHA256(origStream)
	for i := range facts {
		mutFacts := append([]timeline.Fact(nil), facts...)
		mutFacts[i] = mutateFutureFact(mutFacts[i])
		mutStream, err := timeline.NewStream(mutFacts)
		if err != nil {
			t.Fatalf("mutated NewStream[%d]: %v", i, err)
		}
		if canonicalStreamSHA256(mutStream) == origDigest {
			t.Fatalf("canonicalStreamSHA256 did not change after mutating fact[%d] (%v)", i, facts[i].Kind)
		}
	}
}

func TestBookStreamP1CausalityAndP2P3BetaAudit(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.January, 2)
	t0 := d1.USMarketOpenMicros()
	t1 := t0 + 1_000_000
	t2 := t0 + 2_000_000
	t3 := t0 + 3_000_000
	mkTS := func(us timeline.UtcMicros) timeline.Timestamps {
		return timeline.Timestamps{Event: timeline.NewEventTs(us), Available: timeline.NewAvailableTs(us), Received: timeline.NewReceivedTs(us)}
	}
	stream, err := timeline.NewStream([]timeline.Fact{
		{TS: mkTS(t0), Seq: 1, Symbol: "AAPL", Kind: timeline.FactOrderBookL2, Payload: pit.OrderBookL2{Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: true, Sequence: 1, Bids: []pit.BookLevel{{Price: mustPxTest(99), Qty: mustQtyTest(20)}}, Asks: []pit.BookLevel{{Price: mustPxTest(100), Qty: mustQtyTest(20)}}, TimestampUs: t0}},
		{TS: mkTS(t1), Seq: 2, Symbol: "AAPL", Kind: timeline.FactOrderBookL2, Payload: pit.OrderBookL2{Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: true, Sequence: 2, Bids: []pit.BookLevel{{Price: mustPxTest(101), Qty: mustQtyTest(20)}}, Asks: []pit.BookLevel{{Price: mustPxTest(102), Qty: mustQtyTest(20)}}, TimestampUs: t1}},
		{TS: mkTS(t2), Seq: 3, Symbol: "AAPL", Kind: timeline.FactQuoteL1, Payload: pit.QuoteL1{Symbol: "AAPL", Market: instrument.MarketUS, BidPrice: mustPxTest(105), BidQty: mustQtyTest(20), AskPrice: mustPxTest(107), AskQty: mustQtyTest(20), TimestampUs: t2}},
		{TS: mkTS(t3), Seq: 4, Symbol: "AAPL", Kind: timeline.FactTradeTick, Payload: pit.TradeTick{Symbol: "AAPL", Market: instrument.MarketUS, Price: mustPxTest(108), Qty: mustQtyTest(10), AggressorSide: pit.AggressorBuy, TradeID: "tr-end", TimestampUs: t3}},
	})
	if err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	cash, _ := fixed.CashFromInt(100_000)
	v, err := Judge(TrialRequest{
		Track:           TrackBetaAudit,
		Stream:          stream,
		StrategyFactory: func() engine.Strategy { return &bookCausalTestStrat{} },
		Config: engine.RunConfig{
			Mode:          execution.ModeBacktest,
			InitialCash:   cash,
			Costs:         instrument.CostSchedule{Explicit: true, Market: instrument.MarketUS, BuyFeeBps: fixed.NewBps(5), SellFeeBps: fixed.NewBps(5), SlippageBps: fixed.NewBps(5)},
			FillDelayBars: 1,
			Accounting:    ledger.AccountingFIFO,
		},
	})
	if err != nil {
		t.Fatalf("Judge: %v", err)
	}
	if v.Status != StatusAuditPass {
		t.Fatalf("expected StatusAuditPass on pure L1/L2 stream, got %s: %+v", v.Status, v.Propositions)
	}
}

type leakyBookPeekStrat struct {
	sawFuture *atomic.Bool
	step      int
}

func (s *leakyBookPeekStrat) Name() string { return "book-leaky-peek" }
func (s *leakyBookPeekStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	cur := s.step
	s.step++
	if ob, ok := ctx.OrderBook("AAPL"); ok && len(ob.Asks) > 0 && ob.Asks[0].Price.Ticks() >= mustPxTest(105).Ticks() {
		s.sawFuture.Store(true)
	}
	if cur == 0 && s.sawFuture.Load() {
		return []execution.OrderRequest{{
			ClientOrderID: "peek-buy", Symbol: "AAPL", Market: instrument.MarketUS,
			Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: execution.TIFIOC, Qty: mustQtyTest(5),
		}}, nil
	}
	return nil, nil
}

func TestBookStreamP1CatchesLeakyStrategy(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.January, 2)
	t0 := d1.USMarketOpenMicros()
	t1 := t0 + 1_000_000
	t2 := t0 + 2_000_000
	mkTS := func(us timeline.UtcMicros) timeline.Timestamps {
		return timeline.Timestamps{Event: timeline.NewEventTs(us), Available: timeline.NewAvailableTs(us), Received: timeline.NewReceivedTs(us)}
	}
	stream, err := timeline.NewStream([]timeline.Fact{
		{TS: mkTS(t0), Seq: 1, Symbol: "AAPL", Kind: timeline.FactOrderBookL2, Payload: pit.OrderBookL2{Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: true, Sequence: 1, Bids: []pit.BookLevel{{Price: mustPxTest(99), Qty: mustQtyTest(10)}}, Asks: []pit.BookLevel{{Price: mustPxTest(100), Qty: mustQtyTest(10)}}, TimestampUs: t0}},
		{TS: mkTS(t1), Seq: 2, Symbol: "AAPL", Kind: timeline.FactQuoteL1, Payload: pit.QuoteL1{Symbol: "AAPL", Market: instrument.MarketUS, BidPrice: mustPxTest(100), BidQty: mustQtyTest(10), AskPrice: mustPxTest(101), AskQty: mustQtyTest(10), TimestampUs: t1}},
		{TS: mkTS(t2), Seq: 3, Symbol: "AAPL", Kind: timeline.FactOrderBookL2, Payload: pit.OrderBookL2{Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: true, Sequence: 2, Bids: []pit.BookLevel{{Price: mustPxTest(104), Qty: mustQtyTest(10)}}, Asks: []pit.BookLevel{{Price: mustPxTest(106), Qty: mustQtyTest(10)}}, TimestampUs: t2}},
	})
	if err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	var sawFuture atomic.Bool
	cash, _ := fixed.CashFromInt(100_000)
	v, err := Judge(TrialRequest{
		Track:           TrackAlpha,
		HypothesisID:    "book-leaky-test",
		Stream:          stream,
		StrategyFactory: func() engine.Strategy { return &leakyBookPeekStrat{sawFuture: &sawFuture} },
		Config: engine.RunConfig{
			Mode:          execution.ModeBacktest,
			InitialCash:   cash,
			Costs:         instrument.CostSchedule{Explicit: true, Market: instrument.MarketUS, BuyFeeBps: fixed.NewBps(5), SellFeeBps: fixed.NewBps(5), SlippageBps: fixed.NewBps(5)},
			FillDelayBars: 1,
			HoldoutStart:  timeline.MakeDate(2025, time.January, 1),
			Accounting:    ledger.AccountingFIFO,
		},
	})
	if err != nil {
		t.Fatalf("Judge: %v", err)
	}
	if v.Status != StatusRefuted || v.Propositions[0].Passed {
		t.Fatalf("expected StatusRefuted with P1=false for leaky L2 strategy, got status=%s p1=%+v", v.Status, v.Propositions[0])
	}
}

func TestCryptoBookStream24x7SessionFreshMarks(t *testing.T) {
	sat := timeline.UtcMicros(time.Date(2024, time.January, 6, 12, 0, 0, 0, time.UTC).UnixMicro())
	sun := timeline.UtcMicros(time.Date(2024, time.January, 7, 12, 0, 0, 0, time.UTC).UnixMicro())
	mkTS := func(us timeline.UtcMicros) timeline.Timestamps {
		return timeline.Timestamps{Event: timeline.NewEventTs(us), Available: timeline.NewAvailableTs(us), Received: timeline.NewReceivedTs(us)}
	}
	stream, err := timeline.NewStream([]timeline.Fact{
		{TS: mkTS(sat), Seq: 1, Symbol: "BTCUSDT", Kind: timeline.FactOrderBookL2, Payload: pit.OrderBookL2{Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot, IsSnapshot: true, Sequence: 1, Bids: []pit.BookLevel{{Price: mustPxTest(44000), Qty: mustQtyTest(5)}}, Asks: []pit.BookLevel{{Price: mustPxTest(44010), Qty: mustQtyTest(5)}}, TimestampUs: sat}},
		{TS: mkTS(sun), Seq: 2, Symbol: "BTCUSDT", Kind: timeline.FactOrderBookL2, Payload: pit.OrderBookL2{Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot, IsSnapshot: true, Sequence: 2, Bids: []pit.BookLevel{{Price: mustPxTest(44500), Qty: mustQtyTest(5)}}, Asks: []pit.BookLevel{{Price: mustPxTest(44510), Qty: mustQtyTest(5)}}, TimestampUs: sun}},
	})
	if err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	win := terminalWindowOf(stream)
	last := win.bars["BTCUSDT"]
	if last.market != instrument.MarketCryptoSpot || !isMarketSession(last.date, last.market) {
		t.Fatalf("expected crypto 24/7 session on Saturday/Sunday, got %+v", last)
	}
	if !isMarketSession(timeline.MakeDate(2024, time.January, 6), instrument.MarketCryptoPerp) {
		t.Fatalf("expected MarketCryptoPerp 24/7 session on Saturday")
	}
}
