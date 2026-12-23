package main

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type tenderExchangeStrat struct {
	minDiscountBps int64
	targetExit     map[string]timeline.Date
	entryEndDate   map[string]timeline.Date
	pendingRcept   map[string]string
	entryRoot      map[string]string
	entryAvail     map[string]timeline.AvailableTs
	cancelledAvail map[string]timeline.AvailableTs
	entered        map[string]bool
	filledRcepts   map[string]bool
	parentByRcept  map[string]string
}

type activeOfferInfo struct {
	doc     tender.OfferDoc
	avail   timeline.AvailableTs
	rceptNo string
}

func (*tenderExchangeStrat) Name() string { return "kr_tender_exchange_v1" }

func (s *tenderExchangeStrat) ensureInit() {
	if s.targetExit != nil {
		return
	}
	s.targetExit = make(map[string]timeline.Date)
	s.entryEndDate = make(map[string]timeline.Date)
	s.pendingRcept = make(map[string]string)
	s.entryRoot = make(map[string]string)
	s.entryAvail = make(map[string]timeline.AvailableTs)
	s.cancelledAvail = make(map[string]timeline.AvailableTs)
	s.entered = make(map[string]bool)
	s.filledRcepts = make(map[string]bool)
	s.parentByRcept = make(map[string]string)
}

func (s *tenderExchangeStrat) markSymbolActiveOffersFilled(sym string, active []pit.DisclosureRecord) {
	if sym == "" {
		return
	}
	if r := s.pendingRcept[sym]; r != "" {
		s.filledRcepts[r] = true
		if root := disclosureLineageRoot(r, s.parentByRcept); root != "" {
			s.filledRcepts[root] = true
		}
	}
	entryRoot := s.entryRoot[sym]
	for _, disc := range active {
		doc, ok := disc.Payload.(tender.OfferDoc)
		if !ok || doc.StockCode != sym || doc.RceptNo == "" {
			continue
		}
		docRoot := disclosureLineageRoot(doc.RceptNo, s.parentByRcept)
		if entryRoot == "" || docRoot == entryRoot {
			s.filledRcepts[doc.RceptNo] = true
			s.filledRcepts[docRoot] = true
		}
	}
}

func (s *tenderExchangeStrat) syncHeldAndCleanup(ctx *engine.CausalContext, active []pit.DisclosureRecord, heldSyms []string) {
	for _, sym := range heldSyms {
		s.entered[sym] = true
		s.markSymbolActiveOffersFilled(sym, active)
	}
	for sym := range s.entered {
		s.markSymbolActiveOffersFilled(sym, active)
	}
	for sym := range s.targetExit {
		if ctx.PositionQty(sym).IsZero() && !ctx.HasPendingOrder(sym) {
			delete(s.targetExit, sym)
			delete(s.entryEndDate, sym)
			delete(s.pendingRcept, sym)
			delete(s.entryRoot, sym)
			delete(s.entryAvail, sym)
			delete(s.entered, sym)
		}
	}
}

func (s *tenderExchangeStrat) markCancelledOffers(resDoc tender.ResultDoc, disc pit.DisclosureRecord, discRoot string, active []pit.DisclosureRecord) {
	for _, ad := range active {
		od, isOffer := ad.Payload.(tender.OfferDoc)
		if !isOffer || od.StockCode != resDoc.StockCode || ad.AvailableTs.Micros() > disc.AvailableTs.Micros() || od.RceptNo == "" {
			continue
		}
		odRoot := disclosureLineageRoot(od.RceptNo, s.parentByRcept)
		if disc.Supersedes == "" || odRoot == discRoot {
			s.filledRcepts[od.RceptNo] = true
			s.filledRcepts[odRoot] = true
		}
	}
}

func (s *tenderExchangeStrat) cancelMatchesEntry(sym string, disc pit.DisclosureRecord, discRoot string) bool {
	entryAv := s.entryAvail[sym]
	entryRoot := s.entryRoot[sym]
	if disc.Supersedes != "" && entryRoot != "" {
		return discRoot == entryRoot
	}
	return (disc.Supersedes != "" && disc.Supersedes == s.pendingRcept[sym]) ||
		entryAv.Micros() == 0 ||
		disc.AvailableTs.Micros() >= entryAv.Micros()
}

func (s *tenderExchangeStrat) processTenderCancellations(ctx *engine.CausalContext, active []pit.DisclosureRecord) map[string]bool {
	var cancelledHeld map[string]bool
	for _, disc := range active {
		resDoc, ok := disc.Payload.(tender.ResultDoc)
		if !ok || !resDoc.WasCancelled || resDoc.StockCode == "" {
			continue
		}
		if prev := s.cancelledAvail[resDoc.StockCode]; disc.AvailableTs.Micros() > prev.Micros() {
			s.cancelledAvail[resDoc.StockCode] = disc.AvailableTs
		}
		discRoot := disclosureLineageRoot(disc.RceptNo, s.parentByRcept)
		s.markCancelledOffers(resDoc, disc, discRoot, active)
		if ctx.PositionQty(resDoc.StockCode).IsZero() || !s.cancelMatchesEntry(resDoc.StockCode, disc, discRoot) {
			continue
		}
		if cancelledHeld == nil {
			cancelledHeld = make(map[string]bool)
		}
		cancelledHeld[resDoc.StockCode] = true
		s.targetExit[resDoc.StockCode] = ctx.Date()
		s.markSymbolActiveOffersFilled(resDoc.StockCode, active)
	}
	return cancelledHeld
}

func isEligibleTenderOffer(doc tender.OfferDoc) bool {
	return doc.IsCash && !doc.IsShareSwap && !doc.IsPreferred && doc.Condition == tender.ConditionUnconditionalFull
}

func (s *tenderExchangeStrat) indexLatestOffers(active []pit.DisclosureRecord) map[string]activeOfferInfo {
	latestByRoot := make(map[string]activeOfferInfo)
	for _, disc := range active {
		od, ok := disc.Payload.(tender.OfferDoc)
		if !ok || od.StockCode == "" || od.RceptNo == "" {
			continue
		}
		root := disclosureLineageRoot(od.RceptNo, s.parentByRcept)
		prev, exists := latestByRoot[root]
		newer := !exists || disc.AvailableTs.Micros() > prev.avail.Micros() ||
			(disc.AvailableTs.Micros() == prev.avail.Micros() && od.RceptNo > prev.rceptNo)
		if newer {
			latestByRoot[root] = activeOfferInfo{doc: od, avail: disc.AvailableTs, rceptNo: od.RceptNo}
		}
	}
	return latestByRoot
}

func (s *tenderExchangeStrat) updateSingleHeldExit(sym string, today timeline.Date, latestByRoot map[string]activeOfferInfo) {
	if s.entryRoot[sym] == "" {
		return
	}
	offer, ok := latestByRoot[s.entryRoot[sym]]
	if !ok || offer.doc.StockCode != sym {
		return
	}
	if entryAv := s.entryAvail[sym]; entryAv.Micros() > 0 && offer.avail.Micros() < entryAv.Micros() {
		return
	}
	if !isEligibleTenderOffer(offer.doc) {
		s.targetExit[sym] = today
		return
	}
	if !offer.doc.EndDate.IsZero() && offer.doc.EndDate != s.entryEndDate[sym] {
		s.entryEndDate[sym] = offer.doc.EndDate
		newExit := instrument.AddKRXTradingDays(offer.doc.EndDate, -3)
		if !newExit.After(today) {
			newExit = today
		}
		s.targetExit[sym] = newExit
	}
}

func (s *tenderExchangeStrat) updateHeldTenderExits(today timeline.Date, active []pit.DisclosureRecord, heldSyms []string, cancelledHeld map[string]bool) {
	latestByRoot := s.indexLatestOffers(active)
	for _, sym := range heldSyms {
		if !cancelledHeld[sym] {
			s.updateSingleHeldExit(sym, today, latestByRoot)
		}
	}
}

func (s *tenderExchangeStrat) buildTenderExitOrders(ctx *engine.CausalContext, active []pit.DisclosureRecord, heldSyms []string, cancelledHeld map[string]bool) []execution.OrderRequest {
	var orders []execution.OrderRequest
	for _, sym := range heldSyms {
		exitDate, hasExit := s.targetExit[sym]
		shouldExit := cancelledHeld[sym] || (hasExit && !ctx.Date().Before(exitDate))
		if !shouldExit || ctx.HasPendingOrder(sym) {
			continue
		}
		qty := ctx.PositionQty(sym)
		if qty.IsZero() {
			continue
		}
		s.markSymbolActiveOffersFilled(sym, active)
		mkt := instrument.MarketKRXKOSPI
		if bar, hasBar := ctx.LatestBar(sym); hasBar {
			mkt = resolveBarMarket(bar)
		}
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("exit:%s:%d", sym, ctx.DecisionTime().Micros()),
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

func isTenderBarTradable(bar pit.MarketBar, hasBar bool) bool {
	return hasBar && bar.VerifiedRaw && !bar.IsHalted && !bar.IsDelisted && !bar.IsVITriggered && !bar.Volume.IsZero() && !bar.RawClose.IsZero()
}

func (s *tenderExchangeStrat) canEnterTenderDoc(ctx *engine.CausalContext, disc pit.DisclosureRecord, doc tender.OfferDoc) (string, bool) {
	if !isEligibleTenderOffer(doc) || doc.EndDate.IsZero() || !instrument.AddKRXTradingDays(doc.EndDate, -2).After(ctx.Date()) {
		return "", false
	}
	if cancelAv := s.cancelledAvail[doc.StockCode]; cancelAv.Micros() > 0 && cancelAv.Micros() >= disc.AvailableTs.Micros() {
		s.filledRcepts[doc.RceptNo] = true
		return "", false
	}
	docRoot := disclosureLineageRoot(doc.RceptNo, s.parentByRcept)
	if s.filledRcepts[doc.RceptNo] || s.filledRcepts[docRoot] {
		return "", false
	}
	if _, hasTarget := s.targetExit[doc.StockCode]; hasTarget {
		return "", false
	}
	return docRoot, ctx.PositionQty(doc.StockCode).IsZero() && !ctx.HasPendingOrder(doc.StockCode)
}

func (s *tenderExchangeStrat) tryTenderEntry(ctx *engine.CausalContext, disc pit.DisclosureRecord, remCashTicks int64) (execution.OrderRequest, int64, bool) {
	doc, ok := disc.Payload.(tender.OfferDoc)
	if !ok {
		return execution.OrderRequest{}, 0, false
	}
	docRoot, ready := s.canEnterTenderDoc(ctx, disc, doc)
	if !ready {
		return execution.OrderRequest{}, 0, false
	}
	bar, hasBar := ctx.LatestBar(doc.StockCode)
	if !isTenderBarTradable(bar, hasBar) {
		return execution.OrderRequest{}, 0, false
	}
	discBps, err := tender.DiscountBps(doc.OfferPrice, bar.RawClose)
	if err != nil || discBps.Int64() < s.minDiscountBps {
		return execution.OrderRequest{}, 0, false
	}
	qty, reservedTicks, ok := sizeFiveSlotEntry(remCashTicks, bar.RawClose)
	if !ok {
		return execution.OrderRequest{}, 0, false
	}
	exitDt := instrument.AddKRXTradingDays(doc.EndDate, -3)
	if !exitDt.After(ctx.Date()) {
		exitDt = instrument.AddKRXTradingDays(doc.EndDate, -2)
	}
	s.targetExit[doc.StockCode], s.entryEndDate[doc.StockCode] = exitDt, doc.EndDate
	s.pendingRcept[doc.StockCode], s.entryRoot[doc.StockCode], s.entryAvail[doc.StockCode] = doc.RceptNo, docRoot, disc.AvailableTs
	return execution.OrderRequest{
		ClientOrderID: fmt.Sprintf("entry:%s:%s:%d", doc.StockCode, doc.RceptNo, ctx.DecisionTime().Micros()),
		Symbol:        doc.StockCode, Market: resolveBarMarket(bar), Side: ledger.SideBuy,
		Type: execution.OrderMarket, Qty: qty, ExpectedPrice: bar.RawClose, Date: ctx.Date(),
	}, reservedTicks, true
}

func (s *tenderExchangeStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	s.ensureInit()
	updateDisclosureParents(ctx, s.parentByRcept)
	active := ctx.ActiveDisclosures()
	heldSyms := ctx.HeldSymbols()
	s.syncHeldAndCleanup(ctx, active, heldSyms)
	cancelledHeld := s.processTenderCancellations(ctx, active)
	s.updateHeldTenderExits(ctx.Date(), active, heldSyms, cancelledHeld)
	orders := s.buildTenderExitOrders(ctx, active, heldSyms, cancelledHeld)
	remCashTicks := ctx.Cash().Ticks()
	for _, disc := range active {
		ord, reserved, ok := s.tryTenderEntry(ctx, disc, remCashTicks)
		if !ok {
			continue
		}
		remCashTicks -= reserved
		orders = append(orders, ord)
	}
	return orders, nil
}
