package engine

import (
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var (
	ErrStaleBookSequence   = errors.New("engine: stale or out-of-order order book sequence")
	ErrMissingBookSnapshot = errors.New("engine: order book delta received before snapshot")
)

type bookConsumeKey struct {
	symbol     string
	fromAsk    bool
	priceTicks int64
}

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
	latestTrades  map[string]pit.TradeTick
	latestQuotes  map[string]pit.QuoteL1
	l2Books       map[string]*symbolL2Book
	stepBookSyms  map[string]bool
	stepMarkOrder map[string]fixed.Price
	stepConsumed  map[bookConsumeKey]int64
}

func newBookState() *bookState {
	return &bookState{
		latestTrades:  make(map[string]pit.TradeTick),
		latestQuotes:  make(map[string]pit.QuoteL1),
		l2Books:       make(map[string]*symbolL2Book),
		stepBookSyms:  make(map[string]bool),
		stepMarkOrder: make(map[string]fixed.Price),
		stepConsumed:  make(map[bookConsumeKey]int64),
	}
}

func (bs *bookState) beginStep() {
	if bs == nil {
		return
	}
	clear(bs.stepBookSyms)
	clear(bs.stepMarkOrder)
}

func (bs *bookState) resetConsumed() {
	if bs == nil {
		return
	}
	clear(bs.stepConsumed)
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
	if b, ok := bs.l2Books[sym]; ok && b.market != 0 {
		return b.market
	}
	if q, ok := bs.latestQuotes[sym]; ok && q.Market != 0 {
		return q.Market
	}
	if t, ok := bs.latestTrades[sym]; ok && t.Market != 0 {
		return t.Market
	}
	return 0
}

func (bs *bookState) consumed(sym string, fromAsk bool, priceTicks int64) int64 {
	if bs == nil {
		return 0
	}
	return bs.stepConsumed[bookConsumeKey{symbol: sym, fromAsk: fromAsk, priceTicks: priceTicks}]
}

func (bs *bookState) consume(sym string, fromAsk bool, priceTicks, qtyTicks int64) {
	if bs == nil || qtyTicks <= 0 {
		return
	}
	k := bookConsumeKey{symbol: sym, fromAsk: fromAsk, priceTicks: priceTicks}
	bs.stepConsumed[k] += qtyTicks
}

func (bs *bookState) applyTradeTick(f timeline.Fact, tick pit.TradeTick) error {
	if err := pit.ValidateTradeTick(tick); err != nil {
		return err
	}
	if f.Symbol != "" && tick.Symbol != f.Symbol {
		return fmt.Errorf("%w: FactTradeTick symbol mismatch %q vs %q", ErrInvalidFactPayload, tick.Symbol, f.Symbol)
	}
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
	bs.latestQuotes[q.Symbol] = q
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
	nextBids := slices.Clone(b.bids)
	for _, lv := range ob.Bids {
		nextBids = upsertBookLevel(nextBids, lv, true)
	}
	nextAsks := slices.Clone(b.asks)
	for _, lv := range ob.Asks {
		nextAsks = upsertBookLevel(nextAsks, lv, false)
	}
	if len(nextBids) > 0 && len(nextAsks) > 0 && nextBids[0].Price.Ticks() > nextAsks[0].Price.Ticks() {
		return fmt.Errorf("%w: %s delta seq=%d crossed book best_bid=%d > best_ask=%d",
			pit.ErrInvalidOrderBookL2, ob.Symbol, ob.Sequence, nextBids[0].Price.Ticks(), nextAsks[0].Price.Ticks())
	}
	b.bids = nextBids
	b.asks = nextAsks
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
	target := lv.Price.Ticks()
	idx := sort.Search(len(levels), func(i int) bool {
		return levelOrderCmp(levels[i].Price.Ticks(), target, descending) >= 0
	})
	if idx < len(levels) && levels[idx].Price.Ticks() == target {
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

func (bs *bookState) prevCloseHint(sym string) fixed.Price {
	if bs == nil {
		return fixed.Price{}
	}
	if q, ok := bs.latestQuotes[sym]; ok {
		if px, has := quoteMarkPrice(q); has {
			return px
		}
	}
	if b, ok := bs.l2Books[sym]; ok {
		if px, has := l2BookMarkPrice(b); has {
			return px
		}
	}
	if t, ok := bs.latestTrades[sym]; ok {
		return t.Price
	}
	return fixed.Price{}
}

func (bs *bookState) bookDateForSymbol(sym string, effMarket instrument.Market, fallback timeline.Date) timeline.Date {
	if bs == nil {
		return fallback
	}
	var tsUs timeline.UtcMicros
	if b, ok := bs.l2Books[sym]; ok && b.timestampUs > 0 {
		tsUs = b.timestampUs
	} else if q, ok := bs.latestQuotes[sym]; ok && q.TimestampUs > 0 {
		tsUs = q.TimestampUs
	} else if t, ok := bs.latestTrades[sym]; ok && t.TimestampUs > 0 {
		tsUs = t.TimestampUs
	}
	if tsUs <= 0 {
		return fallback
	}
	return dateForMarketTimestamp(tsUs, effMarket)
}
