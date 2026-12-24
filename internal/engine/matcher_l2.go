package engine

import (
	"errors"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type bookFillSlice struct {
	price    fixed.Price
	qtyTicks int64
}

type bookFillCtx struct {
	dt       timeline.DecisionTime
	bookDate timeline.Date
	market   instrument.Market
	po       pendingOrder
}

func (rs *runState) effectiveBookMarket(po pendingOrder) instrument.Market {
	if m := rs.books.marketOf(po.req.Symbol); m != 0 {
		return m
	}
	if po.req.Market != 0 {
		return po.req.Market
	}
	if lb, ok := rs.latestBars[po.req.Symbol]; ok && lb.Market != 0 {
		return lb.Market
	}
	return rs.cfg.Costs.Market
}

func (rs *runState) bookSessionOf(dt timeline.DecisionTime, po pendingOrder) bookSession {
	market := rs.effectiveBookMarket(po)
	return bookSession{market: market, date: instrument.DateAt(dt.Micros(), market)}
}

func (rs *runState) processBookOrder(dt timeline.DecisionTime, session bookSession, po pendingOrder) (pendingOrder, bool, error) {
	if dt.Micros() <= po.submittedAt.Micros() {
		return po, true, nil
	}
	if err := rs.checkOrderMarket(po.req, session.market); err != nil {
		return pendingOrder{}, false, err
	}
	bookDate := session.date
	po.missingBarSessions = 0
	po.lastCheckedBarDate = bookDate
	po.barsRemaining--
	if po.barsRemaining > 0 {
		return po, true, nil
	}
	if po.matchingSince.IsZero() {
		po.matchingSince = session.date
	}
	if reason := rs.checkBookOrderPreconditions(po, session); reason != "" {
		rs.rejectOrder(dt, bookDate, po.req, reason)
		return pendingOrder{}, false, nil
	}
	book := rs.books.matching[po.req.Symbol]
	if !book.isLiveIn(session) {
		return rs.requeueBookUnmatched(dt, bookDate, po)
	}
	slices, remTicks := planBookMatches(book, po, session)
	if po.req.TIF == execution.TIFFOK && remTicks > 0 {
		rs.rejectOrder(dt, bookDate, po.req, "fok_insufficient_depth")
		return pendingOrder{}, false, nil
	}
	if len(slices) == 0 {
		if po.req.TIF == execution.TIFIOC {
			rs.rejectOrder(dt, bookDate, po.req, "ioc_remainder_canceled")
			return pendingOrder{}, false, nil
		}
		return rs.requeueBookUnmatched(dt, bookDate, po)
	}
	bctx := bookFillCtx{dt: dt, bookDate: bookDate, market: session.market, po: po}
	return rs.executeBookSlices(bctx, slices)
}

func (po pendingOrder) expiresBefore(session bookSession) bool {
	isDayOrder := po.req.TIF == 0 || po.req.TIF == execution.TIFDay
	return isDayOrder && !po.matchingSince.IsZero() && session.date.After(po.matchingSince)
}

func (rs *runState) checkBookOrderPreconditions(po pendingOrder, session bookSession) string {
	if po.req.Type != execution.OrderMarket && po.req.Type != execution.OrderLimit {
		return "unsupported_book_order_type"
	}
	if po.req.TIF == execution.TIFMOO || po.req.TIF == execution.TIFMOC {
		return "unsupported_book_tif"
	}
	isKRX := isKRXMarket(session.market)
	if isKRX && po.req.Qty.Ticks()%fixed.Scale != 0 {
		return "fractional_krx_qty"
	}
	if po.req.Type == execution.OrderLimit && isKRX && !instrument.IsOnKRXTickGrid(po.req.LimitPrice, session.market, session.date) {
		return "limit_price_off_tick_grid"
	}
	if !po.req.ReduceOnly {
		return ""
	}
	if po.req.Side == ledger.SideSell {
		return rs.checkReduceOnlySell(po)
	}
	if po.req.Side == ledger.SideBuy && rs.cfg.AllowShort {
		return rs.checkReduceOnlyBuy(po)
	}
	return "reduce_only_buy_forbidden"
}

func bookLevelCrosses(req execution.OrderRequest, lvPrice fixed.Price) bool {
	if req.Type == execution.OrderMarket {
		return true
	}
	if req.Side == ledger.SideBuy {
		return lvPrice.Ticks() <= req.LimitPrice.Ticks()
	}
	return lvPrice.Ticks() >= req.LimitPrice.Ticks()
}

func planBookMatches(book *matchingBook, po pendingOrder, session bookSession) ([]bookFillSlice, int64) {
	isBuy := po.req.Side == ledger.SideBuy
	rem := po.req.Qty.Ticks()
	isKRX := isKRXMarket(session.market)
	var out []bookFillSlice
	for _, lv := range book.levelsIn(isBuy, session) {
		if !bookLevelCrosses(po.req, lv.Price) {
			break
		}
		avail := lv.Qty.Ticks() - book.taken[depthLevel{ask: isBuy, priceTicks: lv.Price.Ticks()}].takenTicks
		if avail <= 0 {
			continue
		}
		take := min(rem, avail)
		if isKRX {
			take = (take / fixed.Scale) * fixed.Scale
		}
		if take <= 0 || (!isBuy && take < rem && isBelowOneTick(lv.Price, take)) {
			continue
		}
		out = append(out, bookFillSlice{price: lv.Price, qtyTicks: take})
		rem -= take
		if rem == 0 {
			break
		}
	}
	return out, rem
}

func (rs *runState) requeueBookUnmatched(dt timeline.DecisionTime, bookDate timeline.Date, po pendingOrder) (pendingOrder, bool, error) {
	if po.req.TIF == execution.TIFGTC && advanceGTCTTL(&po, bookDate) {
		rs.rejectOrder(dt, bookDate, po.req, "expired_gtc_ttl")
		return pendingOrder{}, false, nil
	}
	po.barsRemaining = 1
	return po, true, nil
}

type preparedBookSlice struct {
	ec       execOrderCtx
	ev       ledger.FillEvent
	notional fixed.Notional
}

func (rs *runState) prepareBookSlice(bctx bookFillCtx, sl bookFillSlice, led *ledger.Ledger) (preparedBookSlice, string, error) {
	qty, err := fixed.NewQty(sl.qtyTicks)
	if err != nil {
		return preparedBookSlice{}, "", err
	}
	isBuy := bctx.po.req.Side == ledger.SideBuy
	longTicks, lockedErr := checkLongLock(led, bctx.po.req.Symbol, isBuy, qty)
	if lockedErr != "" {
		return preparedBookSlice{}, lockedErr, nil
	}
	opensShort := !isBuy && qty.Ticks() > longTicks
	synthBar := pit.MarketBar{
		Symbol:    bctx.po.req.Symbol,
		Date:      bctx.bookDate,
		Market:    bctx.market,
		PrevClose: rs.books.prevCloseHint(bctx.po.req.Symbol),
	}
	if opensShort {
		if reason := rs.checkShortRules(bctx.po, synthBar, sl.price); reason != "" {
			return preparedBookSlice{}, reason, nil
		}
	}
	ec := execOrderCtx{
		fillPrice:    sl.price,
		uptickBasePx: sl.price,
		execQty:      qty,
		longQtyTicks: longTicks,
		opensShort:   opensShort,
	}
	ev, notional, err := rs.buildOrderFillEventOn(led, bctx.po, synthBar, ec)
	if errors.Is(err, ledger.ErrZeroNotional) {
		return preparedBookSlice{}, err.Error(), nil
	}
	if err != nil {
		return preparedBookSlice{}, "", err
	}
	if opensShort {
		reason, mErr := rs.checkShortMarginOn(led, bctx.po, ev)
		if mErr != nil {
			return preparedBookSlice{}, "", mErr
		}
		if reason != "" {
			return preparedBookSlice{}, reason, nil
		}
	}
	return preparedBookSlice{ec: ec, ev: ev, notional: notional}, "", nil
}

func (rs *runState) precheckFOKBookSlices(bctx bookFillCtx, slices []bookFillSlice) (string, error) {
	simLed := rs.led.Clone()
	for _, sl := range slices {
		prep, reason, err := rs.prepareBookSlice(bctx, sl, simLed)
		if err != nil {
			return "", err
		}
		if reason != "" {
			return reason, nil
		}
		if err := simLed.ApplyFill(prep.ev); err != nil {
			return err.Error(), nil
		}
	}
	return "", nil
}

func (rs *runState) executeBookSlices(bctx bookFillCtx, slices []bookFillSlice) (pendingOrder, bool, error) {
	if bctx.po.req.TIF == execution.TIFFOK {
		reason, err := rs.precheckFOKBookSlices(bctx, slices)
		if err != nil {
			return pendingOrder{}, false, err
		}
		if reason != "" {
			rs.rejectOrder(bctx.dt, bctx.bookDate, bctx.po.req, reason)
			return pendingOrder{}, false, nil
		}
	}
	filledTicks, halted, err := rs.commitBookSlicesLoop(bctx, slices)
	if err != nil || halted {
		return pendingOrder{}, false, err
	}
	return rs.finalizeBookOrderRemainder(bctx, filledTicks)
}

func (rs *runState) commitBookSlicesLoop(bctx bookFillCtx, slices []bookFillSlice) (int64, bool, error) {
	var filledTicks int64
	isBuy := bctx.po.req.Side == ledger.SideBuy
	for _, sl := range slices {
		prep, reason, err := rs.prepareBookSlice(bctx, sl, rs.led)
		if err != nil {
			return filledTicks, false, err
		}
		if reason != "" {
			rs.rejectOrder(bctx.dt, bctx.bookDate, bctx.po.req, reason)
			return filledTicks, true, nil
		}
		if err := rs.led.ApplyFill(prep.ev); err != nil {
			rs.rejectOrder(bctx.dt, bctx.bookDate, bctx.po.req, err.Error())
			return filledTicks, true, nil
		}
		rs.books.matching[bctx.po.req.Symbol].take(depthLevel{ask: isBuy, priceTicks: sl.price.Ticks()}, sl.qtyTicks)
		rs.seedMarkFromFill(bctx.po.req.Symbol, sl.price)
		rs.recordFill(bctx.dt, prep.ev, true)
		if err := rs.recordFillEpisode(fillEpisodeUpdate{
			symbol:     bctx.po.req.Symbol,
			date:       bctx.bookDate,
			isBuy:      isBuy,
			opensShort: prep.ec.opensShort,
			notional:   prep.notional,
			fee:        prep.ev.Fee,
			tax:        prep.ev.Tax,
		}); err != nil {
			return filledTicks, false, err
		}
		filledTicks += sl.qtyTicks
	}
	return filledTicks, false, nil
}

func (rs *runState) finalizeBookOrderRemainder(bctx bookFillCtx, filledTicks int64) (pendingOrder, bool, error) {
	po := bctx.po
	remTicks := po.req.Qty.Ticks() - filledTicks
	if remTicks <= 0 {
		return pendingOrder{}, false, nil
	}
	if po.req.TIF == execution.TIFIOC {
		rs.rejectOrder(bctx.dt, bctx.bookDate, po.req, "ioc_remainder_canceled")
		return pendingOrder{}, false, nil
	}
	remQty, err := fixed.NewQty(remTicks)
	if err != nil {
		return pendingOrder{}, false, err
	}
	po.req.Qty = remQty
	if po.req.TIF == execution.TIFGTC && advanceGTCTTL(&po, bctx.bookDate) {
		rs.rejectOrder(bctx.dt, bctx.bookDate, po.req, "expired_gtc_ttl")
		return pendingOrder{}, false, nil
	}
	po.barsRemaining = 1
	return po, true, nil
}
