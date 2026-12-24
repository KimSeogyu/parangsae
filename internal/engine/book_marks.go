package engine

import (
	"cmp"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type markQuote struct {
	bid  fixed.Price
	ask  fixed.Price
	atUs timeline.UtcMicros
}

type stepMarks struct {
	twoSided markQuote
	oneSided markQuote
}

func (q markQuote) hasPrice() bool {
	return q.bid.Ticks() > 0 || q.ask.Ticks() > 0
}

func (b *symbolL2Book) markQuote() markQuote {
	return markQuote{bid: b.best(false), ask: b.best(true), atUs: cmp.Or(b.timestampUs, b.receivedUs)}
}

func (bs *bookState) recordStepMark(sym string, q markQuote) {
	if q.bid.Ticks() > 0 && q.ask.Ticks() > 0 {
		bs.stepMarks[sym] = stepMarks{twoSided: q}
		return
	}
	marks := bs.stepMarks[sym]
	if q.hasPrice() {
		marks.oneSided = q
	}
	bs.stepMarks[sym] = marks
}

func midpointPrice(bid, ask fixed.Price) (fixed.Price, bool) {
	if bid.Ticks() <= 0 || ask.Ticks() <= 0 {
		return fixed.Price{}, false
	}
	px, err := fixed.NewPrice(bid.Ticks()/2 + ask.Ticks()/2 + (bid.Ticks()%2+ask.Ticks()%2)/2)
	return px, err == nil && px.Ticks() > 0
}

func (rs *runState) closingPrice(sym string, q markQuote) (fixed.Price, bool) {
	if pos := rs.led.Positions[sym]; pos != nil && !pos.Qty.IsZero() {
		return q.bid, q.bid.Ticks() > 0
	}
	if sp := rs.led.ShortPositions[sym]; sp != nil && !sp.Qty.IsZero() {
		return q.ask, q.ask.Ticks() > 0
	}
	return midpointPrice(q.bid, q.ask)
}

func (rs *runState) updateBookMarks() {
	for sym, marks := range rs.books.stepMarks {
		if rs.delistedSyms[sym] {
			continue
		}
		if marks.twoSided.hasPrice() {
			rs.markFromQuote(sym, marks.twoSided)
		}
		if marks.oneSided.hasPrice() {
			rs.markFromQuote(sym, marks.oneSided)
		}
	}
}

func (rs *runState) markFromQuote(sym string, q markQuote) {
	px, ok := rs.closingPrice(sym, q)
	if !ok {
		rs.boundMarkByQuote(sym, q)
		return
	}
	rs.setVerifiedMark(sym, px)
	rs.quoteMarks[sym] = q
}

func (rs *runState) boundMarkByQuote(sym string, q markQuote) {
	if last, quoted := rs.quoteMarks[sym]; quoted {
		rs.quoteMarks[sym] = markQuote{atUs: last.atUs}
	}
	mark, hasMark := rs.res.Marks[sym]
	switch {
	case !hasMark:
	case q.bid.IsZero():
		rs.res.Marks[sym] = minPrice(mark, q.ask)
	default:
		rs.res.Marks[sym] = maxPrice(mark, q.bid)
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
	q, quoted := rs.quoteMarks[sym]
	if !quoted {
		return
	}
	if px, ok := rs.closingPrice(sym, q); ok {
		rs.res.Marks[sym] = px
	}
}

func (rs *runState) seedMarkFromFill(sym string, px fixed.Price) {
	if _, hasMark := rs.res.Marks[sym]; !hasMark {
		rs.res.Marks[sym] = px
	}
}

func (rs *runState) recordMarkDates() {
	for sym := range rs.res.VerifiedMarks {
		if q, quoted := rs.quoteMarks[sym]; quoted {
			rs.res.MarkDates[sym] = instrument.DateAt(q.atUs, rs.books.marketOf(sym))
		} else if bar, hasBar := rs.latestBars[sym]; hasBar {
			rs.res.MarkDates[sym] = bar.Date
		}
	}
}
