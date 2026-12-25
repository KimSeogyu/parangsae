package runtime

import (
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type bookState struct {
	l1    timeline.QuoteL1Payload
	hasL1 bool
	bids  []timeline.BookLevel
	asks  []timeline.BookLevel
	hasL2 bool
}

type BookMatcher struct{ books map[uint32]*bookState }

func NewBookMatcher() *BookMatcher { return &BookMatcher{books: make(map[uint32]*bookState)} }

func (m *BookMatcher) OnFact(f timeline.Fact) {
	if f.InstrumentKey == 0 {
		return
	}
	bs := m.books[f.InstrumentKey]
	if bs == nil {
		bs = &bookState{}
		m.books[f.InstrumentKey] = bs
	}
	switch f.Kind {
	case timeline.FactQuoteL1:
		if q, ok := f.QuoteL1(); ok {
			bs.l1, bs.hasL1 = q, true
		}
	case timeline.FactBookL2Snapshot:
		if b, ok := f.BookL2(); ok {
			bs.bids, bs.asks, bs.hasL2 = applyBookDeltas(nil, b.Bids, true), applyBookDeltas(nil, b.Asks, false), true
		}
	case timeline.FactBookL2Delta:
		if b, ok := f.BookL2(); ok {
			bs.bids, bs.asks, bs.hasL2 = applyBookDeltas(bs.bids, b.Bids, true), applyBookDeltas(bs.asks, b.Asks, false), true
		}
	}
}

func (m *BookMatcher) HasBook(key uint32) bool { bs := m.books[key]; return bs != nil && bs.hasL2 }
func (m *BookMatcher) HasQuote(key uint32) bool {
	bs := m.books[key]
	return bs != nil && (bs.hasL1 || bs.hasL2)
}

func (m *BookMatcher) BestQuote(key uint32) (timeline.QuoteL1Payload, bool) {
	bs := m.books[key]
	if bs == nil {
		return timeline.QuoteL1Payload{}, false
	}
	if !bs.hasL2 {
		return bs.l1, bs.hasL1
	}
	var q timeline.QuoteL1Payload
	if len(bs.bids) > 0 {
		q.BidPrice, q.BidQty = bs.bids[0].Price, bs.bids[0].Qty
	}
	if len(bs.asks) > 0 {
		q.AskPrice, q.AskQty = bs.asks[0].Price, bs.asks[0].Qty
	}
	return q, len(bs.bids) > 0 || len(bs.asks) > 0
}

type BookFillSlice struct {
	Price, Qty fixed.Int128
	IsMaker    bool
}

type BookMatchReq struct {
	Key                         uint32
	Side                        spec.Side
	OrderType                   spec.OrderType
	TIF                         spec.TimeInForce
	RemQty, LimitPrice, LotStep fixed.Int128
	Fractional, IsResting       bool
	LimitCash                   bool
	CashBudget                  fixed.Int128
	FeeBps                      fixed.Bps
}

func (m *BookMatcher) Match(req BookMatchReq) ([]BookFillSlice, CancelReason) {
	bs := m.books[req.Key]
	if bs == nil || req.RemQty.Sign() <= 0 {
		return nil, ""
	}
	if req.TIF == spec.TIFPostOnly && !req.IsResting {
		if q, ok := m.BestQuote(req.Key); ok && ((req.Side == spec.SideBuy && q.AskPrice.Sign() > 0 && q.AskPrice.Cmp(req.LimitPrice) <= 0) ||
			(req.Side == spec.SideSell && q.BidPrice.Sign() > 0 && q.BidPrice.Cmp(req.LimitPrice) >= 0)) {
			return nil, CancelReasonPostOnlyCross
		}
	}
	if bs.hasL2 {
		return matchL2(bs, req)
	}
	if bs.hasL1 {
		return matchL1(bs.l1, req)
	}
	return nil, ""
}

type l2MatchResult struct {
	fills     []BookFillSlice
	updated   []timeline.BookLevel
	rem       fixed.Int128
	cashShort bool
}

func matchL2(bs *bookState, req BookMatchReq) ([]BookFillSlice, CancelReason) {
	levels := bs.asks
	if req.Side == spec.SideSell {
		levels = bs.bids
	}
	res := fillL2Levels(levels, req)
	if req.TIF == spec.TIFFOK && res.rem.Sign() > 0 {
		if res.cashShort {
			return nil, CancelReasonInsufficientCash
		}
		return nil, CancelReasonExpired
	}
	if req.Side == spec.SideSell {
		bs.bids = res.updated
	} else {
		bs.asks = res.updated
	}
	return res.fills, ""
}

func fillL2Levels(levels []timeline.BookLevel, req BookMatchReq) l2MatchResult {
	res := l2MatchResult{updated: make([]timeline.BookLevel, 0, len(levels)), rem: req.RemQty}
	budget := req.CashBudget
	isMaker := req.IsResting && req.OrderType == spec.OrderLimit
	for i, lv := range levels {
		if !levelCrosses(req, lv.Price) || lv.Qty.Sign() <= 0 {
			res.updated = append(res.updated, levels[i:]...)
			break
		}
		take := quantizeBookQty(min128(res.rem, lv.Qty), req.LotStep, req.Fractional)
		if take.Sign() <= 0 {
			res.updated = append(res.updated, lv)
			continue
		}
		px := bookFillPrice(lv.Price, req.LimitPrice, isMaker)
		var cost fixed.Int128
		take, cost = fitTakeInBudget(take, px, budget, req)
		if take.Sign() <= 0 {
			res.cashShort = true
			res.updated = append(res.updated, levels[i:]...)
			break
		}
		budget, _ = budget.Sub(cost)
		res.fills = append(res.fills, BookFillSlice{Price: px, Qty: take, IsMaker: isMaker})
		if remLv, _ := lv.Qty.Sub(take); remLv.Sign() > 0 {
			lv.Qty = remLv
			res.updated = append(res.updated, lv)
		}
		if res.rem, _ = res.rem.Sub(take); res.rem.IsZero() {
			res.updated = append(res.updated, levels[i+1:]...)
			break
		}
	}
	return res
}

func matchL1(q timeline.QuoteL1Payload, req BookMatchReq) ([]BookFillSlice, CancelReason) {
	px, avail := q.AskPrice, q.AskQty
	if req.Side == spec.SideSell {
		px, avail = q.BidPrice, q.BidQty
	}
	if px.Sign() <= 0 || !levelCrosses(req, px) {
		return nil, ""
	}
	take := req.RemQty
	if avail.Sign() > 0 {
		take = min128(req.RemQty, avail)
	}
	if take = quantizeBookQty(take, req.LotStep, req.Fractional); take.Sign() <= 0 {
		return nil, ""
	}
	if req.TIF == spec.TIFFOK && take.Cmp(req.RemQty) < 0 {
		return nil, CancelReasonExpired
	}
	isMaker := req.IsResting && req.OrderType == spec.OrderLimit
	fillPx := bookFillPrice(px, req.LimitPrice, isMaker)
	take, _ = fitTakeInBudget(take, fillPx, req.CashBudget, req)
	if take.Sign() <= 0 {
		if req.LimitCash && (req.TIF == spec.TIFFOK || req.OrderType == spec.OrderMarket) {
			return nil, CancelReasonInsufficientCash
		}
		return nil, ""
	}
	if req.TIF == spec.TIFFOK && take.Cmp(req.RemQty) < 0 {
		return nil, CancelReasonInsufficientCash
	}
	return []BookFillSlice{{Price: fillPx, Qty: take, IsMaker: isMaker}}, ""
}

func bookFillPrice(bookPx, limitPx fixed.Int128, isMaker bool) fixed.Int128 {
	if isMaker {
		return limitPx
	}
	return bookPx
}

func fitTakeInBudget(take, px, budget fixed.Int128, req BookMatchReq) (fixed.Int128, fixed.Int128) {
	if !req.LimitCash {
		return take, fixed.Int128{}
	}
	maxAff := capQtyByCash(take, px, budget, req)
	step := bookDecrementStep(req.LotStep, req.Fractional)
	for maxAff.Sign() > 0 {
		cost := fillCashCost(maxAff, px, req.FeeBps)
		if cost.Cmp(budget) <= 0 {
			return maxAff, cost
		}
		maxAff, _ = maxAff.Sub(step)
	}
	return fixed.Int128{}, fixed.Int128{}
}

func capQtyByCash(qty, px, budget fixed.Int128, req BookMatchReq) fixed.Int128 {
	if budget.Sign() <= 0 || px.Sign() <= 0 {
		return fixed.Int128{}
	}
	unitFee, _ := px.FeeCeil(req.FeeBps)
	unitCost, _ := px.Add(unitFee)
	if unitCost.Sign() <= 0 {
		return fixed.Int128{}
	}
	maxAff, _ := budget.MulDivFloor(fixed.ScaleInt128, unitCost)
	return min128(qty, quantizeBookQty(maxAff, req.LotStep, req.Fractional))
}

func fillCashCost(qty, px fixed.Int128, feeBps fixed.Bps) fixed.Int128 {
	notional, _ := qty.MulDivFloor(px, fixed.ScaleInt128)
	fee, _ := notional.FeeCeil(feeBps)
	cost, _ := notional.Add(fee)
	return cost
}

func bookDecrementStep(lotStep fixed.Int128, fractional bool) fixed.Int128 {
	if !fractional && lotStep.Cmp(fixed.ScaleInt128) < 0 {
		return fixed.ScaleInt128
	}
	if lotStep.Sign() > 0 {
		return lotStep
	}
	return fixed.Int128FromRaw(1)
}

func levelCrosses(req BookMatchReq, px fixed.Int128) bool {
	if req.OrderType == spec.OrderMarket {
		return true
	}
	if req.Side == spec.SideBuy {
		return px.Cmp(req.LimitPrice) <= 0
	}
	return px.Cmp(req.LimitPrice) >= 0
}

func quantizeBookQty(qty, step fixed.Int128, fractional bool) fixed.Int128 {
	if !fractional {
		w, err := qty.WholeInt64()
		if err != nil || w <= 0 {
			return fixed.Int128{}
		}
		qty, _ = fixed.Int128FromInt(w)
	}
	if step.Sign() <= 0 {
		return qty
	}
	if k, err := qty.MulDivFloor(fixed.Int128FromRaw(1), step); err == nil && k.Sign() > 0 {
		if q, err := k.MulDivFloor(step, fixed.Int128FromRaw(1)); err == nil {
			return q
		}
	}
	return fixed.Int128{}
}

func applyBookDeltas(cur, deltas []timeline.BookLevel, desc bool) []timeline.BookLevel {
	byPx := make(map[fixed.Int128]fixed.Int128, len(cur)+len(deltas))
	for _, lv := range cur {
		if lv.Price.Sign() > 0 && lv.Qty.Sign() > 0 {
			byPx[lv.Price] = lv.Qty
		}
	}
	for _, d := range deltas {
		if d.Price.Sign() > 0 {
			if d.Qty.Sign() <= 0 {
				delete(byPx, d.Price)
			} else {
				byPx[d.Price] = d.Qty
			}
		}
	}
	out := make([]timeline.BookLevel, 0, len(byPx))
	for px, qty := range byPx {
		out = append(out, timeline.BookLevel{Price: px, Qty: qty})
	}
	slices.SortFunc(out, func(a, b timeline.BookLevel) int {
		if desc {
			return -a.Price.Cmp(b.Price)
		}
		return a.Price.Cmp(b.Price)
	})
	return out
}

func min128(a, b fixed.Int128) fixed.Int128 {
	if a.Cmp(b) < 0 {
		return a
	}
	return b
}
