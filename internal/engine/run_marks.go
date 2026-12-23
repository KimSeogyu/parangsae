package engine

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/pit"
)

func (rs *runState) clearSymbolMark(sym string) {
	delete(rs.res.Marks, sym)
	delete(rs.res.VerifiedMarks, sym)
	delete(rs.res.ZeroBasisEntitlements, sym)
	delete(rs.directBarMark, sym)
}

func (rs *runState) snapshotOpenMarks() {
	rs.preCloseMarks = nil
	rs.openMarks = nil
	if !rs.cfg.AllowShort || (len(rs.queued) == 0 && len(rs.led.ShortPositions) == 0) || len(rs.stepBars) == 0 {
		return
	}
	clear(rs.preCloseMarksBuf)
	clear(rs.openMarksBuf)
	rs.preCloseMarks = rs.preCloseMarksBuf
	rs.openMarks = rs.openMarksBuf
	for k, v := range rs.res.Marks {
		rs.preCloseMarks[k] = v
		rs.openMarks[k] = v
	}
	for _, b := range rs.stepBars {
		rs.applyBarOpenMark(b)
	}
}

func (rs *runState) applyBarOpenMark(b pit.MarketBar) {
	if rs.delistedSyms[b.Symbol] || b.RawOpen.Ticks() <= 0 {
		return
	}
	if isValidVerifiedCloseMark(b) {
		rs.openMarks[b.Symbol] = b.RawOpen
		return
	}
	if prev, ok := rs.openMarks[b.Symbol]; ok {
		rs.openMarks[b.Symbol] = minPrice(prev, b.RawOpen)
		return
	}
	if !b.IsHalted && !b.IsVITriggered {
		rs.openMarks[b.Symbol] = b.RawOpen
	}
}

func (rs *runState) updateBarMarks() {
	var stepBarMarked map[string]bool
	for _, bar := range rs.stepBars {
		if !rs.delistedSyms[bar.Symbol] && isValidVerifiedCloseMark(bar) {
			rs.res.Marks[bar.Symbol] = bar.RawClose
			rs.res.VerifiedMarks[bar.Symbol] = true
			rs.directBarMark[bar.Symbol] = true
			delete(rs.res.ZeroBasisEntitlements, bar.Symbol)
			if stepBarMarked == nil {
				stepBarMarked = make(map[string]bool, len(rs.stepBars))
			}
			stepBarMarked[bar.Symbol] = true
			continue
		}
		delete(rs.res.VerifiedMarks, bar.Symbol)
		_, hasExisting := rs.res.Marks[bar.Symbol]
		if !hasExisting && bar.RawClose.Ticks() > 0 && (!rs.delistedSyms[bar.Symbol] || rs.led.Positions[bar.Symbol] != nil) {
			rs.res.Marks[bar.Symbol] = bar.RawClose
			rs.directBarMark[bar.Symbol] = true
			delete(rs.res.ZeroBasisEntitlements, bar.Symbol)
		}
	}
	rs.updateBookMarks(stepBarMarked)
}

func (rs *runState) updateBookMarks(stepBarMarked map[string]bool) {
	if rs.books == nil || len(rs.books.stepMarkOrder) == 0 {
		return
	}
	for sym, px := range rs.books.stepMarkOrder {
		if rs.delistedSyms[sym] || stepBarMarked[sym] || px.Ticks() <= 0 {
			continue
		}
		rs.res.Marks[sym] = px
		rs.res.VerifiedMarks[sym] = true
		rs.directBarMark[sym] = true
		delete(rs.res.ZeroBasisEntitlements, sym)
	}
}

func intMidpointPrice(a, b fixed.Price) (fixed.Price, bool) {
	hasA := a.Ticks() > 0
	hasB := b.Ticks() > 0
	switch {
	case hasA && hasB:
		mid := a.Ticks()/2 + b.Ticks()/2 + (a.Ticks()%2+b.Ticks()%2)/2
		px, err := fixed.NewPrice(mid)
		return px, err == nil && px.Ticks() > 0
	case hasA:
		return a, true
	case hasB:
		return b, true
	default:
		return fixed.Price{}, false
	}
}

func quoteMarkPrice(q pit.QuoteL1) (fixed.Price, bool) {
	return intMidpointPrice(q.BidPrice, q.AskPrice)
}

func l2BookMarkPrice(b *symbolL2Book) (fixed.Price, bool) {
	if b == nil {
		return fixed.Price{}, false
	}
	var bestBid, bestAsk fixed.Price
	if len(b.bids) > 0 {
		bestBid = b.bids[0].Price
	}
	if len(b.asks) > 0 {
		bestAsk = b.asks[0].Price
	}
	return intMidpointPrice(bestBid, bestAsk)
}

func (rs *runState) updateEntitlementMarks() error {
	if len(rs.entitlementSpecs) == 0 {
		return nil
	}
	for entSym, pos := range rs.led.Positions {
		if pos == nil || pos.Qty.IsZero() || rs.directBarMark[entSym] {
			continue
		}
		spec, ok := rs.entitlementSpecs[entSym]
		if !ok {
			continue
		}
		if err := rs.updateSingleEntitlementMark(entSym, spec); err != nil {
			return err
		}
	}
	return nil
}

func (rs *runState) updateSingleEntitlementMark(entSym string, spec entitlementMarkSpec) error {
	if spec.subPrice.IsZero() {
		zeroMark, err := fixed.NewPrice(0)
		if err != nil {
			return err
		}
		rs.res.Marks[entSym] = zeroMark
		rs.res.ZeroBasisEntitlements[entSym] = true
		delete(rs.res.VerifiedMarks, entSym)
		return nil
	}
	uMark, hasUnder := rs.res.Marks[spec.underlying]
	if !hasUnder {
		delete(rs.res.VerifiedMarks, entSym)
		return nil
	}
	intrMark, err := fixed.NewPrice(max(int64(0), uMark.Ticks()-spec.subPrice.Ticks()))
	if err != nil {
		return err
	}
	rs.res.Marks[entSym] = intrMark
	if rs.res.VerifiedMarks[spec.underlying] {
		rs.res.VerifiedMarks[entSym] = true
	} else {
		delete(rs.res.VerifiedMarks, entSym)
	}
	delete(rs.res.ZeroBasisEntitlements, entSym)
	return nil
}

func (rs *runState) groupStepBars() {
	if len(rs.queued) == 0 && len(rs.led.ShortPositions) == 0 {
		return
	}
	for _, sym := range rs.groupedSyms {
		rs.barsBySym[sym] = rs.barsBySym[sym][:0]
	}
	rs.groupedSyms = rs.groupedSyms[:0]
	for _, b := range rs.stepBars {
		if !rs.offerBar(b) {
			continue
		}
		bars := rs.barsBySym[b.Symbol]
		if len(bars) == 0 {
			rs.groupedSyms = append(rs.groupedSyms, b.Symbol)
		}
		rs.barsBySym[b.Symbol] = append(bars, b)
	}
}
