package timeline_test

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestBookClonerIsolationInCausalStreamAndMutation(t *testing.T) {
	p100, _ := fixed.PriceFromInt(100)
	p101, _ := fixed.PriceFromInt(101)
	p999, _ := fixed.PriceFromInt(999)
	q10, _ := fixed.QtyFromInt(10)
	q20, _ := fixed.QtyFromInt(20)
	t1 := timeline.UtcMicros(1_700_000_000_000_000)
	t2 := t1 + 1_000_000
	ob := pit.OrderBookL2{
		Symbol:     "AAPL",
		Market:     instrument.MarketUS,
		IsSnapshot: true,
		Sequence:   1,
		Bids:       []pit.BookLevel{{Price: p100, Qty: q10}},
		Asks:       []pit.BookLevel{{Price: p101, Qty: q20}},
	}
	tt := pit.TradeTick{Symbol: "AAPL", Market: instrument.MarketUS, Price: p100, Qty: q10}
	ql := pit.QuoteL1{Symbol: "AAPL", Market: instrument.MarketUS, BidPrice: p100, BidQty: q10, AskPrice: p101, AskQty: q20}
	facts := []timeline.Fact{
		{
			TS:      timeline.Timestamps{Event: timeline.NewEventTs(t1), Available: timeline.NewAvailableTs(t1), Received: timeline.NewReceivedTs(t1)},
			Seq:     1,
			Symbol:  "AAPL",
			Kind:    timeline.FactOrderBookL2,
			Payload: ob,
		},
		{
			TS:      timeline.Timestamps{Event: timeline.NewEventTs(t2), Available: timeline.NewAvailableTs(t2), Received: timeline.NewReceivedTs(t2)},
			Seq:     2,
			Symbol:  "AAPL",
			Kind:    timeline.FactOrderBookL2,
			Payload: &ob,
		},
		{
			TS:      timeline.Timestamps{Event: timeline.NewEventTs(t2), Available: timeline.NewAvailableTs(t2), Received: timeline.NewReceivedTs(t2)},
			Seq:     3,
			Symbol:  "AAPL",
			Kind:    timeline.FactTradeTick,
			Payload: &tt,
		},
		{
			TS:      timeline.Timestamps{Event: timeline.NewEventTs(t2), Available: timeline.NewAvailableTs(t2), Received: timeline.NewReceivedTs(t2)},
			Seq:     4,
			Symbol:  "AAPL",
			Kind:    timeline.FactQuoteL1,
			Payload: &ql,
		},
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	ob.Bids[0].Price = p999
	slice1 := stream.CausalSlice(timeline.NewDecisionTime(t2))
	if len(slice1) != 4 {
		t.Fatalf("expected 4 causal facts, got %d", len(slice1))
	}
	v0 := slice1[0].Value().Payload.(pit.OrderBookL2)
	if v0.Bids[0].Price != p100 {
		t.Fatalf("stream aliased input OrderBookL2 slice: got %v want %v", v0.Bids[0].Price, p100)
	}
	v0.Bids[0].Price = p999
	v0Again := slice1[0].Value().Payload.(pit.OrderBookL2)
	if v0Again.Bids[0].Price != p100 {
		t.Fatalf("Causal.Value() aliased OrderBookL2 backing slice")
	}
	v1 := slice1[1].Value().Payload.(*pit.OrderBookL2)
	v1.Asks[0].Price = p999
	v1Again := slice1[1].Value().Payload.(*pit.OrderBookL2)
	if v1Again.Asks[0].Price != p101 {
		t.Fatalf("Causal.Value() aliased *OrderBookL2 backing slice")
	}
	v2 := slice1[2].Value().Payload.(*pit.TradeTick)
	v2.Price = p999
	if slice1[2].Value().Payload.(*pit.TradeTick).Price != p100 {
		t.Fatalf("Causal.Value() aliased *TradeTick")
	}
	v3 := slice1[3].Value().Payload.(*pit.QuoteL1)
	v3.BidPrice = p999
	if slice1[3].Value().Payload.(*pit.QuoteL1).BidPrice != p100 {
		t.Fatalf("Causal.Value() aliased *QuoteL1")
	}
	mut := stream.MutateFuture(func(f timeline.Fact) timeline.Fact {
		if b, ok := f.Payload.(pit.OrderBookL2); ok {
			b.Bids[0].Price = p999
			f.Payload = b
		}
		return f
	})
	mutStream, err := mut.After(timeline.NewDecisionTime(t1))
	if err != nil {
		t.Fatalf("MutateFuture.After: %v", err)
	}
	origFirst := stream.CausalSlice(timeline.NewDecisionTime(t1))[0].Value().Payload.(pit.OrderBookL2)
	mutFirst := mutStream.CausalSlice(timeline.NewDecisionTime(t1))[0].Value().Payload.(pit.OrderBookL2)
	if origFirst.Bids[0].Price != p100 || mutFirst.Bids[0].Price != p100 {
		t.Fatalf("prefix corrupted by future mutation")
	}
}
