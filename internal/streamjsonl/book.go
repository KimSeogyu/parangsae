package streamjsonl

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type BookKey struct {
	Symbol string
	Market instrument.Market
	Event  timeline.EventTs
}

func (k BookKey) observedAt(stamp timeline.UtcMicros) timeline.UtcMicros {
	if stamp == 0 {
		return k.Event.Micros()
	}
	return stamp
}

func (t TradeTick) Observation(key BookKey) (pit.TradeTick, error) {
	side, err := pit.ParseAggressorSide(t.AggressorSide)
	if err != nil {
		return pit.TradeTick{}, err
	}
	tick := pit.TradeTick{
		Symbol:        key.Symbol,
		Market:        key.Market,
		Price:         t.Price,
		Qty:           t.Qty,
		AggressorSide: side,
		TradeID:       t.TradeID,
		TimestampUs:   key.observedAt(t.TimestampUs),
	}
	if err := pit.ValidateTradeTick(tick); err != nil {
		return pit.TradeTick{}, err
	}
	return tick, nil
}

func (q QuoteL1) Observation(key BookKey) (pit.QuoteL1, error) {
	quote := pit.QuoteL1{
		Symbol:      key.Symbol,
		Market:      key.Market,
		BidPrice:    q.BidPrice,
		BidQty:      q.BidQty,
		AskPrice:    q.AskPrice,
		AskQty:      q.AskQty,
		TimestampUs: key.observedAt(q.TimestampUs),
	}
	if err := pit.ValidateQuoteL1(quote); err != nil {
		return pit.QuoteL1{}, err
	}
	return quote, nil
}

func bookLevels(levels []BookLevel) []pit.BookLevel {
	if len(levels) == 0 {
		return nil
	}
	out := make([]pit.BookLevel, len(levels))
	for i, lv := range levels {
		out[i] = pit.BookLevel{Price: lv.Price, Qty: lv.Qty}
	}
	return out
}

func (ob OrderBookL2) Observation(key BookKey) (pit.OrderBookL2, error) {
	book := pit.OrderBookL2{
		Symbol:      key.Symbol,
		Market:      key.Market,
		IsSnapshot:  ob.IsSnapshot,
		Sequence:    ob.Sequence,
		Bids:        bookLevels(ob.Bids),
		Asks:        bookLevels(ob.Asks),
		TimestampUs: key.observedAt(ob.TimestampUs),
	}
	if err := pit.ValidateOrderBookL2(book); err != nil {
		return pit.OrderBookL2{}, err
	}
	return book, nil
}

func bookRecordKey(rec Record) (BookKey, error) {
	mkt, err := parseOptionalMarket(rec.Market)
	if err != nil {
		return BookKey{}, err
	}
	if err := validateOptionalSymbolForMarket(rec.Symbol, mkt); err != nil {
		return BookKey{}, err
	}
	if date, calendar := instrument.DateAt(rec.EventTs.Micros(), mkt), calendarName(mkt); date != rec.Date {
		return BookKey{}, fmt.Errorf("%s event_ts (%d) mismatches %s date %s", rec.Kind, rec.EventTs.Micros(), calendar, rec.Date.ISO())
	}
	return BookKey{Symbol: rec.Symbol, Market: mkt, Event: rec.EventTs}, nil
}

func tradeTickRecordToFact(rec Record, ts timeline.Timestamps) (timeline.Fact, error) {
	if rec.TradeTick == nil || rec.payloadCount() != 1 {
		return timeline.Fact{}, fmt.Errorf("kind \"trade_tick\" requires only trade_tick payload")
	}
	key, err := bookRecordKey(rec)
	if err != nil {
		return timeline.Fact{}, err
	}
	payload, err := rec.TradeTick.Observation(key)
	if err != nil {
		return timeline.Fact{}, err
	}
	return timeline.Fact{TS: ts, Symbol: rec.Symbol, Kind: timeline.FactTradeTick, Payload: payload}, nil
}

func quoteL1RecordToFact(rec Record, ts timeline.Timestamps) (timeline.Fact, error) {
	if rec.QuoteL1 == nil || rec.payloadCount() != 1 {
		return timeline.Fact{}, fmt.Errorf("kind \"quote_l1\" requires only quote_l1 payload")
	}
	key, err := bookRecordKey(rec)
	if err != nil {
		return timeline.Fact{}, err
	}
	payload, err := rec.QuoteL1.Observation(key)
	if err != nil {
		return timeline.Fact{}, err
	}
	return timeline.Fact{TS: ts, Symbol: rec.Symbol, Kind: timeline.FactQuoteL1, Payload: payload}, nil
}

func orderBookL2RecordToFact(rec Record, ts timeline.Timestamps) (timeline.Fact, error) {
	if rec.OrderBookL2 == nil || rec.payloadCount() != 1 {
		return timeline.Fact{}, fmt.Errorf("kind \"order_book_l2\" requires only order_book_l2 payload")
	}
	key, err := bookRecordKey(rec)
	if err != nil {
		return timeline.Fact{}, err
	}
	payload, err := rec.OrderBookL2.Observation(key)
	if err != nil {
		return timeline.Fact{}, err
	}
	return timeline.Fact{TS: ts, Symbol: rec.Symbol, Kind: timeline.FactOrderBookL2, Payload: payload}, nil
}

func bookRecordPayloadTimestamp(rec Record) timeline.UtcMicros {
	switch {
	case rec.TradeTick != nil && rec.TradeTick.TimestampUs > 0:
		return rec.TradeTick.TimestampUs
	case rec.QuoteL1 != nil && rec.QuoteL1.TimestampUs > 0:
		return rec.QuoteL1.TimestampUs
	case rec.OrderBookL2 != nil && rec.OrderBookL2.TimestampUs > 0:
		return rec.OrderBookL2.TimestampUs
	default:
		return 0
	}
}

func bookDetailKey(rec Record) string {
	switch rec.Kind {
	case "trade_tick":
		if rec.TradeTick != nil {
			t := rec.TradeTick
			return fmt.Sprintf("%s|%d|%d|%s", t.TradeID, t.Price.Ticks(), t.Qty.Ticks(), t.AggressorSide)
		}
	case "quote_l1":
		if rec.QuoteL1 != nil {
			q := rec.QuoteL1
			return fmt.Sprintf("%d|%d|%d|%d", q.BidPrice.Ticks(), q.BidQty.Ticks(), q.AskPrice.Ticks(), q.AskQty.Ticks())
		}
	case "order_book_l2":
		if rec.OrderBookL2 != nil {
			ob := rec.OrderBookL2
			return fmt.Sprintf("%t|%020d|%d|%d", ob.IsSnapshot, ob.Sequence, len(ob.Bids), len(ob.Asks))
		}
	}
	return ""
}
