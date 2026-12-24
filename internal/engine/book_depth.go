package engine

import (
	"cmp"
	"slices"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type takenDepth struct {
	priceTicks int64
	shownTicks int64
	takenTicks int64
}

type bookSide struct {
	ask            bool
	levels         []pit.BookLevel
	takenWorstUp   []takenDepth
	quoteOnlyTicks int64
}

type matchingBook struct {
	market  instrument.Market
	bids    bookSide
	asks    bookSide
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
	return &matchingBook{asks: bookSide{ask: true}}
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

func (s *bookSide) show(lv pit.BookLevel) {
	if lv.Price.Ticks() == s.quoteOnlyTicks {
		s.quoteOnlyTicks = 0
	}
	s.levels = upsertBookLevel(s.levels, lv, !s.ask)
	if i, taken := s.searchTaken(lv.Price.Ticks()); taken && s.takenWorstUp[i].shownTicks != lv.Qty.Ticks() {
		s.takenWorstUp = slices.Delete(s.takenWorstUp, i, i+1)
	}
}

func (s *bookSide) replace(levels []pit.BookLevel) {
	s.levels, s.quoteOnlyTicks = append(s.levels[:0], levels...), 0
	s.takenWorstUp = slices.DeleteFunc(s.takenWorstUp, func(t takenDepth) bool { return s.shownAt(t.priceTicks) != t.shownTicks })
}

func (s *bookSide) shownAt(priceTicks int64) int64 {
	if i, found := searchBookLevel(s.levels, priceTicks, !s.ask); found {
		return s.levels[i].Qty.Ticks()
	}
	return 0
}

func (s *bookSide) searchTaken(priceTicks int64) (int, bool) {
	return slices.BinarySearchFunc(s.takenWorstUp, priceTicks, func(t takenDepth, px int64) int {
		return levelOrderCmp(px, t.priceTicks, !s.ask)
	})
}

func (s *bookSide) takenAt(priceTicks int64) int64 {
	if i, taken := s.searchTaken(priceTicks); taken {
		return s.takenWorstUp[i].takenTicks
	}
	return 0
}

func (s *bookSide) take(priceTicks, qtyTicks int64) {
	i, taken := s.searchTaken(priceTicks)
	if !taken {
		s.takenWorstUp = slices.Insert(s.takenWorstUp, i, takenDepth{priceTicks: priceTicks, shownTicks: s.shownAt(priceTicks)})
	}
	s.takenWorstUp[i].takenTicks += qtyTicks
}

func (s *bookSide) forgetTakenBefore(priceTicks int64) {
	i, taken := s.searchTaken(priceTicks)
	if taken {
		i++
	}
	s.takenWorstUp = s.takenWorstUp[:i]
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
	b.bids.replace(l2.bids)
	b.asks.replace(l2.asks)
	b.market, b.l2Us = cmp.Or(l2.market, b.market), receivedUs
}

func (b *matchingBook) applyQuote(q pit.QuoteL1, receivedUs timeline.UtcMicros) {
	if q.Market != 0 {
		b.market = q.Market
	}
	b.quoteUs = receivedUs
	b.bids.applyQuoted(pit.BookLevel{Price: q.BidPrice, Qty: q.BidQty})
	b.asks.applyQuoted(pit.BookLevel{Price: q.AskPrice, Qty: q.AskQty})
}

func (s *bookSide) applyQuoted(top pit.BookLevel) {
	s.dropQuoteOnly()
	if top.Qty.IsZero() {
		s.levels, s.takenWorstUp = s.levels[:0], s.takenWorstUp[:0]
		return
	}
	i, inL2 := searchBookLevel(s.levels, top.Price.Ticks(), !s.ask)
	s.levels = slices.Delete(s.levels, 0, i)
	s.forgetTakenBefore(top.Price.Ticks())
	s.show(top)
	if !inL2 {
		s.quoteOnlyTicks = top.Price.Ticks()
	}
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
		b.bids.show(lv)
	}
	for _, lv := range ob.Asks {
		b.asks.show(lv)
	}
	b.dropCrossedQuote()
}

func (b *matchingBook) dropCrossedQuote() {
	if ask := b.asks.best().Ticks(); ask > 0 && b.bids.quoteOnlyTicks > ask {
		b.bids.dropQuoteOnly()
		b.bids.forgetTakenBefore(ask)
	}
	if bid := b.bids.best().Ticks(); b.asks.quoteOnlyTicks > 0 && b.asks.quoteOnlyTicks < bid {
		b.asks.dropQuoteOnly()
		b.asks.forgetTakenBefore(bid)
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
