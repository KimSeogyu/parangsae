package engine

import (
	"errors"
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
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
	receivedUs  timeline.UtcMicros
	quotedOver  bool
}

type receivedQuote struct {
	pit.QuoteL1
	receivedUs timeline.UtcMicros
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
	latestTrades  map[string]pit.TradeTick
	latestQuotes  map[string]receivedQuote
	l2Books       map[string]*symbolL2Book
	markets       map[string]instrument.Market
	stepBookSyms  map[string]bool
	stepMarkOrder map[string]fixed.Price
	takenDepth    map[string]map[depthLevel]int64
}

func newBookState() *bookState {
	return &bookState{
		latestTrades:  make(map[string]pit.TradeTick),
		latestQuotes:  make(map[string]receivedQuote),
		l2Books:       make(map[string]*symbolL2Book),
		markets:       make(map[string]instrument.Market),
		stepBookSyms:  make(map[string]bool),
		stepMarkOrder: make(map[string]fixed.Price),
		takenDepth:    make(map[string]map[depthLevel]int64),
	}
}

func (bs *bookState) beginStep() {
	if bs == nil {
		return
	}
	clear(bs.stepBookSyms)
	clear(bs.stepMarkOrder)
}

func (bs *bookState) hasStepSymbol(sym string) bool {
	return bs != nil && bs.stepBookSyms[sym]
}

func (bs *bookState) hasMatchingBook(sym string) bool {
	if bs == nil {
		return false
	}
	if _, ok := bs.l2Books[sym]; ok {
		return true
	}
	_, ok := bs.latestQuotes[sym]
	return ok
}

func (bs *bookState) marketOf(sym string) instrument.Market {
	if bs == nil {
		return 0
	}
	return bs.markets[sym]
}

func (bs *bookState) recordMarket(sym string, m instrument.Market) {
	if m != 0 {
		bs.markets[sym] = m
	}
}

func (bs *bookState) applyTradeTick(f timeline.Fact, tick pit.TradeTick) error {
	if err := pit.ValidateTradeTick(tick); err != nil {
		return err
	}
	if f.Symbol != "" && tick.Symbol != f.Symbol {
		return fmt.Errorf("%w: FactTradeTick symbol mismatch %q vs %q", ErrInvalidFactPayload, tick.Symbol, f.Symbol)
	}
	bs.recordMarket(tick.Symbol, tick.Market)
	bs.latestTrades[tick.Symbol] = tick
	bs.stepBookSyms[tick.Symbol] = true
	bs.stepMarkOrder[tick.Symbol] = tick.Price
	return nil
}

func (bs *bookState) applyQuoteL1(f timeline.Fact, q pit.QuoteL1) error {
	if err := pit.ValidateQuoteL1(q); err != nil {
		return err
	}
	if f.Symbol != "" && q.Symbol != f.Symbol {
		return fmt.Errorf("%w: FactQuoteL1 symbol mismatch %q vs %q", ErrInvalidFactPayload, q.Symbol, f.Symbol)
	}
	bs.recordMarket(q.Symbol, q.Market)
	bs.replenishFromQuote(q)
	bs.latestQuotes[q.Symbol] = receivedQuote{QuoteL1: q, receivedUs: f.TS.Available.Micros()}
	if b := bs.l2Books[q.Symbol]; b != nil {
		b.quotedOver = true
	}
	bs.stepBookSyms[q.Symbol] = true
	if px, ok := quoteMarkPrice(q); ok {
		bs.stepMarkOrder[q.Symbol] = px
	}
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
		b.receivedUs = f.TS.Available.Micros()
		clear(bs.takenDepth[ob.Symbol])
		bs.recordMarket(ob.Symbol, ob.Market)
		bs.l2Books[ob.Symbol] = b
		bs.recordBookMark(ob.Symbol, b)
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
	bs.replenishFromDelta(ob, existing.quotedOver)
	bs.recordMarket(ob.Symbol, ob.Market)
	existing.receivedUs, existing.quotedOver = f.TS.Available.Micros(), false
	bs.recordBookMark(ob.Symbol, existing)
	return nil
}

func (bs *bookState) recordBookMark(sym string, b *symbolL2Book) {
	bs.stepBookSyms[sym] = true
	if px, ok := l2BookMarkPrice(b); ok {
		bs.stepMarkOrder[sym] = px
	}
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
