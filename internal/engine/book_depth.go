package engine

import (
	"cmp"
	"math"
	"slices"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type depthLevel struct {
	ask        bool
	priceTicks int64
}

type takenDepth struct {
	shownTicks int64
	takenTicks int64
}

type bookSide struct {
	ask            bool
	levels         []pit.BookLevel
	quoteOnlyTicks int64
}

type matchingBook struct {
	market  instrument.Market
	bids    bookSide
	asks    bookSide
	taken   map[depthLevel]takenDepth
	l2Us    timeline.UtcMicros
	quoteUs timeline.UtcMicros
}

type bookSession struct {
	market instrument.Market
	date   timeline.Date
}

func (s bookSession) contains(us timeline.UtcMicros) bool {
	return us > 0 && instrument.DateAt(us, s.market) == s.date
}

func newMatchingBook() *matchingBook {
	return &matchingBook{asks: bookSide{ask: true}, taken: make(map[depthLevel]takenDepth)}
}

func searchBookLevel(levels []pit.BookLevel, priceTicks int64, descending bool) (int, bool) {
	i := sort.Search(len(levels), func(i int) bool {
		return levelOrderCmp(levels[i].Price.Ticks(), priceTicks, descending) >= 0
	})
	return i, i < len(levels) && levels[i].Price.Ticks() == priceTicks
}

func (s *bookSide) best() fixed.Price {
	if len(s.levels) == 0 {
		return fixed.Price{}
	}
	return s.levels[0].Price
}

func (s *bookSide) set(lv pit.BookLevel) {
	if lv.Price.Ticks() == s.quoteOnlyTicks {
		s.quoteOnlyTicks = 0
	}
	s.levels = upsertBookLevel(s.levels, lv, !s.ask)
}

func (s *bookSide) dropQuoteOnly() {
	if i, found := searchBookLevel(s.levels, s.quoteOnlyTicks, !s.ask); found && s.quoteOnlyTicks > 0 {
		s.levels = slices.Delete(s.levels, i, i+1)
	}
	s.quoteOnlyTicks = 0
}

func (b *matchingBook) side(ask bool) *bookSide {
	if ask {
		return &b.asks
	}
	return &b.bids
}

func (b *matchingBook) replaceBySnapshot(l2 *symbolL2Book, receivedUs timeline.UtcMicros) {
	b.bids.levels, b.asks.levels = append(b.bids.levels[:0], l2.bids...), append(b.asks.levels[:0], l2.asks...)
	b.bids.quoteOnlyTicks, b.asks.quoteOnlyTicks = 0, 0
	clear(b.taken)
	b.market, b.l2Us = cmp.Or(l2.market, b.market), receivedUs
}

func (b *matchingBook) applyQuote(q pit.QuoteL1, receivedUs timeline.UtcMicros) {
	if q.Market != 0 {
		b.market = q.Market
	}
	b.quoteUs = receivedUs
	b.applyQuotedSide(&b.bids, pit.BookLevel{Price: q.BidPrice, Qty: q.BidQty})
	b.applyQuotedSide(&b.asks, pit.BookLevel{Price: q.AskPrice, Qty: q.AskQty})
}

func (b *matchingBook) applyQuotedSide(s *bookSide, top pit.BookLevel) {
	s.dropQuoteOnly()
	if top.Qty.IsZero() {
		s.levels = s.levels[:0]
		b.forgetTakenBefore(s.ask, worstPriceTicks(s.ask))
		return
	}
	i, inL2 := searchBookLevel(s.levels, top.Price.Ticks(), !s.ask)
	s.levels = slices.Delete(s.levels, 0, i)
	b.forgetTakenBefore(s.ask, top.Price.Ticks())
	b.show(s, top)
	if !inL2 {
		s.quoteOnlyTicks = top.Price.Ticks()
	}
}

func worstPriceTicks(ask bool) int64 {
	if ask {
		return math.MaxInt64
	}
	return 0
}

func (b *matchingBook) applyDelta(ob pit.OrderBookL2, receivedUs timeline.UtcMicros) {
	if ob.Market != 0 {
		b.market = ob.Market
	}
	if b.quoteUs > 0 && instrument.DateAt(b.quoteUs, b.market) != instrument.DateAt(receivedUs, b.market) {
		b.bids.dropQuoteOnly()
		b.asks.dropQuoteOnly()
	}
	b.l2Us = receivedUs
	for _, lv := range ob.Bids {
		b.show(&b.bids, lv)
	}
	for _, lv := range ob.Asks {
		b.show(&b.asks, lv)
	}
	b.dropCrossedQuote()
}

func (b *matchingBook) dropCrossedQuote() {
	if ask := b.asks.best().Ticks(); ask > 0 && b.bids.quoteOnlyTicks > ask {
		b.bids.dropQuoteOnly()
		b.forgetTakenBefore(false, ask)
	}
	if bid := b.bids.best().Ticks(); b.asks.quoteOnlyTicks > 0 && b.asks.quoteOnlyTicks < bid {
		b.asks.dropQuoteOnly()
		b.forgetTakenBefore(true, bid)
	}
}

func (b *matchingBook) show(s *bookSide, lv pit.BookLevel) {
	s.set(lv)
	key := depthLevel{ask: s.ask, priceTicks: lv.Price.Ticks()}
	if rec, taken := b.taken[key]; taken && rec.shownTicks != lv.Qty.Ticks() {
		delete(b.taken, key)
	}
}

func (b *matchingBook) forgetTakenBefore(ask bool, priceTicks int64) {
	for key := range b.taken {
		if key.ask == ask && levelOrderCmp(key.priceTicks, priceTicks, !ask) < 0 {
			delete(b.taken, key)
		}
	}
}

func (b *matchingBook) take(key depthLevel, qtyTicks int64) {
	levels := b.side(key.ask).levels
	if i, found := searchBookLevel(levels, key.priceTicks, !key.ask); found {
		b.taken[key] = takenDepth{shownTicks: levels[i].Qty.Ticks(), takenTicks: b.taken[key].takenTicks + qtyTicks}
	}
}

func (b *matchingBook) isLiveIn(session bookSession) bool {
	return b != nil && (session.contains(b.l2Us) || session.contains(b.quoteUs))
}

func (b *matchingBook) levelsIn(ask bool, session bookSession) []pit.BookLevel {
	levels := b.side(ask).levels
	if !session.contains(b.l2Us) {
		return levels[:min(1, len(levels))]
	}
	return levels
}

func (bs *bookState) matchingBookOf(sym string) *matchingBook {
	b := bs.matching[sym]
	if b == nil {
		b = newMatchingBook()
		bs.matching[sym] = b
	}
	return b
}

func (bs *bookState) prevCloseHint(sym string) fixed.Price {
	if b := bs.matching[sym]; b != nil {
		if px, ok := midpointPrice(b.bids.best(), b.asks.best()); ok {
			return px
		}
	}
	return bs.latestTrades[sym].Price
}
