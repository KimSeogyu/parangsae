package court

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func distinctFixedInt128(avoid ...fixed.Int128) fixed.Int128 {
	for cand := int64(1); cand <= 10; cand++ {
		cp, _ := fixed.Int128FromInt(cand)
		matched := false
		for _, a := range avoid {
			if cp.Cmp(a) == 0 {
				matched = true
				break
			}
		}
		if !matched {
			return cp
		}
	}
	p, _ := fixed.Int128FromInt(1)
	return p
}

func distinctBookQty(avoid fixed.Int128) fixed.Int128 {
	q1, _ := fixed.Int128FromInt(1)
	if avoid.Cmp(q1) == 0 {
		q2, _ := fixed.Int128FromInt(2)
		return q2
	}
	return q1
}

func mutateTradeTickFact(f timeline.Fact) timeline.Fact {
	p, ok := f.TradeTick()
	if !ok {
		return f
	}
	p.Price = distinctFixedInt128(p.Price)
	p.Qty = distinctBookQty(p.Qty)
	if p.AggressorSide == 1 {
		p.AggressorSide = 2
	} else {
		p.AggressorSide = 1
	}
	p.Sequence++
	return timeline.NewTradeTickFact(f.TS, f.InstrumentKey, p)
}

func mutateQuoteL1Fact(f timeline.Fact) timeline.Fact {
	p, ok := f.QuoteL1()
	if !ok {
		return f
	}
	bid := distinctFixedInt128(p.BidPrice, p.AskPrice)
	ask, _ := bid.Add(fixed.ScaleInt128)
	if ask.Cmp(p.AskPrice) == 0 {
		two, _ := fixed.Int128FromInt(2)
		ask, _ = bid.Add(two)
	}
	p.BidPrice = bid
	p.AskPrice = ask
	p.BidQty = distinctBookQty(p.BidQty)
	p.AskQty = distinctBookQty(p.AskQty)
	return timeline.NewQuoteL1Fact(f.TS, f.InstrumentKey, p)
}

func mutateBookL2Fact(f timeline.Fact) timeline.Fact {
	p, ok := f.BookL2()
	if !ok {
		return f
	}
	seq := f.BookSequence() + 1
	var prevBid, prevAsk fixed.Int128
	if len(p.Bids) > 0 {
		prevBid = p.Bids[0].Price
	}
	if len(p.Asks) > 0 {
		prevAsk = p.Asks[0].Price
	}
	bid := distinctFixedInt128(prevBid, prevAsk)
	ask, _ := bid.Add(fixed.ScaleInt128)
	if ask.Cmp(prevAsk) == 0 {
		two, _ := fixed.Int128FromInt(2)
		ask, _ = bid.Add(two)
	}
	qty, _ := fixed.Int128FromInt(1)
	if len(p.Bids) > 0 {
		qty = distinctBookQty(p.Bids[0].Qty)
	}
	mut := timeline.BookL2Payload{
		Bids: []timeline.BookLevel{{Price: bid, Qty: qty}},
		Asks: []timeline.BookLevel{{Price: ask, Qty: qty}},
	}
	if f.Kind == timeline.FactBookL2Snapshot {
		return timeline.NewBookL2SnapshotFact(f.TS, f.InstrumentKey, seq, mut)
	}
	return timeline.NewBookL2DeltaFact(f.TS, f.InstrumentKey, seq, mut)
}
