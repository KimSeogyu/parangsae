package main

import (
	"strconv"

	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func isEligibleTenderOffer(doc tender.OfferDoc) bool {
	return doc.IsCash && !doc.IsShareSwap && !doc.IsPreferred && doc.Condition == tender.ConditionUnconditionalFull
}

func (s *tenderExchangeStrat) indexLatestOffers(active []stratDisclosure) map[string]activeOfferInfo {
	latestByRoot := make(map[string]activeOfferInfo)
	for _, disc := range active {
		od, ok := disc.Detail.(tender.OfferDoc)
		if !ok || od.StockCode == "" || od.RceptNo == "" {
			continue
		}
		root := disclosureLineageRoot(od.RceptNo, s.discs.parent)
		prev, exists := latestByRoot[root]
		newer := !exists || disc.AvailUs > prev.availUs ||
			(disc.AvailUs == prev.availUs && od.RceptNo > prev.rceptNo)
		if newer {
			latestByRoot[root] = activeOfferInfo{doc: od, availUs: disc.AvailUs, rceptNo: od.RceptNo}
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
	if entryAv := s.entryAvail[sym]; entryAv > 0 && offer.availUs < entryAv {
		return
	}
	if !isEligibleTenderOffer(offer.doc) {
		s.targetExit[sym] = today
		return
	}
	if !offer.doc.EndDate.IsZero() && offer.doc.EndDate != s.entryEndDate[sym] {
		s.entryEndDate[sym] = offer.doc.EndDate
		newExit := krxCalendar().AddTradingDays(offer.doc.EndDate, -3)
		if !newExit.After(today) {
			newExit = today
		}
		s.targetExit[sym] = newExit
	}
}

func (s *tenderExchangeStrat) updateHeldTenderExits(today timeline.Date, active []stratDisclosure, heldIDs []spec.InstrumentID, cancelledHeld map[string]bool) {
	latestByRoot := s.indexLatestOffers(active)
	for _, id := range heldIDs {
		if !cancelledHeld[id.NativeSymbol] {
			s.updateSingleHeldExit(id.NativeSymbol, today, latestByRoot)
		}
	}
}

func (s *tenderExchangeStrat) buildTenderExitOrders(availUs int64, view runtime.PortfolioView, active []stratDisclosure, cancelledHeld map[string]bool) []runtime.Intent {
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(availUs))
	var intents []runtime.Intent
	for _, id := range heldLongInstruments(view) {
		sym := id.NativeSymbol
		exitDate, hasExit := s.targetExit[sym]
		shouldExit := cancelledHeld[sym] || (hasExit && !today.Before(exitDate))
		if !shouldExit || hasWorkingOrder(view, id) {
			continue
		}
		qty := longPositionQty(view, id)
		if qty.IsZero() {
			continue
		}
		s.markSymbolActiveOffersFilled(sym, active)
		intents = append(intents, buildIntent(intentBuildReq{
			id: id, realm: realmForInstrument(view, id), side: spec.SideSell,
			orderType: spec.OrderMarket, tif: spec.TIFDay, qty: qty,
			reduce: true, intentID: makeIntentID("exit", sym, availUs),
		}))
	}
	return intents
}

func isTenderBarTradable(bar stratBar, hasBar bool) bool {
	if !hasBar || bar.Flags&timeline.FactFlagBarVerifiedRaw == 0 {
		return false
	}
	if bar.Flags&(timeline.FactFlagBarHalted|timeline.FactFlagBarDelisted|timeline.FactFlagBarVITriggered) != 0 {
		return false
	}
	return bar.Volume.Sign() > 0 && bar.Close.Sign() > 0
}

func (s *tenderExchangeStrat) canEnterTenderDoc(availUs int64, view runtime.PortfolioView, disc stratDisclosure, doc tender.OfferDoc) (string, bool) {
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(availUs))
	cal := krxCalendar()
	if !isEligibleTenderOffer(doc) || doc.EndDate.IsZero() || !cal.AddTradingDays(doc.EndDate, -2).After(today) {
		return "", false
	}
	if cancelAv := s.cancelledAvail[doc.StockCode]; cancelAv > 0 && cancelAv >= disc.AvailUs {
		s.filledRcepts[doc.RceptNo] = true
		return "", false
	}
	docRoot := disclosureLineageRoot(doc.RceptNo, s.discs.parent)
	if s.filledRcepts[doc.RceptNo] || s.filledRcepts[docRoot] {
		return "", false
	}
	if _, hasTarget := s.targetExit[doc.StockCode]; hasTarget {
		return "", false
	}
	id, hasID := s.feed.idForSymbol(doc.StockCode, view)
	if !hasID || id.IsZero() {
		return "", false
	}
	return docRoot, longPositionQty(view, id).IsZero() && !hasWorkingOrder(view, id)
}

func (s *tenderExchangeStrat) tryTenderEntry(availUs int64, view runtime.PortfolioView, disc stratDisclosure, remCash fixed.Int128) (runtime.Intent, fixed.Int128, bool) {
	doc, ok := disc.Detail.(tender.OfferDoc)
	if !ok {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	docRoot, ready := s.canEnterTenderDoc(availUs, view, disc, doc)
	if !ready {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	id, _ := s.feed.idForSymbol(doc.StockCode, view)
	bar, hasBar := s.feed.LatestBars[id]
	if !isTenderBarTradable(bar, hasBar) {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	discBps, err := tender.DiscountBps(doc.OfferPrice, bar.Close)
	if err != nil || discBps.Int64() < s.minDiscountBps {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	qty, reserved, ok := sizeFiveSlotEntry(remCash, bar.Close)
	if !ok {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	cal := krxCalendar()
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(availUs))
	exitDt := cal.AddTradingDays(doc.EndDate, -3)
	if !exitDt.After(today) {
		exitDt = cal.AddTradingDays(doc.EndDate, -2)
	}
	s.targetExit[doc.StockCode], s.entryEndDate[doc.StockCode] = exitDt, doc.EndDate
	s.pendingRcept[doc.StockCode], s.entryRoot[doc.StockCode], s.entryAvail[doc.StockCode] = doc.RceptNo, docRoot, disc.AvailUs
	cid := "entry:" + doc.StockCode + ":" + doc.RceptNo + ":" + strconv.FormatInt(availUs, 10)
	return buildIntent(intentBuildReq{
		id: id, realm: realmForInstrument(view, id), side: spec.SideBuy,
		orderType: spec.OrderMarket, tif: spec.TIFDay, qty: qty, intentID: cid,
	}), reserved, true
}

func (s *tenderExchangeStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	s.ensureInit()
	defer s.feed.clearStep()
	active := s.discs.activeList()
	heldIDs := heldLongInstruments(view)
	s.syncHeldAndCleanup(view, active, heldIDs)
	cancelledHeld := s.processTenderCancellations(availUs, view, active)
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(availUs))
	s.updateHeldTenderExits(today, active, heldIDs, cancelledHeld)
	intents := s.buildTenderExitOrders(availUs, view, active, cancelledHeld)
	remCash := view.Cash(view.DefaultRealm(), spec.AssetKRW)
	for _, disc := range active {
		ord, reserved, ok := s.tryTenderEntry(availUs, view, disc, remCash)
		if !ok {
			continue
		}
		remCash, _ = remCash.Sub(reserved)
		intents = append(intents, ord)
	}
	return intents, nil
}
