package main

import (
	"fmt"

	"parangsae/internal/engine"
	"parangsae/internal/event/buyback"
	"parangsae/internal/execution"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type flowSmartMoneyStrat struct {
	streakDays          int
	exitSellDays        int
	holdDays            int
	hist                *barHistory
	exitBySym           map[string]timeline.Date
	lastEnteredFlowDate map[string]timeline.Date
}

func (*flowSmartMoneyStrat) Name() string { return "kr_flow_smart_money_v1" }

func (s *flowSmartMoneyStrat) buildFlowExits(ctx *engine.CausalContext) []execution.OrderRequest {
	today := ctx.Date()
	var orders []execution.OrderRequest
	for _, sym := range ctx.HeldSymbols() {
		if ctx.HasPendingOrder(sym) {
			continue
		}
		ex, hasEx := s.exitBySym[sym]
		sellDate, sellStreak := matchedFlowSignStreak(ctx, sym, s.exitSellDays, -1)
		if sellStreak && !sellDate.After(s.lastEnteredFlowDate[sym]) {
			sellStreak = false
		}
		if (!hasEx || today.Before(ex)) && !sellStreak {
			continue
		}
		qty := ctx.PositionQty(sym)
		bar, hasBar := ctx.LatestBar(sym)
		if qty.IsZero() || !hasBar || !bar.VerifiedRaw {
			continue
		}
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("flow-exit:%s:%d", sym, ctx.DecisionTime().Micros()),
			Symbol:        sym, Market: resolveBarMarket(bar), Side: ledger.SideSell,
			Type: execution.OrderMarket, Qty: qty, Date: today, ReduceOnly: true,
		})
	}
	return orders
}

func (s *flowSmartMoneyStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.hist == nil {
		s.hist = newBarHistory(4)
		s.exitBySym = make(map[string]timeline.Date)
		s.lastEnteredFlowDate = make(map[string]timeline.Date)
	}
	s.hist.ingest(ctx, false)
	today := ctx.Date()
	cleanupInactiveExitDates(ctx, s.exitBySym, nil)
	orders := s.buildFlowExits(ctx)
	remCash := ctx.Cash().Ticks()
	for _, sym := range s.hist.symbols() {
		if !ctx.PositionQty(sym).IsZero() || ctx.HasPendingOrder(sym) {
			continue
		}
		flowDate, okStreak := matchedFlowSignStreak(ctx, sym, s.streakDays, 1)
		if !okStreak || !flowDate.After(s.lastEnteredFlowDate[sym]) || flowDate.Before(instrument.AddKRXTradingDays(today, -1)) {
			continue
		}
		cid := fmt.Sprintf("flow-buy:%s:%d", sym, ctx.DecisionTime().Micros())
		ord, reserved, ok := tryFiveSlotBuyOrder(ctx, sym, remCash, cid)
		if !ok {
			continue
		}
		remCash -= reserved
		s.lastEnteredFlowDate[sym] = flowDate
		s.exitBySym[sym] = instrument.AddKRXTradingDays(today, s.holdDays)
		orders = append(orders, ord)
	}
	return orders, nil
}

func flowRecordMatchesSign(fRec, pRec pit.SeriesRecord, sign int) bool {
	if fRec.Unit != pit.UnitKRW || pRec.Unit != pit.UnitKRW || fRec.Date != pRec.Date {
		return false
	}
	if sign > 0 {
		return fRec.Value > 0 && pRec.Value > 0
	}
	return fRec.Value < 0 && pRec.Value < 0
}

func matchedFlowSignStreak(ctx *engine.CausalContext, sym string, needDays int, sign int) (timeline.Date, bool) {
	if needDays <= 0 {
		return timeline.Date{}, false
	}
	fHist := ctx.SeriesHistory("FLOW_FOREIGN_NET_KRW", sym)
	pHist := ctx.SeriesHistory("FLOW_PENSION_NET_KRW", sym)
	if len(fHist) < needDays || len(pHist) < needDays {
		return timeline.Date{}, false
	}
	fTail, pTail := fHist[len(fHist)-needDays:], pHist[len(pHist)-needDays:]
	for i := 0; i < needDays; i++ {
		if !flowRecordMatchesSign(fTail[i], pTail[i], sign) {
			return timeline.Date{}, false
		}
		if i > 0 && !fTail[i].Date.After(fTail[i-1].Date) {
			return timeline.Date{}, false
		}
	}
	return fTail[needDays-1].Date, true
}

type nxtPostDisclosureStrat struct {
	maxGapBps     int64
	holdDays      int
	seenRcepts    map[string]bool
	parentByRcept map[string]string
	exitBySym     map[string]timeline.Date
}

func (*nxtPostDisclosureStrat) Name() string { return "kr_nxt_post_disclosure_v1" }

func isTradableNXTBar(bar pit.MarketBar, maxGapBps int64) bool {
	if !bar.VerifiedRaw || bar.IsVITriggered || bar.RawClose.Ticks() <= 0 || bar.PrevClose.Ticks() <= 0 {
		return false
	}
	if bar.Session != instrument.SessionNXTPre && bar.Session != instrument.SessionNXTAfter {
		return false
	}
	gap, okGap := clampedReturnBps(bar.RawClose, bar.PrevClose)
	return okGap && gap < maxGapBps
}

func (s *nxtPostDisclosureStrat) tryNXTEntry(ctx *engine.CausalContext, disc pit.DisclosureRecord, remCash int64) (execution.OrderRequest, int64, bool) {
	doc, ok := disc.Payload.(buyback.Doc)
	if !ok || doc.StockCode == "" || doc.Action != buyback.ActionAcquire {
		return execution.OrderRequest{}, 0, false
	}
	root := disclosureLineageRoot(doc.RceptNo, s.parentByRcept)
	if s.seenRcepts[root] || (disc.Supersedes != "" && s.seenRcepts[disc.Supersedes]) {
		s.seenRcepts[doc.RceptNo], s.seenRcepts[root] = true, true
		return execution.OrderRequest{}, 0, false
	}
	bar, hasBar := ctx.LatestBar(doc.StockCode)
	if s.seenRcepts[doc.RceptNo] || !hasBar || !isTradableNXTBar(bar, s.maxGapBps) {
		return execution.OrderRequest{}, 0, false
	}
	if !ctx.PositionQty(doc.StockCode).IsZero() || ctx.HasPendingOrder(doc.StockCode) {
		return execution.OrderRequest{}, 0, false
	}
	qty, reserved, ok := sizeFiveSlotEntry(remCash, bar.RawClose)
	if !ok {
		return execution.OrderRequest{}, 0, false
	}
	s.seenRcepts[doc.RceptNo], s.seenRcepts[root] = true, true
	hold := s.holdDays
	if hold <= 0 {
		hold = 5
	}
	s.exitBySym[doc.StockCode] = instrument.AddKRXTradingDays(ctx.Date(), hold)
	return execution.OrderRequest{
		ClientOrderID: fmt.Sprintf("nxt-buy:%s:%s:%d", doc.StockCode, doc.RceptNo, ctx.DecisionTime().Micros()),
		Symbol:        doc.StockCode, Market: resolveBarMarket(bar), Side: ledger.SideBuy,
		Type: execution.OrderLimit, TIF: execution.TIFGTC, LimitPrice: bar.RawClose,
		Qty: qty, ExpectedPrice: bar.RawClose, Date: ctx.Date(),
	}, reserved, true
}

func (s *nxtPostDisclosureStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.seenRcepts == nil {
		s.seenRcepts = make(map[string]bool)
		s.parentByRcept = make(map[string]string)
		s.exitBySym = make(map[string]timeline.Date)
	}
	updateDisclosureParents(ctx, s.parentByRcept)
	cleanupInactiveExitDates(ctx, s.exitBySym, nil)
	orders := buildScheduledExitOrders(ctx, s.exitBySym, "nxt-exit", dueFromSessionStart)
	remCash := ctx.Cash().Ticks()
	for _, disc := range ctx.ActiveDisclosures() {
		ord, reserved, ok := s.tryNXTEntry(ctx, disc, remCash)
		if !ok {
			continue
		}
		remCash -= reserved
		orders = append(orders, ord)
	}
	return orders, nil
}
