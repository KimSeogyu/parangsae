package engine

import (
	"cmp"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (rs *runState) processQueuedOrders(dt timeline.DecisionTime, ctxDate timeline.Date) error {
	if len(rs.queued) == 0 {
		return nil
	}
	nextQueued := rs.queued[:0]
	for _, po := range rs.queued {
		updated, keep, err := rs.processSingleOrder(dt, ctxDate, po)
		if err != nil {
			return err
		}
		if keep {
			nextQueued = append(nextQueued, updated)
		}
	}
	for i := len(nextQueued); i < len(rs.queued); i++ {
		rs.queued[i] = pendingOrder{}
	}
	rs.queued = nextQueued
	return nil
}

func advanceGTCTTL(po *pendingOrder, barDate timeline.Date) bool {
	if barDate.After(po.lastGTCSessionDate) {
		po.lastGTCSessionDate = barDate
		po.gtcBarsSeen++
	}
	return po.gtcBarsSeen >= MaxGTCSessions
}

func (rs *runState) requeueOrRejectGTC(dt timeline.DecisionTime, barDate timeline.Date, po pendingOrder, reason string) (pendingOrder, bool) {
	if po.req.TIF != execution.TIFGTC {
		rs.rejectOrder(dt, barDate, po.req, reason)
		return pendingOrder{}, false
	}
	if advanceGTCTTL(&po, barDate) {
		rs.rejectOrder(dt, barDate, po.req, "expired_gtc_ttl")
		return pendingOrder{}, false
	}
	po.barsRemaining = 1
	return po, true
}

func (rs *runState) processSingleOrder(dt timeline.DecisionTime, ctxDate timeline.Date, po pendingOrder) (pendingOrder, bool, error) {
	symBars := rs.barsBySym[po.req.Symbol]
	if rs.delistedSyms[po.req.Symbol] {
		rs.rejectOrder(dt, rejectedBarDate(ctxDate, symBars), po.req, "delisted")
		return pendingOrder{}, false, nil
	}
	onBook := rs.books.hasStepSymbol(po.req.Symbol) && rs.books.hasMatchingBook(po.req.Symbol)
	if onBook || !po.matchingSince.IsZero() {
		session := rs.bookSessionOf(dt, po)
		if po.expiresBefore(session) {
			rs.rejectOrder(dt, session.date, po.req, "expired_day")
			return pendingOrder{}, false, nil
		}
		if onBook && (len(symBars) == 0 || rs.books.matching[po.req.Symbol].isLiveIn(session)) {
			return rs.processBookOrder(dt, session, po)
		}
	}
	if len(symBars) == 0 {
		if rs.books.hasMatchingBook(po.req.Symbol) {
			return po, true, nil
		}
		updated, keep := rs.handleMissingBar(dt, ctxDate, po)
		return updated, keep, nil
	}
	return rs.processBarOrder(dt, po, symBars)
}

func rejectedBarDate(ctxDate timeline.Date, symBars []pit.MarketBar) timeline.Date {
	if len(symBars) > 0 {
		return symBars[0].Date
	}
	return ctxDate
}

func (rs *runState) processBarOrder(dt timeline.DecisionTime, po pendingOrder, symBars []pit.MarketBar) (pendingOrder, bool, error) {
	barIdx := findEligibleBarIndex(symBars, po.submittedAt)
	if barIdx < 0 {
		return po, true, nil
	}
	bar := symBars[barIdx]
	if err := rs.checkOrderMarket(po.req, cmp.Or(bar.Market, rs.cfg.Costs.Market)); err != nil {
		return pendingOrder{}, false, err
	}
	po.missingBarSessions = 0
	po.lastCheckedBarDate = bar.Date
	po.barsRemaining--
	if po.barsRemaining > 0 {
		return po, true, nil
	}
	if reason := rs.checkReadyOrderPreconditions(po, bar); reason != "" {
		rs.rejectOrder(dt, bar.Date, po.req, reason)
		return pendingOrder{}, false, nil
	}
	if updated, done, keep := rs.handleBarHygiene(dt, po, bar); done {
		return updated, keep, nil
	}
	if (po.req.TIF == execution.TIFMOO || po.req.TIF == execution.TIFMOC) && bar.Session != instrument.SessionRegular {
		po.barsRemaining = 1
		return po, true, nil
	}
	if lock := closingAuctionLock(po, bar); lock != pit.HygieneOK {
		rs.rejectOrder(dt, bar.Date, po.req, lock.String())
		return pendingOrder{}, false, nil
	}
	return rs.priceAndExecuteOrder(dt, po, bar, barCapKey{sym: bar.Symbol, idx: barIdx})
}

func closingAuctionLock(po pendingOrder, bar pit.MarketBar) pit.BarHygiene {
	if po.req.TIF != execution.TIFMOC {
		return pit.HygieneOK
	}
	return pit.CheckKRXClosingAuctionLock(bar, po.req.Side == ledger.SideBuy)
}

func (rs *runState) handleMissingBar(dt timeline.DecisionTime, ctxDate timeline.Date, po pendingOrder) (pendingOrder, bool) {
	ordMarket := po.req.Market
	if ordMarket == 0 {
		if lb, ok := rs.latestBars[po.req.Symbol]; ok {
			ordMarket = lb.Market
		}
	}
	if rs.hasEligibleSessionBar(po, ordMarket) && ctxDate.After(po.lastCheckedBarDate) {
		po.lastCheckedBarDate = ctxDate
		po.missingBarSessions++
		if po.missingBarSessions >= rs.missingBarLimit {
			rs.rejectOrder(dt, ctxDate, po.req, "expired_missing_bar")
			return pendingOrder{}, false
		}
	}
	return po, true
}

func (rs *runState) hasEligibleSessionBar(po pendingOrder, ordMarket instrument.Market) bool {
	for _, sb := range rs.stepBars {
		if BarOpenMicros(sb) <= po.submittedAt.Micros() {
			continue
		}
		if ordMarket == 0 {
			if sb.Symbol == po.req.Symbol {
				return true
			}
			continue
		}
		if sb.Market == ordMarket {
			return true
		}
	}
	return false
}

func findEligibleBarIndex(symBars []pit.MarketBar, submittedAt timeline.DecisionTime) int {
	for i, cand := range symBars {
		if BarOpenMicros(cand) > submittedAt.Micros() {
			return i
		}
	}
	return -1
}

func (rs *runState) checkReadyOrderPreconditions(po pendingOrder, bar pit.MarketBar) string {
	if isKRXMarket(bar.Market) && po.req.Qty.Ticks()%fixed.Scale != 0 {
		return "fractional_krx_qty"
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

func (rs *runState) checkReduceOnlySell(po pendingOrder) string {
	pos := rs.led.Positions[po.req.Symbol]
	if pos == nil || pos.Qty.IsZero() {
		return "reduce_only_no_position"
	}
	if po.req.Qty.Ticks() > pos.Qty.Ticks() {
		return "reduce_only_exceeds_position"
	}
	if pos.LockedQty.Ticks() > 0 && po.req.Qty.Ticks() > rs.led.UnlockedQty(po.req.Symbol).Ticks() {
		return "shares_locked"
	}
	return ""
}

func (rs *runState) checkReduceOnlyBuy(po pendingOrder) string {
	sp := rs.led.ShortPositions[po.req.Symbol]
	if sp == nil || sp.Qty.IsZero() {
		return "reduce_only_no_short"
	}
	if po.req.Qty.Ticks() > sp.Qty.Ticks() {
		return "reduce_only_exceeds_short"
	}
	return ""
}

func isGTCDeferrableHygiene(hyg pit.BarHygiene) bool {
	return hyg == pit.HygieneHalted || hyg == pit.HygieneVIHalt || hyg == pit.HygieneLimitUpLock || hyg == pit.HygieneLimitDownLock
}

func isGTCDeferrableOrderType(t execution.OrderType) bool {
	return t == execution.OrderLimit || t == execution.OrderStop || t == execution.OrderStopLimit
}

func checkOrderTickGrid(po pendingOrder, bar pit.MarketBar) string {
	if !isKRXMarket(bar.Market) {
		return ""
	}
	if (po.req.Type == execution.OrderLimit || po.req.Type == execution.OrderStopLimit) &&
		!instrument.IsOnKRXTickGrid(po.req.LimitPrice, bar.Market, bar.Date) {
		return "limit_price_off_tick_grid"
	}
	if (po.req.Type == execution.OrderStop || (po.req.Type == execution.OrderStopLimit && !po.stopTriggered)) &&
		!instrument.IsOnKRXTickGrid(po.req.StopPrice, bar.Market, bar.Date) {
		return "stop_price_off_tick_grid"
	}
	return ""
}

func (rs *runState) handleBarHygiene(dt timeline.DecisionTime, po pendingOrder, bar pit.MarketBar) (updated pendingOrder, done, keep bool) {
	hyg := pit.CheckKRXBarHygiene(bar, po.req.Side == ledger.SideBuy)
	if hyg == pit.HygieneOK {
		return po, false, false
	}
	if !isGTCDeferrableOrderType(po.req.Type) || po.req.TIF != execution.TIFGTC || !isGTCDeferrableHygiene(hyg) {
		rs.rejectOrder(dt, bar.Date, po.req, hyg.String())
		return pendingOrder{}, true, false
	}
	if reason := checkOrderTickGrid(po, bar); reason != "" {
		rs.rejectOrder(dt, bar.Date, po.req, reason)
		return pendingOrder{}, true, false
	}
	updated, keep = rs.requeueOrRejectGTC(dt, bar.Date, po, hyg.String())
	return updated, true, keep
}
