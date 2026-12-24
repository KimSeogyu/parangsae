package engine

import (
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

type bookSession struct {
	market instrument.Market
	date   timeline.Date
}

func (s bookSession) contains(us timeline.UtcMicros) bool {
	return instrument.DateAt(us, s.market) == s.date
}

func (q receivedQuote) side(ask bool) pit.BookLevel {
	if ask {
		return pit.BookLevel{Price: q.AskPrice, Qty: q.AskQty}
	}
	return pit.BookLevel{Price: q.BidPrice, Qty: q.BidQty}
}

func (b *symbolL2Book) side(ask bool) []pit.BookLevel {
	if ask {
		return b.asks
	}
	return b.bids
}

func (b *symbolL2Book) best(ask bool) fixed.Price {
	if levels := b.side(ask); len(levels) > 0 {
		return levels[0].Price
	}
	return fixed.Price{}
}

func (b *symbolL2Book) isNewest() bool {
	return b != nil && !b.quotedOver
}

func (bs *bookState) hasBookIn(sym string, session bookSession) bool {
	if b := bs.l2Books[sym]; b.isNewest() {
		return session.contains(b.receivedUs)
	}
	q, ok := bs.latestQuotes[sym]
	return ok && session.contains(q.receivedUs)
}

func (bs *bookState) bestPrices(sym string) (bid, ask fixed.Price) {
	if b := bs.l2Books[sym]; b.isNewest() {
		return b.best(false), b.best(true)
	}
	q := bs.latestQuotes[sym]
	return q.BidPrice, q.AskPrice
}

func (bs *bookState) prevCloseHint(sym string) fixed.Price {
	if px, ok := intMidpointPrice(bs.bestPrices(sym)); ok {
		return px
	}
	return bs.latestTrades[sym].Price
}

func (bs *bookState) matchingLevels(sym string, ask bool, session bookSession) []pit.BookLevel {
	b := bs.l2Books[sym]
	if b.isNewest() {
		return b.side(ask)
	}
	top := bs.latestQuotes[sym].side(ask)
	if top.Qty.IsZero() {
		return nil
	}
	levels := []pit.BookLevel{top}
	if b == nil || !session.contains(b.receivedUs) {
		return levels
	}
	behind := b.side(ask)
	i, found := searchBookLevel(behind, top.Price.Ticks(), !ask)
	if found {
		i++
	}
	return append(levels, behind[i:]...)
}

func searchBookLevel(levels []pit.BookLevel, priceTicks int64, descending bool) (int, bool) {
	i := sort.Search(len(levels), func(i int) bool {
		return levelOrderCmp(levels[i].Price.Ticks(), priceTicks, descending) >= 0
	})
	return i, i < len(levels) && levels[i].Price.Ticks() == priceTicks
}

func (bs *bookState) displayedQty(sym string, lv depthLevel) fixed.Qty {
	b := bs.l2Books[sym]
	if !b.isNewest() {
		top := bs.latestQuotes[sym].side(lv.ask)
		if order := levelOrderCmp(lv.priceTicks, top.Price.Ticks(), !lv.ask); order == 0 {
			return top.Qty
		} else if order < 0 || top.Qty.IsZero() || b == nil {
			return fixed.Qty{}
		}
	}
	levels := b.side(lv.ask)
	if i, found := searchBookLevel(levels, lv.priceTicks, !lv.ask); found {
		return levels[i].Qty
	}
	return fixed.Qty{}
}

func (bs *bookState) replenishFromQuote(q pit.QuoteL1) {
	taken := bs.takenDepth[q.Symbol]
	if len(taken) == 0 {
		return
	}
	for _, ask := range [...]bool{false, true} {
		shown := receivedQuote{QuoteL1: q}.side(ask)
		lv := depthLevel{ask: ask, priceTicks: shown.Price.Ticks()}
		if bs.displayedQty(q.Symbol, lv) != shown.Qty {
			delete(taken, lv)
		}
	}
}

func (bs *bookState) replenishFromDelta(ob pit.OrderBookL2, quotedOver bool) {
	taken := bs.takenDepth[ob.Symbol]
	if len(taken) == 0 {
		return
	}
	for _, ask := range [...]bool{false, true} {
		named := ob.Bids
		if ask {
			named = ob.Asks
		}
		for _, lv := range named {
			if quotedOver && bs.latestQuotes[ob.Symbol].side(ask) == lv {
				continue
			}
			delete(taken, depthLevel{ask: ask, priceTicks: lv.Price.Ticks()})
		}
	}
}

func (bs *bookState) taken(sym string, lv depthLevel) int64 {
	return bs.takenDepth[sym][lv]
}

func (bs *bookState) take(sym string, lv depthLevel, qtyTicks int64) {
	if bs.takenDepth[sym] == nil {
		bs.takenDepth[sym] = make(map[depthLevel]int64)
	}
	bs.takenDepth[sym][lv] += qtyTicks
}
