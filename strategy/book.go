package strategy

import (
	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	intexecution "github.com/KimSeogyu/parangsae/internal/execution"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

const (
	// TIFIOC executes the crossing depth of the first book after the fill delay and cancels any remainder.
	// While the current session has no quote or order book yet, the order waits for one.
	TIFIOC TimeInForce = intexecution.TIFIOC

	// TIFFOK requires the first book after the fill delay to fill the whole quantity, or cancels with zero
	// fills. It waits for a book as TIFIOC does.
	TIFFOK TimeInForce = intexecution.TIFFOK
)

// TradeTick represents a decoded individual trade tick presented to strategies.
type TradeTick struct {
	// Symbol is the instrument ticker or code.
	Symbol string

	// Market identifies the trading venue.
	Market instrument.Market

	// Price is the executed trade price.
	Price float64

	// Qty is the executed trade quantity.
	Qty float64

	// AggressorSide indicates BUY, SELL, or empty when unknown.
	AggressorSide string

	// TradeID is the venue-assigned trade identifier.
	TradeID string

	// TimestampUs is the trade timestamp in UTC microseconds.
	TimestampUs timeline.UtcMicros
}

// QuoteL1 represents a top-of-book quote presented to strategies.
type QuoteL1 struct {
	// Symbol is the instrument ticker or code.
	Symbol string

	// Market identifies the trading venue.
	Market instrument.Market

	// BidPrice is the best bid price (0 when absent).
	BidPrice float64

	// BidQty is the best bid quantity (0 when absent).
	BidQty float64

	// AskPrice is the best ask price (0 when absent).
	AskPrice float64

	// AskQty is the best ask quantity (0 when absent).
	AskQty float64

	// TimestampUs is the quote timestamp in UTC microseconds.
	TimestampUs timeline.UtcMicros
}

// BookLevel represents a single resting price level in an L2 order book.
type BookLevel struct {
	// Price is the level price.
	Price float64

	// Qty is the resting aggregate quantity at Price.
	Qty float64
}

// OrderBookL2 represents a cloned L2 order book snapshot presented to strategies.
type OrderBookL2 struct {
	// Symbol is the instrument ticker or code.
	Symbol string

	// Market identifies the trading venue.
	Market instrument.Market

	// IsSnapshot indicates whether the underlying update was a full snapshot.
	IsSnapshot bool

	// Sequence is the monotonic book sequence number.
	Sequence uint64

	// Bids are sorted highest price first.
	Bids []BookLevel

	// Asks are sorted lowest price first.
	Asks []BookLevel

	// TimestampUs is the book timestamp in UTC microseconds.
	TimestampUs timeline.UtcMicros
}

// LatestTradeTick returns the latest visible TradeTick for symbol.
func (c *Context) LatestTradeTick(symbol string) (TradeTick, bool) {
	if c == nil || c.b.LatestTradeTick == nil {
		return TradeTick{}, false
	}
	tick, ok := c.b.LatestTradeTick(symbol)
	if !ok {
		return TradeTick{}, false
	}
	scale := float64(fixed.Scale)
	return TradeTick{
		Symbol:        tick.Symbol,
		Market:        tick.Market,
		Price:         float64(tick.Price.Ticks()) / scale,
		Qty:           float64(tick.Qty.Ticks()) / scale,
		AggressorSide: tick.AggressorSide.String(),
		TradeID:       tick.TradeID,
		TimestampUs:   tick.TimestampUs,
	}, true
}

// LatestQuoteL1 returns the latest visible L1 quote for symbol.
func (c *Context) LatestQuoteL1(symbol string) (QuoteL1, bool) {
	if c == nil || c.b.LatestQuoteL1 == nil {
		return QuoteL1{}, false
	}
	q, ok := c.b.LatestQuoteL1(symbol)
	if !ok {
		return QuoteL1{}, false
	}
	scale := float64(fixed.Scale)
	return QuoteL1{
		Symbol:      q.Symbol,
		Market:      q.Market,
		BidPrice:    float64(q.BidPrice.Ticks()) / scale,
		BidQty:      float64(q.BidQty.Ticks()) / scale,
		AskPrice:    float64(q.AskPrice.Ticks()) / scale,
		AskQty:      float64(q.AskQty.Ticks()) / scale,
		TimestampUs: q.TimestampUs,
	}, true
}

// OrderBook returns a cloned read-only L2 order book snapshot for symbol. It shows the L2 feed alone, while
// orders match a book that also follows newer quotes and leaves out depth that earlier orders took.
func (c *Context) OrderBook(symbol string) (OrderBookL2, bool) {
	if c == nil || c.b.OrderBook == nil {
		return OrderBookL2{}, false
	}
	ob, ok := c.b.OrderBook(symbol)
	if !ok {
		return OrderBookL2{}, false
	}
	return OrderBookL2{
		Symbol:      ob.Symbol,
		Market:      ob.Market,
		IsSnapshot:  ob.IsSnapshot,
		Sequence:    ob.Sequence,
		Bids:        convertBookLevels(ob.Bids),
		Asks:        convertBookLevels(ob.Asks),
		TimestampUs: ob.TimestampUs,
	}, true
}

func convertBookLevels(in []intpit.BookLevel) []BookLevel {
	if len(in) == 0 {
		return nil
	}
	scale := float64(fixed.Scale)
	out := make([]BookLevel, len(in))
	for i, lv := range in {
		out[i] = BookLevel{
			Price: float64(lv.Price.Ticks()) / scale,
			Qty:   float64(lv.Qty.Ticks()) / scale,
		}
	}
	return out
}

// IOCBuy constructs an immediate-or-cancel market buy Order for qty units of symbol.
func IOCBuy(symbol string, qty float64) (Order, error) {
	ord, err := MarketBuy(symbol, qty)
	ord.TIF = TIFIOC
	return ord, err
}

// IOCSell constructs an immediate-or-cancel market sell Order for qty units of symbol.
func IOCSell(symbol string, qty float64) (Order, error) {
	ord, err := MarketSell(symbol, qty)
	ord.TIF = TIFIOC
	return ord, err
}

// IOCLimitBuy constructs an immediate-or-cancel limit buy Order.
func IOCLimitBuy(symbol string, qty, limitPrice float64) (Order, error) {
	ord, err := LimitBuy(symbol, qty, limitPrice)
	ord.TIF = TIFIOC
	return ord, err
}

// IOCLimitSell constructs an immediate-or-cancel limit sell Order.
func IOCLimitSell(symbol string, qty, limitPrice float64) (Order, error) {
	ord, err := LimitSell(symbol, qty, limitPrice)
	ord.TIF = TIFIOC
	return ord, err
}

// FOKBuy constructs a fill-or-kill market buy Order for qty units of symbol.
func FOKBuy(symbol string, qty float64) (Order, error) {
	ord, err := MarketBuy(symbol, qty)
	ord.TIF = TIFFOK
	return ord, err
}

// FOKSell constructs a fill-or-kill market sell Order for qty units of symbol.
func FOKSell(symbol string, qty float64) (Order, error) {
	ord, err := MarketSell(symbol, qty)
	ord.TIF = TIFFOK
	return ord, err
}

// FOKLimitBuy constructs a fill-or-kill limit buy Order.
func FOKLimitBuy(symbol string, qty, limitPrice float64) (Order, error) {
	ord, err := LimitBuy(symbol, qty, limitPrice)
	ord.TIF = TIFFOK
	return ord, err
}

// FOKLimitSell constructs a fill-or-kill limit sell Order.
func FOKLimitSell(symbol string, qty, limitPrice float64) (Order, error) {
	ord, err := LimitSell(symbol, qty, limitPrice)
	ord.TIF = TIFFOK
	return ord, err
}
