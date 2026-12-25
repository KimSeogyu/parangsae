package timeline_test

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestBookL2AndQuoteTradeIsolationInCausalStreamAndMutation(t *testing.T) {
	p100, _ := fixed.Int128FromInt(100)
	p101, _ := fixed.Int128FromInt(101)
	p999, _ := fixed.Int128FromInt(999)
	q10, _ := fixed.Int128FromInt(10)
	q20, _ := fixed.Int128FromInt(20)
	t1 := int64(1_700_000_000_000_000)
	t2 := t1 + 1_000_000

	ob := timeline.BookL2Payload{
		Bids: []timeline.BookLevel{{Price: p100, Qty: q10}},
		Asks: []timeline.BookLevel{{Price: p101, Qty: q20}},
	}
	facts := []timeline.Fact{
		timeline.NewBookL2SnapshotFact(timeline.Timestamps{SourceEvent: t1, SourceAvailable: t1, LocalReceived: t1, IngestSeq: 1}, 1, 11, ob),
		timeline.NewBookL2DeltaFact(timeline.Timestamps{SourceEvent: t2, SourceAvailable: t2, LocalReceived: t2, IngestSeq: 2}, 1, 12, ob),
		timeline.NewTradeTickFact(timeline.Timestamps{SourceEvent: t2, SourceAvailable: t2, LocalReceived: t2, IngestSeq: 3}, 1, timeline.TradeTickPayload{Price: p100, Qty: q10, AggressorSide: 1, Sequence: 13}),
		timeline.NewQuoteL1Fact(timeline.Timestamps{SourceEvent: t2, SourceAvailable: t2, LocalReceived: t2, IngestSeq: 4}, 1, timeline.QuoteL1Payload{BidPrice: p100, BidQty: q10, AskPrice: p101, AskQty: q20}),
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	ob.Bids[0].Price = p999

	slice1 := stream.CausalSlice(timeline.NewDecisionTime(timeline.UtcMicros(t2)))
	if len(slice1) != 4 {
		t.Fatalf("expected 4 causal facts, got %d", len(slice1))
	}
	v0 := slice1[0].Value()
	book0, ok := v0.BookL2()
	if !ok || book0.Bids[0].Price != p100 || v0.BookSequence() != 11 {
		t.Fatalf("stream aliased input BookL2 slice: got %v want %v", book0.Bids[0].Price, p100)
	}
	book0.Bids[0].Price = p999
	book0Again, _ := slice1[0].Value().BookL2()
	if book0Again.Bids[0].Price != p100 {
		t.Fatalf("BookL2() aliased backing slice")
	}

	if v0.BidCount() != 1 || v0.AskCount() != 1 || v0.BidAt(0).Price != p100 || v0.AskAt(0).Price != p101 {
		t.Fatalf("BidAt/AskAt mismatch")
	}
	if v0.BidAt(-1) != (timeline.BookLevel{}) || v0.AskAt(99) != (timeline.BookLevel{}) {
		t.Fatalf("out-of-bounds BidAt/AskAt must return zero")
	}
	dstBids := make([]timeline.BookLevel, 0, 4)
	dstAsks := make([]timeline.BookLevel, 0, 4)
	dstBids, dstAsks = v0.CopyLevels(dstBids, dstAsks)
	if len(dstBids) != 1 || dstBids[0].Price != p100 || len(dstAsks) != 1 || dstAsks[0].Price != p101 {
		t.Fatalf("CopyLevels mismatch")
	}
	dstBids[0].Price = p999
	if v0.BidAt(0).Price != p100 {
		t.Fatalf("CopyLevels aliased backing slice")
	}

	if slice1[1].Value().Kind != timeline.FactQuoteL1 || slice1[2].Value().Kind != timeline.FactTradeTick || slice1[3].Value().Kind != timeline.FactBookL2Delta {
		t.Fatalf("unexpected priority order at t2: %v, %v, %v", slice1[1].Value().Kind, slice1[2].Value().Kind, slice1[3].Value().Kind)
	}
	ql, ok := slice1[1].Value().QuoteL1()
	if !ok || ql.BidPrice != p100 || ql.AskPrice != p101 {
		t.Fatalf("QuoteL1 mismatch: %+v, %v", ql, ok)
	}
	tt, ok := slice1[2].Value().TradeTick()
	if !ok || tt.Price != p100 || tt.Sequence != 13 {
		t.Fatalf("TradeTick mismatch: %+v, %v", tt, ok)
	}

	mutStream, err := stream.MutateFuture(func(f timeline.Fact) timeline.Fact {
		if f.Kind == timeline.FactBookL2Delta {
			return timeline.NewBookL2DeltaFact(f.TS, f.InstrumentKey, 99, timeline.BookL2Payload{
				Bids: []timeline.BookLevel{{Price: p999, Qty: q10}},
			})
		}
		return f
	}).After(timeline.NewDecisionTime(timeline.UtcMicros(t1)))
	if err != nil {
		t.Fatalf("MutateFuture.After: %v", err)
	}
	origFirst := stream.CausalSlice(timeline.NewDecisionTime(timeline.UtcMicros(t1)))[0].Value()
	mutFirst := mutStream.CausalSlice(timeline.NewDecisionTime(timeline.UtcMicros(t1)))[0].Value()
	if origFirst.BidAt(0).Price != p100 || mutFirst.BidAt(0).Price != p100 {
		t.Fatalf("prefix corrupted by future mutation")
	}
}
