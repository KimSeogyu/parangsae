package engine

import (
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type markSide struct {
	price      fixed.Price
	verifiedAt timeline.UtcMicros
}

type symbolQuote struct {
	symbol string
	bid    fixed.Price
	ask    fixed.Price
	atUs   timeline.UtcMicros
}

type closingPrices struct {
	bid      markSide
	ask      markSide
	markedAt timeline.UtcMicros
}

func (s markSide) exists() bool {
	return s.price.Ticks() > 0
}

func (bs *bookState) recordQuote(q symbolQuote) {
	bs.stepSymbols[q.symbol] = true
	if q.bid.Ticks() > 0 || q.ask.Ticks() > 0 {
		bs.stepQuotes = append(bs.stepQuotes, q)
	}
}

func (bs *bookState) dropStepQuotes(sym string) {
	if bs.hasStepSymbol(sym) {
		bs.stepQuotes = slices.DeleteFunc(bs.stepQuotes, func(q symbolQuote) bool { return q.symbol == sym })
	}
}

func midpointPrice(bid, ask fixed.Price) (fixed.Price, bool) {
	if bid.Ticks() <= 0 || ask.Ticks() <= 0 {
		return fixed.Price{}, false
	}
	px, err := fixed.NewPrice(bid.Ticks()/2 + ask.Ticks()/2 + (bid.Ticks()%2+ask.Ticks()%2)/2)
	return px, err == nil && px.Ticks() > 0
}

func (c closingPrices) after(q symbolQuote) closingPrices {
	bid, ask := markSide{price: q.bid, verifiedAt: q.atUs}, markSide{price: q.ask, verifiedAt: q.atUs}
	switch {
	case !bid.exists():
		c.bid.price, c.ask = minPrice(c.bid.price, q.ask), ask
	case !ask.exists():
		c.ask.price, c.bid = raisedTo(c.ask.price, q.bid), bid
	default:
		c.bid, c.ask = bid, ask
	}
	return c
}

func raisedTo(px, floor fixed.Price) fixed.Price {
	if px.IsZero() {
		return px
	}
	return maxPrice(px, floor)
}

func (c closingPrices) unverified() closingPrices {
	c.bid.verifiedAt, c.ask.verifiedAt = 0, 0
	return c
}

func (rs *runState) holdingSide(sym string, c closingPrices) (side markSide, held bool) {
	if pos := rs.led.Positions[sym]; pos != nil && !pos.Qty.IsZero() {
		return c.bid, true
	}
	if sp := rs.led.ShortPositions[sym]; sp != nil && !sp.Qty.IsZero() {
		return c.ask, true
	}
	return markSide{}, false
}

func (rs *runState) closingPricesOf(sym string) closingPrices {
	if c, quoted := rs.quoteMarks[sym]; quoted || !rs.directBarMark[sym] {
		return c
	}
	side := markSide{price: rs.res.Marks[sym]}
	if rs.res.VerifiedMarks[sym] {
		side.verifiedAt = BarOpenMicros(rs.latestBars[sym])
	}
	return closingPrices{bid: side, ask: side, markedAt: side.verifiedAt}
}

func (rs *runState) updateBookMarks() {
	for _, q := range rs.books.stepQuotes {
		if !rs.delistedSyms[q.symbol] {
			rs.markFromQuote(q)
		}
	}
}

func (rs *runState) markFromQuote(q symbolQuote) {
	c := rs.closingPricesOf(q.symbol).after(q)
	side, held := rs.holdingSide(q.symbol, c)
	if mid, twoSided := midpointPrice(q.bid, q.ask); !held && twoSided {
		side = markSide{price: mid, verifiedAt: q.atUs}
	}
	if side.exists() {
		rs.markAt(q.symbol, side, c)
		return
	}
	rs.quoteMarks[q.symbol] = c
	rs.boundMarkByQuote(q)
}

func (rs *runState) markAt(sym string, side markSide, c closingPrices) {
	c.markedAt = side.verifiedAt
	rs.quoteMarks[sym] = c
	if side.verifiedAt != 0 {
		rs.setVerifiedMark(sym, side.price)
		return
	}
	rs.res.Marks[sym] = side.price
	delete(rs.res.VerifiedMarks, sym)
}

func (rs *runState) boundMarkByQuote(q symbolQuote) {
	mark, hasMark := rs.res.Marks[q.symbol]
	switch {
	case !hasMark:
	case q.bid.IsZero():
		rs.res.Marks[q.symbol] = minPrice(mark, q.ask)
	default:
		rs.res.Marks[q.symbol] = maxPrice(mark, q.bid)
	}
}

func (rs *runState) unverifyMark(sym string) {
	delete(rs.res.VerifiedMarks, sym)
	if c, quoted := rs.quoteMarks[sym]; quoted {
		rs.quoteMarks[sym] = c.unverified()
	}
}

func (rs *runState) markHoldingsAtClosingPrices() {
	if len(rs.quoteMarks) == 0 {
		return
	}
	for sym := range rs.led.Positions {
		rs.markAtClosingPrice(sym)
	}
	for sym := range rs.led.ShortPositions {
		rs.markAtClosingPrice(sym)
	}
}

func (rs *runState) markAtClosingPrice(sym string) {
	c := rs.quoteMarks[sym]
	if side, _ := rs.holdingSide(sym, c); side.exists() {
		rs.markAt(sym, side, c)
	}
}

func (rs *runState) seedMarkFromFill(sym string, px fixed.Price) {
	if _, hasMark := rs.res.Marks[sym]; !hasMark {
		rs.res.Marks[sym] = px
	}
}

func (rs *runState) sellablePrice(sym string) (px fixed.Price, verified, ok bool) {
	c, quoted := rs.quoteMarks[sym]
	if c.bid.exists() {
		return c.bid.price, c.bid.verifiedAt != 0, true
	}
	px, ok = rs.res.Marks[sym]
	return px, !quoted && rs.res.VerifiedMarks[sym], ok
}

func (rs *runState) recordMarkDates() {
	for sym := range rs.res.VerifiedMarks {
		if c, quoted := rs.quoteMarks[sym]; quoted {
			rs.res.MarkDates[sym] = instrument.DateAt(rs.oldestUseOf(sym, c), rs.books.marketOf(sym))
		} else if bar, hasBar := rs.latestBars[sym]; hasBar {
			rs.res.MarkDates[sym] = bar.Date
		}
	}
}

func (rs *runState) oldestUseOf(sym string, c closingPrices) timeline.UtcMicros {
	_, held := rs.holdingSide(sym, c)
	switch {
	case !rs.valuesHeldRight(sym):
		return c.markedAt
	case !held:
		return c.bid.verifiedAt
	}
	return min(c.markedAt, c.bid.verifiedAt)
}

func (rs *runState) valuesHeldRight(underlying string) bool {
	for sym, spec := range rs.entitlementSpecs {
		if pos := rs.led.Positions[sym]; spec.underlying == underlying && pos != nil && !pos.Qty.IsZero() && !rs.directBarMark[sym] {
			return true
		}
	}
	return false
}
