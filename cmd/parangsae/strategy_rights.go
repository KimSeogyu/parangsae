package main

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type rightsExchangeStrat struct {
	targetExit   map[string]timeline.Date
	pendingRcept map[string]string
	filledRcepts map[string]bool
}

func (*rightsExchangeStrat) Name() string { return "kr_rights_exrights_v1" }

func (s *rightsExchangeStrat) ensureInit() {
	if s.targetExit != nil {
		return
	}
	s.targetExit = make(map[string]timeline.Date)
	s.pendingRcept = make(map[string]string)
	s.filledRcepts = make(map[string]bool)
}

func (s *rightsExchangeStrat) syncHeldAndCleanup(ctx *engine.CausalContext, heldSyms []string) {
	for _, sym := range heldSyms {
		if r := s.pendingRcept[sym]; r != "" {
			s.filledRcepts[r] = true
		}
	}
	for sym := range s.targetExit {
		if ctx.PositionQty(sym).IsZero() && !ctx.HasPendingOrder(sym) {
			delete(s.targetExit, sym)
			delete(s.pendingRcept, sym)
		}
	}
}

func (s *rightsExchangeStrat) buildRightsExitOrders(ctx *engine.CausalContext, heldSyms []string) []execution.OrderRequest {
	var orders []execution.OrderRequest
	for _, sym := range heldSyms {
		exitDate, hasExit := s.targetExit[sym]
		if !hasExit || ctx.Date().Before(exitDate) || ctx.HasPendingOrder(sym) {
			continue
		}
		qty := ctx.PositionQty(sym)
		if qty.IsZero() {
			continue
		}
		mkt := instrument.MarketKRXKOSPI
		if bar, hasBar := ctx.LatestBar(sym); hasBar {
			mkt = resolveBarMarket(bar)
		}
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("rights-exit:%s:%d", sym, ctx.DecisionTime().Micros()),
			Symbol:        sym,
			Market:        mkt,
			Side:          ledger.SideSell,
			Type:          execution.OrderMarket,
			Qty:           qty,
			Date:          ctx.Date(),
			ReduceOnly:    true,
		})
	}
	return orders
}

func (s *rightsExchangeStrat) tryRightsEntry(ctx *engine.CausalContext, disc pit.DisclosureRecord, remCashTicks int64) (execution.OrderRequest, int64, bool) {
	doc, ok := disc.Payload.(rights.RightsOfferingDoc)
	if !ok || doc.IsWithdrawn || doc.IsPreferred || doc.Method != rights.MethodShareholderAllotment || doc.ExRightsDate.IsZero() {
		return execution.OrderRequest{}, 0, false
	}
	if ctx.Date() != doc.ExRightsDate || s.filledRcepts[doc.RceptNo] {
		return execution.OrderRequest{}, 0, false
	}
	if _, hasTarget := s.targetExit[doc.StockCode]; hasTarget {
		return execution.OrderRequest{}, 0, false
	}
	if !ctx.PositionQty(doc.StockCode).IsZero() || ctx.HasPendingOrder(doc.StockCode) {
		return execution.OrderRequest{}, 0, false
	}
	bar, hasBar := ctx.LatestBar(doc.StockCode)
	if !hasBar || bar.Date != doc.ExRightsDate || bar.RawClose.IsZero() {
		return execution.OrderRequest{}, 0, false
	}
	qty, reservedTicks, ok := sizeFiveSlotEntry(remCashTicks, bar.RawClose)
	if !ok {
		return execution.OrderRequest{}, 0, false
	}
	s.targetExit[doc.StockCode] = instrument.AddKRXTradingDays(doc.ExRightsDate, 5)
	s.pendingRcept[doc.StockCode] = doc.RceptNo
	return execution.OrderRequest{
		ClientOrderID: fmt.Sprintf("rights-entry:%s:%s:%d", doc.StockCode, doc.RceptNo, ctx.DecisionTime().Micros()),
		Symbol:        doc.StockCode,
		Market:        resolveBarMarket(bar),
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		Qty:           qty,
		ExpectedPrice: bar.RawClose,
		Date:          ctx.Date(),
	}, reservedTicks, true
}

func (s *rightsExchangeStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	s.ensureInit()
	heldSyms := ctx.HeldSymbols()
	s.syncHeldAndCleanup(ctx, heldSyms)
	orders := s.buildRightsExitOrders(ctx, heldSyms)
	remCashTicks := ctx.Cash().Ticks()
	for _, disc := range ctx.ActiveDisclosures() {
		ord, reserved, ok := s.tryRightsEntry(ctx, disc, remCashTicks)
		if !ok {
			continue
		}
		remCashTicks -= reserved
		orders = append(orders, ord)
	}
	return orders, nil
}
