package strategy_test

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/strategy"
	"github.com/KimSeogyu/parangsae/timeline"
)

type l2SDKStrat struct {
	step        int
	sawTick     bool
	sawQuote    bool
	sawBook     bool
	bookMutated bool
}

func (s *l2SDKStrat) Name() string { return "sdk-l2-test" }

func (s *l2SDKStrat) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	cur := s.step
	s.step++
	if _, ok := ctx.LatestTradeTick("AAPL"); ok {
		s.sawTick = true
	}
	if _, ok := ctx.LatestQuoteL1("AAPL"); ok {
		s.sawQuote = true
	}
	if ob, ok := ctx.OrderBook("AAPL"); ok {
		s.sawBook = true
		if len(ob.Bids) > 0 {
			orig := ob.Bids[0].Price
			ob.Bids[0].Price = 1
			if ob2, ok2 := ctx.OrderBook("AAPL"); ok2 && ob2.Bids[0].Price != orig {
				s.bookMutated = true
			}
		}
	}
	if cur == 0 {
		ord, err := strategy.IOCLimitBuy("AAPL", 5, 101)
		if err != nil {
			return nil, err
		}
		ord.Market = instrument.MarketUS
		return []strategy.Order{ord}, nil
	}
	return nil, nil
}

func TestStrategyBookAccessorsAndIOCFOKBuilders(t *testing.T) {
	if strategy.TIFIOC == 0 || strategy.TIFFOK == 0 || strategy.TIFIOC == strategy.TIFFOK {
		t.Fatalf("expected distinct non-zero TIFIOC and TIFFOK constants")
	}
	if _, err := strategy.FOKLimitSell("AAPL", 2, 100); err != nil {
		t.Fatalf("FOKLimitSell: %v", err)
	}
	if _, err := strategy.FOKLimitBuy("AAPL", 2, 100); err != nil {
		t.Fatalf("FOKLimitBuy: %v", err)
	}
	if _, err := strategy.FOKBuy("AAPL", 2); err != nil {
		t.Fatalf("FOKBuy: %v", err)
	}
	if _, err := strategy.FOKSell("AAPL", 2); err != nil {
		t.Fatalf("FOKSell: %v", err)
	}
	if _, err := strategy.IOCBuy("AAPL", 2); err != nil {
		t.Fatalf("IOCBuy: %v", err)
	}
	if _, err := strategy.IOCSell("AAPL", 2); err != nil {
		t.Fatalf("IOCSell: %v", err)
	}
	if _, err := strategy.IOCLimitSell("AAPL", 2, 100); err != nil {
		t.Fatalf("IOCLimitSell: %v", err)
	}
	p99, _ := fixed.PriceFromInt(99)
	p100, _ := fixed.PriceFromInt(100)
	p101, _ := fixed.PriceFromInt(101)
	q10, _ := fixed.QtyFromInt(10)
	d1 := timeline.MakeDate(2024, time.January, 2)
	t0 := d1.USMarketOpenMicros()
	t1 := t0 + 1_000_000
	t2 := t0 + 2_000_000
	mkTS := func(us timeline.UtcMicros) timeline.Timestamps {
		return timeline.Timestamps{Event: timeline.NewEventTs(us), Available: timeline.NewAvailableTs(us), Received: timeline.NewReceivedTs(us)}
	}
	stream, err := timeline.NewStream([]timeline.Fact{
		{TS: mkTS(t0), Seq: 1, Symbol: "AAPL", Kind: timeline.FactOrderBookL2, Payload: intpit.OrderBookL2{Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: true, Sequence: 1, Bids: []intpit.BookLevel{{Price: p99, Qty: q10}}, Asks: []intpit.BookLevel{{Price: p100, Qty: q10}}, TimestampUs: t0}},
		{TS: mkTS(t1), Seq: 2, Symbol: "AAPL", Kind: timeline.FactQuoteL1, Payload: intpit.QuoteL1{Symbol: "AAPL", Market: instrument.MarketUS, BidPrice: p99, BidQty: q10, AskPrice: p100, AskQty: q10, TimestampUs: t1}},
		{TS: mkTS(t2), Seq: 3, Symbol: "AAPL", Kind: timeline.FactTradeTick, Payload: intpit.TradeTick{Symbol: "AAPL", Market: instrument.MarketUS, Price: p101, Qty: q10, AggressorSide: intpit.AggressorBuy, TimestampUs: t2}},
	})
	if err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	strat := &l2SDKStrat{}
	res, err := engine.Run(stream, strat, engine.DefaultConfig(instrument.MarketUS))
	if err != nil {
		t.Fatalf("engine.Run: %v", err)
	}
	if !strat.sawBook || !strat.sawQuote || !strat.sawTick {
		t.Fatalf("expected strategy to see book/quote/tick: book=%v quote=%v tick=%v", strat.sawBook, strat.sawQuote, strat.sawTick)
	}
	if strat.bookMutated {
		t.Fatalf("OrderBook accessor mutated backing slice")
	}
	if len(res.Fills()) != 1 || res.Fills()[0].Price != p100 {
		t.Fatalf("expected 1 IOC fill at 100, got %+v", res.Fills())
	}
}
