package court

import "github.com/KimSeogyu/parangsae/internal/pit"

func hashBookPayload(h *streamHasher, payload any) bool {
	switch p := payload.(type) {
	case pit.TradeTick:
		hashTradeTick(h, p)
	case *pit.TradeTick:
		if p == nil {
			hashStr(h, "nil_trade_tick")
			return true
		}
		hashTradeTick(h, *p)
	case pit.QuoteL1:
		hashQuoteL1(h, p)
	case *pit.QuoteL1:
		if p == nil {
			hashStr(h, "nil_quote_l1")
			return true
		}
		hashQuoteL1(h, *p)
	case pit.OrderBookL2:
		hashOrderBookL2(h, p)
	case *pit.OrderBookL2:
		if p == nil {
			hashStr(h, "nil_order_book_l2")
			return true
		}
		hashOrderBookL2(h, *p)
	default:
		return false
	}
	return true
}

func hashTradeTick(h *streamHasher, p pit.TradeTick) {
	hashStr(h, "trade_tick")
	hashStr(h, p.Symbol)
	hashInt64(h, int64(p.Market))
	hashInt64(h, p.Price.Ticks())
	hashInt64(h, p.Qty.Ticks())
	hashInt64(h, int64(p.AggressorSide))
	hashStr(h, p.TradeID)
	hashInt64(h, int64(p.TimestampUs))
}

func hashQuoteL1(h *streamHasher, p pit.QuoteL1) {
	hashStr(h, "quote_l1")
	hashStr(h, p.Symbol)
	hashInt64(h, int64(p.Market))
	hashInt64(h, p.BidPrice.Ticks())
	hashInt64(h, p.BidQty.Ticks())
	hashInt64(h, p.AskPrice.Ticks())
	hashInt64(h, p.AskQty.Ticks())
	hashInt64(h, int64(p.TimestampUs))
}

func hashOrderBookL2(h *streamHasher, p pit.OrderBookL2) {
	hashStr(h, "order_book_l2")
	hashStr(h, p.Symbol)
	hashInt64(h, int64(p.Market))
	hashBool(h, p.IsSnapshot)
	hashUint64(h, p.Sequence)
	hashInt64(h, int64(p.TimestampUs))
	hashUint64(h, uint64(len(p.Bids)))
	for _, lv := range p.Bids {
		hashInt64(h, lv.Price.Ticks())
		hashInt64(h, lv.Qty.Ticks())
	}
	hashUint64(h, uint64(len(p.Asks)))
	for _, lv := range p.Asks {
		hashInt64(h, lv.Price.Ticks())
		hashInt64(h, lv.Qty.Ticks())
	}
}
