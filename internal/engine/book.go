package engine

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var (
	ErrStaleBookSequence   = errors.New("engine: stale or out-of-order order book sequence")
	ErrMissingBookSnapshot = errors.New("engine: order book delta received before snapshot")
)

type symbolL2Book struct {
	symbol      string
	market      instrument.Market
	seq         uint64
	bids        []pit.BookLevel
	asks        []pit.BookLevel
	timestampUs timeline.UtcMicros
}

func (b *symbolL2Book) snapshot() pit.OrderBookL2 {
	bids := make([]pit.BookLevel, len(b.bids))
	copy(bids, b.bids)
	asks := make([]pit.BookLevel, len(b.asks))
	copy(asks, b.asks)
	return pit.OrderBookL2{
		Symbol:      b.symbol,
		Market:      b.market,
		IsSnapshot:  true,
		Sequence:    b.seq,
		Bids:        bids,
		Asks:        asks,
		TimestampUs: b.timestampUs,
	}
}

type bookState struct {
	latestTrades map[string]pit.TradeTick
	latestQuotes map[string]pit.QuoteL1
	l2Books      map[string]*symbolL2Book
	matching     map[string]*matchingBook
	stepSymbols  map[string]bool
	stepQuotes   []symbolQuote
}

func newBookState() *bookState {
	return &bookState{
		latestTrades: make(map[string]pit.TradeTick),
		latestQuotes: make(map[string]pit.QuoteL1),
		l2Books:      make(map[string]*symbolL2Book),
		matching:     make(map[string]*matchingBook),
		stepSymbols:  make(map[string]bool),
	}
}

func (bs *bookState) beginStep() {
	if bs == nil {
		return
	}
	clear(bs.stepSymbols)
	bs.stepQuotes = bs.stepQuotes[:0]
}

func (bs *bookState) hasStepSymbol(sym string) bool {
	return bs != nil && bs.stepSymbols[sym]
}

func (bs *bookState) hasMatchingBook(sym string) bool {
	return bs != nil && bs.matching[sym] != nil
}

func (bs *bookState) marketOf(sym string) instrument.Market {
	if bs == nil {
		return 0
	}
	if b := bs.matching[sym]; b != nil && b.market != 0 {
		return b.market
	}
	return bs.latestTrades[sym].Market
}

func (bs *bookState) applyTradeTick(f timeline.Fact, tick pit.TradeTick) error {
	if err := pit.ValidateTradeTick(tick); err != nil {
		return err
	}
	if f.Symbol != "" && tick.Symbol != f.Symbol {
		return fmt.Errorf("%w: FactTradeTick symbol mismatch %q vs %q", ErrInvalidFactPayload, tick.Symbol, f.Symbol)
	}
	bs.latestTrades[tick.Symbol] = tick
	bs.recordQuote(symbolQuote{symbol: tick.Symbol, bid: tick.Price, ask: tick.Price, atUs: cmp.Or(tick.TimestampUs, f.TS.Available.Micros())})
	return nil
}

func (bs *bookState) applyQuoteL1(f timeline.Fact, q pit.QuoteL1) error {
	if err := pit.ValidateQuoteL1(q); err != nil {
		return err
	}
	if f.Symbol != "" && q.Symbol != f.Symbol {
		return fmt.Errorf("%w: FactQuoteL1 symbol mismatch %q vs %q", ErrInvalidFactPayload, q.Symbol, f.Symbol)
	}
	bs.latestQuotes[q.Symbol] = q
	bs.matchingBookOf(q.Symbol).applyQuote(q, f.TS.Available.Micros())
	bs.recordQuote(symbolQuote{symbol: q.Symbol, bid: q.BidPrice, ask: q.AskPrice, atUs: cmp.Or(q.TimestampUs, f.TS.Available.Micros())})
	return nil
}

func (bs *bookState) applyOrderBookL2(f timeline.Fact, ob pit.OrderBookL2) error {
	if err := pit.ValidateOrderBookL2(ob); err != nil {
		return err
	}
	if f.Symbol != "" && ob.Symbol != f.Symbol {
		return fmt.Errorf("%w: FactOrderBookL2 symbol mismatch %q vs %q", ErrInvalidFactPayload, ob.Symbol, f.Symbol)
	}
	existing := bs.l2Books[ob.Symbol]
	if ob.IsSnapshot {
		if existing != nil && ob.Sequence <= existing.seq {
			return fmt.Errorf("%w: %s snapshot seq=%d <= %d", ErrStaleBookSequence, ob.Symbol, ob.Sequence, existing.seq)
		}
		b := buildSnapshotBook(ob, existing)
		bs.l2Books[ob.Symbol] = b
		bs.matchingBookOf(ob.Symbol).replaceBySnapshot(b, f.TS.Available.Micros())
		bs.recordBookQuote(b, f)
		return nil
	}
	if existing == nil {
		return fmt.Errorf("%w: %s delta seq=%d", ErrMissingBookSnapshot, ob.Symbol, ob.Sequence)
	}
	if ob.Sequence <= existing.seq {
		return fmt.Errorf("%w: %s delta seq=%d <= %d", ErrStaleBookSequence, ob.Symbol, ob.Sequence, existing.seq)
	}
	if err := applyL2Delta(existing, ob); err != nil {
		return err
	}
	bs.matchingBookOf(ob.Symbol).applyDelta(ob, f.TS.Available.Micros())
	bs.recordBookQuote(existing, f)
	return nil
}

func (bs *bookState) recordBookQuote(l2 *symbolL2Book, f timeline.Fact) {
	b := bs.matching[l2.symbol]
	bs.recordQuote(symbolQuote{symbol: l2.symbol, bid: b.bids.best(), ask: b.asks.best(), atUs: cmp.Or(l2.timestampUs, f.TS.Available.Micros())})
}

func buildSnapshotBook(ob pit.OrderBookL2, existing *symbolL2Book) *symbolL2Book {
	mkt := ob.Market
	if mkt == 0 && existing != nil {
		mkt = existing.market
	}
	return &symbolL2Book{
		symbol:      ob.Symbol,
		market:      mkt,
		seq:         ob.Sequence,
		bids:        normalizeBookLevels(ob.Bids, true),
		asks:        normalizeBookLevels(ob.Asks, false),
		timestampUs: ob.TimestampUs,
	}
}

func applyL2Delta(b *symbolL2Book, ob pit.OrderBookL2) error {
	for _, lv := range ob.Bids {
		b.bids = upsertBookLevel(b.bids, lv, true)
	}
	for _, lv := range ob.Asks {
		b.asks = upsertBookLevel(b.asks, lv, false)
	}
	if len(b.bids) > 0 && len(b.asks) > 0 && b.bids[0].Price.Ticks() > b.asks[0].Price.Ticks() {
		return fmt.Errorf("%w: %s delta seq=%d crossed book best_bid=%d > best_ask=%d",
			pit.ErrInvalidOrderBookL2, ob.Symbol, ob.Sequence, b.bids[0].Price.Ticks(), b.asks[0].Price.Ticks())
	}
	b.seq = ob.Sequence
	if ob.Market != 0 {
		b.market = ob.Market
	}
	if ob.TimestampUs > 0 {
		b.timestampUs = ob.TimestampUs
	}
	return nil
}

func normalizeBookLevels(levels []pit.BookLevel, descending bool) []pit.BookLevel {
	if len(levels) == 0 {
		return nil
	}
	out := make([]pit.BookLevel, 0, len(levels))
	for _, lv := range levels {
		out = upsertBookLevel(out, lv, descending)
	}
	return out
}

func levelOrderCmp(a, b int64, descending bool) int {
	if descending {
		return cmpInt64(b, a)
	}
	return cmpInt64(a, b)
}

func upsertBookLevel(levels []pit.BookLevel, lv pit.BookLevel, descending bool) []pit.BookLevel {
	idx, found := searchBookLevel(levels, lv.Price.Ticks(), descending)
	if found {
		if lv.Qty.IsZero() {
			return slices.Delete(levels, idx, idx+1)
		}
		levels[idx].Qty = lv.Qty
		return levels
	}
	if lv.Qty.IsZero() {
		return levels
	}
	return slices.Insert(levels, idx, lv)
}
