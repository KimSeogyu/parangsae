package court

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/pit"
)

func distinctFixedPrice(avoid ...fixed.Price) fixed.Price {
	for cand := int64(1); cand <= 10; cand++ {
		cp, _ := fixed.PriceFromInt(cand)
		matched := false
		for _, a := range avoid {
			if cp == a {
				matched = true
				break
			}
		}
		if !matched {
			return cp
		}
	}
	p, _ := fixed.PriceFromInt(1)
	return p
}

func distinctFixedQty(avoid fixed.Qty) fixed.Qty {
	q1, _ := fixed.QtyFromInt(1)
	if avoid == q1 {
		q2, _ := fixed.QtyFromInt(2)
		return q2
	}
	return q1
}

func mutateTradeTickValue(p pit.TradeTick) pit.TradeTick {
	p.Market = mutateMarketValue(p.Market)
	p.Price = distinctFixedPrice(p.Price)
	p.Qty = distinctFixedQty(p.Qty)
	if p.AggressorSide == pit.AggressorBuy {
		p.AggressorSide = pit.AggressorSell
	} else {
		p.AggressorSide = pit.AggressorBuy
	}
	p.TradeID = toggleString(p.TradeID, "MUTATED_TRADE", "MUTATED_TRADE_ALT")
	p.TimestampUs += 1_000_000
	return p
}

func mutateQuoteL1Value(p pit.QuoteL1) pit.QuoteL1 {
	p.Market = mutateMarketValue(p.Market)
	bid := distinctFixedPrice(p.BidPrice, p.AskPrice)
	ask, _ := fixed.PriceFromInt(bid.Ticks()/fixed.Scale + 1)
	if ask == p.AskPrice {
		ask, _ = fixed.PriceFromInt(bid.Ticks()/fixed.Scale + 2)
	}
	p.BidPrice = bid
	p.AskPrice = ask
	p.BidQty = distinctFixedQty(p.BidQty)
	p.AskQty = distinctFixedQty(p.AskQty)
	p.TimestampUs += 1_000_000
	return p
}

func mutateOrderBookL2Value(p pit.OrderBookL2) pit.OrderBookL2 {
	p.Market = mutateMarketValue(p.Market)
	p.Sequence++
	p.TimestampUs += 1_000_000
	var prevBid, prevAsk fixed.Price
	if len(p.Bids) > 0 {
		prevBid = p.Bids[0].Price
	}
	if len(p.Asks) > 0 {
		prevAsk = p.Asks[0].Price
	}
	bid := distinctFixedPrice(prevBid, prevAsk)
	ask, _ := fixed.PriceFromInt(bid.Ticks()/fixed.Scale + 1)
	if ask == prevAsk {
		ask, _ = fixed.PriceFromInt(bid.Ticks()/fixed.Scale + 2)
	}
	qty, _ := fixed.QtyFromInt(1)
	if len(p.Bids) > 0 {
		qty = distinctFixedQty(p.Bids[0].Qty)
	}
	p.Bids = []pit.BookLevel{{Price: bid, Qty: qty}}
	p.Asks = []pit.BookLevel{{Price: ask, Qty: qty}}
	return p
}

func mutateBookFactPayload(payload any) (any, bool) {
	switch p := payload.(type) {
	case pit.TradeTick:
		return mutateTradeTickValue(p), true
	case *pit.TradeTick:
		if p == nil {
			return payload, true
		}
		cp := mutateTradeTickValue(*p)
		return &cp, true
	case pit.QuoteL1:
		return mutateQuoteL1Value(p), true
	case *pit.QuoteL1:
		if p == nil {
			return payload, true
		}
		cp := mutateQuoteL1Value(*p)
		return &cp, true
	case pit.OrderBookL2:
		return mutateOrderBookL2Value(p), true
	case *pit.OrderBookL2:
		if p == nil {
			return payload, true
		}
		cp := mutateOrderBookL2Value(*p)
		return &cp, true
	default:
		return nil, false
	}
}
