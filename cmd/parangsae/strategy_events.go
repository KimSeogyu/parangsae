package main

import (
	"fmt"

	"parangsae/internal/engine"
	"parangsae/internal/event/buyback"
	"parangsae/internal/event/governance"
	"parangsae/internal/event/mezzanine"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

func syncLineageSeen(discs []pit.DisclosureRecord, parents map[string]string, seen map[string]bool) {
	for _, disc := range discs {
		root := disclosureLineageRoot(disc.RceptNo, parents)
		if seen[root] || (disc.Supersedes != "" && seen[disc.Supersedes]) {
			seen[disc.RceptNo] = true
			seen[root] = true
		}
	}
}

func cleanupInactiveExitDates(ctx *engine.CausalContext, exitBySym map[string]timeline.Date, entryTime map[string]timeline.UtcMicros) {
	for sym := range exitBySym {
		if ctx.PositionQty(sym).IsZero() && !ctx.HasPendingOrder(sym) {
			delete(exitBySym, sym)
			if entryTime != nil {
				delete(entryTime, sym)
			}
		}
	}
}

type exitDue func(ctx *engine.CausalContext, exitDate timeline.Date) bool

func dueFromSessionStart(ctx *engine.CausalContext, exitDate timeline.Date) bool {
	return !ctx.Date().Before(exitDate)
}

func dueAfterSessionClose(ctx *engine.CausalContext, lastCum timeline.Date) bool {
	return ctx.DecisionTime().Micros() >= lastCum.KSTMarketCloseMicros()
}

func buildScheduledExitOrders(ctx *engine.CausalContext, exitBySym map[string]timeline.Date, prefix string, due exitDue) []execution.OrderRequest {
	today := ctx.Date()
	var orders []execution.OrderRequest
	for _, sym := range ctx.HeldSymbols() {
		ex, ok := exitBySym[sym]
		if !ok || !due(ctx, ex) || ctx.HasPendingOrder(sym) {
			continue
		}
		qty := ctx.PositionQty(sym)
		bar, hasBar := ctx.LatestBar(sym)
		if qty.IsZero() || !hasBar || !bar.VerifiedRaw {
			continue
		}
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("%s:%s:%d", prefix, sym, ctx.DecisionTime().Micros()),
			Symbol:        sym,
			Market:        resolveBarMarket(bar),
			Side:          ledger.SideSell,
			Type:          execution.OrderMarket,
			Qty:           qty,
			Date:          today,
			ReduceOnly:    true,
		})
	}
	return orders
}

func tryFiveSlotBuyOrder(ctx *engine.CausalContext, sym string, remCash int64, cid string) (execution.OrderRequest, int64, bool) {
	if !ctx.PositionQty(sym).IsZero() || ctx.HasPendingOrder(sym) {
		return execution.OrderRequest{}, 0, false
	}
	bar, hasBar := ctx.LatestBar(sym)
	if !hasBar || !bar.VerifiedRaw || bar.RawClose.Ticks() <= 0 {
		return execution.OrderRequest{}, 0, false
	}
	qty, reserved, ok := sizeFiveSlotEntry(remCash, bar.RawClose)
	if !ok {
		return execution.OrderRequest{}, 0, false
	}
	return execution.OrderRequest{
		ClientOrderID: cid,
		Symbol:        sym,
		Market:        resolveBarMarket(bar),
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		Qty:           qty,
		ExpectedPrice: bar.RawClose,
		Date:          ctx.Date(),
	}, reserved, true
}

type buybackCliffStrat struct {
	holdDays      int
	exitBySym     map[string]timeline.Date
	entryTime     map[string]timeline.UtcMicros
	seenRcepts    map[string]bool
	parentByRcept map[string]string
}

func (*buybackCliffStrat) Name() string { return "kr_buyback_cliff_v1" }

func (s *buybackCliffStrat) markThirdPartyExits(ctx *engine.CausalContext, discs []pit.DisclosureRecord) {
	today := ctx.Date()
	for _, disc := range discs {
		doc, ok := disc.Payload.(buyback.Doc)
		if !ok || doc.StockCode == "" || !doc.IsThirdPartyOrEB || ctx.PositionQty(doc.StockCode).IsZero() {
			continue
		}
		if entryUs := s.entryTime[doc.StockCode]; entryUs == 0 || disc.AvailableTs.Micros() > entryUs {
			s.exitBySym[doc.StockCode] = today
		}
	}
}

func (s *buybackCliffStrat) tryBuybackEntry(ctx *engine.CausalContext, disc pit.DisclosureRecord, remCash int64) (execution.OrderRequest, int64, bool) {
	doc, ok := disc.Payload.(buyback.Doc)
	if !ok || doc.StockCode == "" || (doc.Action != buyback.ActionCancel && doc.Action != buyback.ActionAcquire) {
		return execution.OrderRequest{}, 0, false
	}
	if doc.Shares <= 0 && doc.AmountKRW <= 0 {
		return execution.OrderRequest{}, 0, false
	}
	root := disclosureLineageRoot(doc.RceptNo, s.parentByRcept)
	if s.seenRcepts[doc.RceptNo] || s.seenRcepts[root] {
		return execution.OrderRequest{}, 0, false
	}
	cid := fmt.Sprintf("bb-buy:%s:%s:%d", doc.StockCode, doc.RceptNo, ctx.DecisionTime().Micros())
	ord, reserved, ok := tryFiveSlotBuyOrder(ctx, doc.StockCode, remCash, cid)
	if !ok {
		return execution.OrderRequest{}, 0, false
	}
	s.seenRcepts[doc.RceptNo], s.seenRcepts[root] = true, true
	s.entryTime[doc.StockCode] = ctx.DecisionTime().Micros()
	s.exitBySym[doc.StockCode] = instrument.AddKRXTradingDays(ctx.Date(), s.holdDays)
	return ord, reserved, true
}

func (s *buybackCliffStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.exitBySym == nil {
		s.exitBySym = make(map[string]timeline.Date)
		s.entryTime = make(map[string]timeline.UtcMicros)
		s.seenRcepts = make(map[string]bool)
		s.parentByRcept = make(map[string]string)
	}
	updateDisclosureParents(ctx, s.parentByRcept)
	discs := ctx.ActiveDisclosures()
	cleanupInactiveExitDates(ctx, s.exitBySym, s.entryTime)
	syncLineageSeen(discs, s.parentByRcept, s.seenRcepts)
	s.markThirdPartyExits(ctx, discs)
	orders := buildScheduledExitOrders(ctx, s.exitBySym, "bb-exit", dueFromSessionStart)
	remCash := ctx.Cash().Ticks()
	for _, disc := range discs {
		ord, reserved, ok := s.tryBuybackEntry(ctx, disc, remCash)
		if !ok {
			continue
		}
		remCash -= reserved
		orders = append(orders, ord)
	}
	return orders, nil
}

type dividendCarryStrat struct {
	minYieldBps   int64
	entryLeadDays int
	exitBySym     map[string]timeline.Date
	seenRcepts    map[string]bool
	parentByRcept map[string]string
}

func (*dividendCarryStrat) Name() string { return "kr_dividend_carry_v1" }

func meetsDividendYield(ctx *engine.CausalContext, doc governance.Doc, minYieldBps int64) bool {
	bar, hasBar := ctx.LatestBar(doc.StockCode)
	if !hasBar || !bar.VerifiedRaw || bar.RawClose.Ticks() <= 0 {
		return false
	}
	dpsTicks, err := fixed.CheckedMul(doc.DPS, fixed.Scale)
	if err != nil {
		return false
	}
	yieldBps, err := fixed.MulDivFloor(dpsTicks, fixed.BpsDenom, bar.RawClose.Ticks())
	return err == nil && yieldBps >= minYieldBps
}

func (s *dividendCarryStrat) tryDividendEntry(ctx *engine.CausalContext, disc pit.DisclosureRecord, remCash int64) (execution.OrderRequest, int64, bool) {
	doc, ok := disc.Payload.(governance.Doc)
	if !ok || doc.Kind != governance.EventDividend || doc.StockCode == "" || doc.RecordDate.IsZero() || doc.DPS <= 0 {
		return execution.OrderRequest{}, 0, false
	}
	root := disclosureLineageRoot(doc.RceptNo, s.parentByRcept)
	if s.seenRcepts[doc.RceptNo] || s.seenRcepts[root] {
		return execution.OrderRequest{}, 0, false
	}
	lastCum := instrument.AddKRXTradingDays(instrument.KRXExRightsDate(doc.RecordDate), -1)
	today := ctx.Date()
	if !today.Before(lastCum) || today.Before(instrument.AddKRXTradingDays(lastCum, -s.entryLeadDays)) || !meetsDividendYield(ctx, doc, s.minYieldBps) {
		return execution.OrderRequest{}, 0, false
	}
	cid := fmt.Sprintf("div-buy:%s:%s:%d", doc.StockCode, doc.RceptNo, ctx.DecisionTime().Micros())
	ord, reserved, ok := tryFiveSlotBuyOrder(ctx, doc.StockCode, remCash, cid)
	if !ok {
		return execution.OrderRequest{}, 0, false
	}
	s.seenRcepts[doc.RceptNo], s.seenRcepts[root] = true, true
	s.exitBySym[doc.StockCode] = lastCum
	return ord, reserved, true
}

func (s *dividendCarryStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.exitBySym == nil {
		s.exitBySym = make(map[string]timeline.Date)
		s.seenRcepts = make(map[string]bool)
		s.parentByRcept = make(map[string]string)
	}
	cleanupInactiveExitDates(ctx, s.exitBySym, nil)
	updateDisclosureParents(ctx, s.parentByRcept)
	activeDiscs := ctx.ActiveDisclosures()
	syncLineageSeen(activeDiscs, s.parentByRcept, s.seenRcepts)
	orders := buildScheduledExitOrders(ctx, s.exitBySym, "div-exit", dueAfterSessionClose)
	remCash := ctx.Cash().Ticks()
	for _, disc := range activeDiscs {
		ord, reserved, ok := s.tryDividendEntry(ctx, disc, remCash)
		if !ok {
			continue
		}
		remCash -= reserved
		orders = append(orders, ord)
	}
	return orders, nil
}

type cbRefixStrat struct {
	holdDays      int
	exitBySym     map[string]timeline.Date
	seenRcepts    map[string]bool
	parentByRcept map[string]string
}

func (*cbRefixStrat) Name() string { return "kr_cb_refix_v1" }

func (s *cbRefixStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.exitBySym == nil {
		s.exitBySym = make(map[string]timeline.Date)
		s.seenRcepts = make(map[string]bool)
		s.parentByRcept = make(map[string]string)
	}
	today := ctx.Date()
	cleanupInactiveExitDates(ctx, s.exitBySym, nil)
	updateDisclosureParents(ctx, s.parentByRcept)
	activeDiscs := ctx.ActiveDisclosures()
	syncLineageSeen(activeDiscs, s.parentByRcept, s.seenRcepts)
	orders := buildScheduledExitOrders(ctx, s.exitBySym, "cb-exit", dueFromSessionStart)
	remCash := ctx.Cash().Ticks()
	for _, disc := range activeDiscs {
		doc, ok := disc.Payload.(mezzanine.Doc)
		if !ok || doc.StockCode == "" || doc.Kind != mezzanine.EventRefix {
			continue
		}
		root := disclosureLineageRoot(doc.RceptNo, s.parentByRcept)
		if s.seenRcepts[doc.RceptNo] || s.seenRcepts[root] {
			continue
		}
		if doc.IsUpwardRefix || doc.ConversionPrice <= 0 || doc.PrevPrice <= 0 || doc.ConversionPrice >= doc.PrevPrice || doc.FloorRefixBps.Int64() == 0 || doc.FloorRefixBps.Int64() > 7500 {
			continue
		}
		cid := fmt.Sprintf("cb-buy:%s:%s:%d", doc.StockCode, doc.RceptNo, ctx.DecisionTime().Micros())
		ord, reserved, ok := tryFiveSlotBuyOrder(ctx, doc.StockCode, remCash, cid)
		if !ok {
			continue
		}
		remCash -= reserved
		s.seenRcepts[doc.RceptNo], s.seenRcepts[root] = true, true
		s.exitBySym[doc.StockCode] = instrument.AddKRXTradingDays(today, s.holdDays)
		orders = append(orders, ord)
	}
	return orders, nil
}
