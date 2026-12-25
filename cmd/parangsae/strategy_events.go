package main

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func cleanupInactiveExitDates(view runtime.PortfolioView, feed *stratFeedState, exitBySym map[string]timeline.Date, entryTime map[string]int64) {
	for sym := range exitBySym {
		id, ok := feed.idForSymbol(sym, view)
		if ok && !longPositionQty(view, id).IsZero() {
			continue
		}
		if ok && hasWorkingOrder(view, id) {
			continue
		}
		delete(exitBySym, sym)
		if entryTime != nil {
			delete(entryTime, sym)
		}
	}
}

type exitDue func(availUs int64, exitDate timeline.Date) bool

func dueFromSessionStart(availUs int64, exitDate timeline.Date) bool {
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(availUs))
	return !today.Before(exitDate)
}

func dueAfterSessionClose(availUs int64, lastCum timeline.Date) bool {
	return availUs >= int64(lastCum.KSTMarketCloseMicros())
}

type scheduledExitReq struct {
	view      runtime.PortfolioView
	feed      *stratFeedState
	availUs   int64
	exitBySym map[string]timeline.Date
	prefix    string
	due       exitDue
}

func buildScheduledExitOrders(req scheduledExitReq) []runtime.Intent {
	var intents []runtime.Intent
	for _, r := range req.view.Realms() {
		for _, id := range req.view.HeldInstruments(r) {
			ex, ok := req.exitBySym[id.NativeSymbol]
			if !ok || !req.due(req.availUs, ex) || hasWorkingOrder(req.view, id) {
				continue
			}
			qty := longPositionQty(req.view, id)
			bar, hasBar := req.feed.LatestBars[id]
			if qty.IsZero() || !hasBar || bar.Flags&timeline.FactFlagBarVerifiedRaw == 0 {
				continue
			}
			intents = append(intents, buildIntent(intentBuildReq{
				id: id, realm: r, side: spec.SideSell,
				orderType: spec.OrderMarket, tif: spec.TIFDay, qty: qty,
				reduce: true, intentID: makeIntentID(req.prefix, id.NativeSymbol, req.availUs),
			}))
		}
	}
	return intents
}

type fiveSlotBuyReq struct {
	view    runtime.PortfolioView
	feed    *stratFeedState
	availUs int64
	sym     string
	remCash fixed.Int128
	cid     string
}

func tryFiveSlotBuyOrder(req fiveSlotBuyReq) (runtime.Intent, fixed.Int128, bool) {
	id, ok := req.feed.idForSymbol(req.sym, req.view)
	if !ok || id.IsZero() || !longPositionQty(req.view, id).IsZero() || hasWorkingOrder(req.view, id) {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	bar, hasBar := req.feed.LatestBars[id]
	if !hasBar || bar.Flags&timeline.FactFlagBarVerifiedRaw == 0 || bar.Close.Sign() <= 0 {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	qty, reserved, ok := sizeFiveSlotEntry(req.remCash, bar.Close)
	if !ok {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	return buildIntent(intentBuildReq{
		id: id, realm: realmForInstrument(req.view, id), side: spec.SideBuy,
		orderType: spec.OrderMarket, tif: spec.TIFDay, qty: qty, intentID: req.cid,
	}), reserved, true
}

type buybackCliffStrat struct {
	holdDays  int
	feed      stratFeedState
	discs     stratDisclosureIndex
	exitBySym map[string]timeline.Date
	entryTime map[string]int64
	filings   firstSightFilings
}

type buybackCliffSnapshot struct {
	Feed      stratFeedState           `json:"feed"`
	RawDiscs  []stratDisclosureRaw     `json:"raw_discs"`
	ExitBySym map[string]timeline.Date `json:"exit_by_sym"`
	EntryTime map[string]int64         `json:"entry_time"`
	Filings   firstSightFilings        `json:"filings"`
}

func newBuybackCliffStrat(holdDays int) *buybackCliffStrat {
	return &buybackCliffStrat{holdDays: holdDays}
}

func newDefaultBuybackCliffStrat() runtime.Strategy {
	return newBuybackCliffStrat(20)
}

func (s *buybackCliffStrat) ensureInit() {
	s.feed.ensureInit()
	s.discs.ensureInit()
	if s.exitBySym == nil {
		s.exitBySym = make(map[string]timeline.Date)
	}
	if s.entryTime == nil {
		s.entryTime = make(map[string]int64)
	}
}

func (s *buybackCliffStrat) CanonicalSpec() string {
	return fmt.Sprintf("kr_buyback_cliff_v1(hold=%d)", s.holdDays)
}

func (*buybackCliffStrat) Ready() bool { return true }

func (s *buybackCliffStrat) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	s.ensureInit()
	f, availUs := ev.Value(), ev.AvailableTs()
	s.feed.onFact(f, availUs, view)
	s.discs.addFact(f, availUs, view)
	return nil
}

func (s *buybackCliffStrat) OnWarmupFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	if err := s.OnFact(ev, view); err != nil {
		return err
	}
	switch ev.Value().Kind {
	case timeline.FactDisclosure:
		s.filings.take(&s.discs)
	case timeline.FactBar:
		s.feed.clearStep()
	}
	return nil
}

func (s *buybackCliffStrat) Snapshot() ([]byte, error) {
	s.ensureInit()
	return json.Marshal(buybackCliffSnapshot{
		Feed: s.feed, RawDiscs: s.discs.rawSnapshot(),
		ExitBySym: s.exitBySym, EntryTime: s.entryTime, Filings: s.filings,
	})
}

func (s *buybackCliffStrat) Restore(data []byte) error {
	var snap buybackCliffSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	s.feed = snap.Feed
	s.discs.restoreRaw(snap.RawDiscs)
	s.exitBySym = snap.ExitBySym
	s.entryTime = snap.EntryTime
	s.filings = snap.Filings
	s.ensureInit()
	return nil
}

func (s *buybackCliffStrat) markThirdPartyExits(availUs int64, view runtime.PortfolioView, discs []stratDisclosure) {
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(availUs))
	for _, disc := range discs {
		doc, ok := disc.Detail.(buyback.Doc)
		if !ok || doc.StockCode == "" || !doc.IsThirdPartyOrEB {
			continue
		}
		id, hasID := s.feed.idForSymbol(doc.StockCode, view)
		if !hasID || longPositionQty(view, id).IsZero() {
			continue
		}
		if entryUs := s.entryTime[doc.StockCode]; entryUs == 0 || disc.AvailUs > entryUs {
			s.exitBySym[doc.StockCode] = today
		}
	}
}

type buybackEntryReq struct {
	availUs int64
	view    runtime.PortfolioView
	disc    stratDisclosure
	remCash fixed.Int128
	ordered map[string]bool
}

func (s *buybackCliffStrat) tryBuybackEntry(req buybackEntryReq) (runtime.Intent, fixed.Int128, bool) {
	doc, ok := req.disc.Detail.(buyback.Doc)
	if !ok || doc.StockCode == "" || (doc.Action != buyback.ActionCancel && doc.Action != buyback.ActionAcquire) {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	if (doc.Shares <= 0 && doc.AmountKRW <= 0) || req.ordered[doc.StockCode] {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	cid := "bb-buy:" + doc.StockCode + ":" + doc.RceptNo + ":" + strconv.FormatInt(req.availUs, 10)
	ord, reserved, ok := tryFiveSlotBuyOrder(fiveSlotBuyReq{
		view: req.view, feed: &s.feed, availUs: req.availUs,
		sym: doc.StockCode, remCash: req.remCash, cid: cid,
	})
	if !ok {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	req.ordered[doc.StockCode] = true
	s.entryTime[doc.StockCode] = req.availUs
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(req.availUs))
	s.exitBySym[doc.StockCode] = krxCalendar().AddTradingDays(today, s.holdDays)
	return ord, reserved, true
}

func (s *buybackCliffStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	s.ensureInit()
	defer s.feed.clearStep()
	discs := s.discs.activeList()
	fresh := s.filings.take(&s.discs)
	cleanupInactiveExitDates(view, &s.feed, s.exitBySym, s.entryTime)
	s.markThirdPartyExits(availUs, view, discs)
	intents := buildScheduledExitOrders(scheduledExitReq{
		view: view, feed: &s.feed, availUs: availUs,
		exitBySym: s.exitBySym, prefix: "bb-exit", due: dueFromSessionStart,
	})
	remCash := view.Cash(view.DefaultRealm(), spec.AssetKRW)
	ordered := make(map[string]bool)
	for _, disc := range fresh {
		ord, reserved, ok := s.tryBuybackEntry(buybackEntryReq{
			availUs: availUs, view: view, disc: disc, remCash: remCash, ordered: ordered,
		})
		if !ok {
			continue
		}
		remCash, _ = remCash.Sub(reserved)
		intents = append(intents, ord)
	}
	return intents, nil
}
