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

type fixedWeight struct {
	symbol string
	weight float64
}

func (s *fixedWeight) Name() string { return "fixed_weight" }

func (s *fixedWeight) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	if _, ok := ctx.Mark(s.symbol); !ok {
		return nil, nil
	}
	return strategy.RebalanceWeights(ctx, map[string]float64{s.symbol: s.weight})
}

func krxPrice(t *testing.T, won int64) fixed.Price {
	t.Helper()
	p, err := fixed.PriceFromInt(won)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func samsungBook(t *testing.T, seq uint64, at timeline.UtcMicros) timeline.Fact {
	t.Helper()
	depth, err := fixed.QtyFromInt(1000)
	if err != nil {
		t.Fatal(err)
	}
	return timeline.Fact{
		TS:  timeline.Timestamps{Event: timeline.NewEventTs(at), Available: timeline.NewAvailableTs(at), Received: timeline.NewReceivedTs(at)},
		Seq: seq, Symbol: "005930", Kind: timeline.FactOrderBookL2,
		Payload: intpit.OrderBookL2{
			Symbol: "005930", Market: instrument.MarketKRXKOSPI, IsSnapshot: true, Sequence: seq, TimestampUs: at,
			Bids: []intpit.BookLevel{{Price: krxPrice(t, 70_000), Qty: depth}},
			Asks: []intpit.BookLevel{{Price: krxPrice(t, 70_100), Qty: depth}},
		},
	}
}

func TestRebalanceWeightsBuysWholeSharesOnBookOnlyKRXStream(t *testing.T) {
	open := timeline.MakeDate(2024, time.March, 4).KSTMarketOpenMicros()
	var facts []timeline.Fact
	for i := range 6 {
		facts = append(facts, samsungBook(t, uint64(i+1), open+timeline.UtcMicros(i+1)*1_000_000))
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	res, err := engine.Run(stream, &fixedWeight{symbol: "005930", weight: 0.01}, engine.DefaultConfig(instrument.MarketKRXKOSPI))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.RejectedOrders()) != 0 {
		t.Fatalf("rebalance orders were rejected: %+v", res.RejectedOrders())
	}
	want, err := fixed.QtyFromInt(14)
	if err != nil {
		t.Fatal(err)
	}
	if fills := res.Fills(); len(fills) != 1 || fills[0].Qty != want {
		t.Fatalf("fills = %+v, want one 14-share buy", fills)
	}
}

func TestTargetSharesRoundsDownFromAnyVisibleKRXFact(t *testing.T) {
	price := krxPrice(t, 70_000)
	noBar := func(string) (intpit.MarketBar, bool) { return intpit.MarketBar{}, false }
	cases := map[string]strategy.ContextBindings{
		"order book": {OrderBook: func(string) (intpit.OrderBookL2, bool) {
			return intpit.OrderBookL2{Symbol: "005930", Market: instrument.MarketKRXKOSPI}, true
		}},
		"quote": {LatestQuoteL1: func(string) (intpit.QuoteL1, bool) {
			return intpit.QuoteL1{Symbol: "005930", Market: instrument.MarketKRXKOSPI, BidPrice: price}, true
		}},
		"trade": {LatestTradeTick: func(string) (intpit.TradeTick, bool) {
			return intpit.TradeTick{Symbol: "005930", Market: instrument.MarketKRXKOSPI, Price: price}, true
		}},
	}
	for name, b := range cases {
		t.Run(name, func(t *testing.T) {
			b.LatestBar = noBar
			b.PositionQty = func(string) fixed.Qty { return fixed.Qty{} }
			b.HasPendingOrder = func(string) bool { return false }
			ord, ok, err := strategy.TargetShares(strategy.NewContext(b), "005930", 3.9)
			if err != nil || !ok || ord.Qty.Ticks() != 3*fixed.Scale {
				t.Fatalf("TargetShares = (%+v, %v, %v), want a 3-share order", ord, ok, err)
			}
		})
	}
}

func TestTargetSharesRoundsKRXTargetsDownToWholeShares(t *testing.T) {
	stream := dailyBars(t, instrument.MarketKRXETF, map[string][]int{"069500": {0, 1, 2, 3, 4}})
	strat := &targetHolder{symbol: "069500", targetAt: func(step int) float64 {
		if step >= 2 {
			return 4.75
		}
		return 10.5
	}}
	res := runTarget(t, stream, strat, engine.DefaultConfig(instrument.MarketKRXETF))
	if len(res.RejectedOrders()) != 0 {
		t.Fatalf("fractional KRX targets were rejected: %+v", res.RejectedOrders())
	}
	if got := strat.positions; got[1] != 10 || got[len(got)-1] != 4 {
		t.Fatalf("positions = %v, want 10 then 4 whole shares", got)
	}
}
