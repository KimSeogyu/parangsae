package main

import (
	"encoding/json"
	"strconv"

	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type rightsExchangeStrat struct {
	feed         stratFeedState
	discs        stratDisclosureIndex
	targetExit   map[string]timeline.Date
	pendingRcept map[string]string
	filledRcepts map[string]bool
}

type rightsExchangeSnapshot struct {
	Feed         stratFeedState           `json:"feed"`
	RawDiscs     []stratDisclosureRaw     `json:"raw_discs"`
	TargetExit   map[string]timeline.Date `json:"target_exit"`
	PendingRcept map[string]string        `json:"pending_rcept"`
	FilledRcepts map[string]bool          `json:"filled_rcepts"`
}

func newRightsExchangeStrat() *rightsExchangeStrat {
	return &rightsExchangeStrat{}
}

func newDefaultRightsExchangeStrat() runtime.Strategy {
	return newRightsExchangeStrat()
}

func (s *rightsExchangeStrat) ensureInit() {
	s.feed.ensureInit()
	s.discs.ensureInit()
	if s.targetExit != nil {
		return
	}
	s.targetExit = make(map[string]timeline.Date)
	s.pendingRcept = make(map[string]string)
	s.filledRcepts = make(map[string]bool)
}

func (*rightsExchangeStrat) CanonicalSpec() string { return "kr_rights_exrights_v1()" }

func (*rightsExchangeStrat) Ready() bool { return true }

func (s *rightsExchangeStrat) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	s.ensureInit()
	f, availUs := ev.Value(), ev.AvailableTs()
	s.feed.onFact(f, availUs, view)
	s.discs.addFact(f, availUs, view)
	return nil
}

func (s *rightsExchangeStrat) OnWarmupFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	if err := s.OnFact(ev, view); err != nil {
		return err
	}
	if ev.Value().Kind == timeline.FactBar {
		s.feed.clearStep()
	}
	return nil
}

func (s *rightsExchangeStrat) Snapshot() ([]byte, error) {
	s.ensureInit()
	return json.Marshal(rightsExchangeSnapshot{
		Feed: s.feed, RawDiscs: s.discs.rawSnapshot(),
		TargetExit: s.targetExit, PendingRcept: s.pendingRcept, FilledRcepts: s.filledRcepts,
	})
}

func (s *rightsExchangeStrat) Restore(data []byte) error {
	var snap rightsExchangeSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	s.feed = snap.Feed
	s.discs.restoreRaw(snap.RawDiscs)
	s.targetExit = snap.TargetExit
	s.pendingRcept = snap.PendingRcept
	s.filledRcepts = snap.FilledRcepts
	s.ensureInit()
	return nil
}

func (s *rightsExchangeStrat) syncHeldAndCleanup(view runtime.PortfolioView, heldIDs []spec.InstrumentID) {
	for _, id := range heldIDs {
		if r := s.pendingRcept[id.NativeSymbol]; r != "" {
			s.filledRcepts[r] = true
		}
	}
	for sym := range s.targetExit {
		id, ok := s.feed.idForSymbol(sym, view)
		if ok && (!longPositionQty(view, id).IsZero() || hasWorkingOrder(view, id)) {
			continue
		}
		delete(s.targetExit, sym)
		delete(s.pendingRcept, sym)
	}
}

func (s *rightsExchangeStrat) buildRightsExitOrders(availUs int64, view runtime.PortfolioView, heldIDs []spec.InstrumentID) []runtime.Intent {
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(availUs))
	var intents []runtime.Intent
	for _, id := range heldIDs {
		sym := id.NativeSymbol
		exitDate, hasExit := s.targetExit[sym]
		if !hasExit || today.Before(exitDate) || hasWorkingOrder(view, id) {
			continue
		}
		qty := longPositionQty(view, id)
		if qty.IsZero() {
			continue
		}
		intents = append(intents, buildIntent(intentBuildReq{
			id: id, realm: realmForInstrument(view, id), side: spec.SideSell,
			orderType: spec.OrderMarket, tif: spec.TIFDay, qty: qty,
			reduce: true, intentID: makeIntentID("rights-exit", sym, availUs),
		}))
	}
	return intents
}

type rightsEntryReq struct {
	availUs int64
	view    runtime.PortfolioView
	disc    stratDisclosure
	remCash fixed.Int128
}

func (s *rightsExchangeStrat) eligibleRightsDoc(req rightsEntryReq) (rights.RightsOfferingDoc, bool) {
	doc, ok := req.disc.Detail.(rights.RightsOfferingDoc)
	if !ok || doc.IsWithdrawn || doc.IsPreferred || doc.Method != rights.MethodShareholderAllotment || doc.ExRightsDate.IsZero() {
		return rights.RightsOfferingDoc{}, false
	}
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(req.availUs))
	if today != doc.ExRightsDate || s.filledRcepts[doc.RceptNo] {
		return rights.RightsOfferingDoc{}, false
	}
	if _, hasTarget := s.targetExit[doc.StockCode]; hasTarget {
		return rights.RightsOfferingDoc{}, false
	}
	return doc, true
}

func (s *rightsExchangeStrat) tryRightsEntry(req rightsEntryReq) (runtime.Intent, fixed.Int128, bool) {
	doc, ok := s.eligibleRightsDoc(req)
	if !ok {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	id, hasID := s.feed.idForSymbol(doc.StockCode, req.view)
	if !hasID || id.IsZero() || !longPositionQty(req.view, id).IsZero() || hasWorkingOrder(req.view, id) {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	bar, hasBar := s.feed.LatestBars[id]
	if !hasBar || bar.Date != doc.ExRightsDate || bar.Close.IsZero() {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	qty, reserved, ok := sizeFiveSlotEntry(req.remCash, bar.Close)
	if !ok {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	s.targetExit[doc.StockCode] = krxCalendar().AddTradingDays(doc.ExRightsDate, 5)
	s.pendingRcept[doc.StockCode] = doc.RceptNo
	cid := "rights-entry:" + doc.StockCode + ":" + doc.RceptNo + ":" + strconv.FormatInt(req.availUs, 10)
	return buildIntent(intentBuildReq{
		id: id, realm: realmForInstrument(req.view, id), side: spec.SideBuy,
		orderType: spec.OrderMarket, tif: spec.TIFDay, qty: qty, intentID: cid,
	}), reserved, true
}

func heldLongInstruments(view runtime.PortfolioView) []spec.InstrumentID {
	var ids []spec.InstrumentID
	for _, r := range view.Realms() {
		for _, id := range view.HeldInstruments(r) {
			if longPositionQty(view, id).Sign() > 0 {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func (s *rightsExchangeStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	s.ensureInit()
	defer s.feed.clearStep()
	heldIDs := heldLongInstruments(view)
	s.syncHeldAndCleanup(view, heldIDs)
	intents := s.buildRightsExitOrders(availUs, view, heldIDs)
	remCash := view.Cash(view.DefaultRealm(), spec.AssetKRW)
	for _, disc := range s.discs.activeList() {
		ord, reserved, ok := s.tryRightsEntry(rightsEntryReq{
			availUs: availUs, view: view, disc: disc, remCash: remCash,
		})
		if !ok {
			continue
		}
		remCash, _ = remCash.Sub(reserved)
		intents = append(intents, ord)
	}
	return intents, nil
}
