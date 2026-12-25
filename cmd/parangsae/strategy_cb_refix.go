package main

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/event/mezzanine"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type cbRefixStrat struct {
	holdDays  int
	feed      stratFeedState
	discs     stratDisclosureIndex
	exitBySym map[string]timeline.Date
	filings   firstSightFilings
}

type cbRefixSnapshot struct {
	Feed      stratFeedState           `json:"feed"`
	RawDiscs  []stratDisclosureRaw     `json:"raw_discs"`
	ExitBySym map[string]timeline.Date `json:"exit_by_sym"`
	Filings   firstSightFilings        `json:"filings"`
}

func newCBRefixStrat(holdDays int) *cbRefixStrat {
	return &cbRefixStrat{holdDays: holdDays}
}

func newDefaultCBRefixStrat() runtime.Strategy {
	return newCBRefixStrat(20)
}

func (s *cbRefixStrat) ensureInit() {
	s.feed.ensureInit()
	s.discs.ensureInit()
	if s.exitBySym == nil {
		s.exitBySym = make(map[string]timeline.Date)
	}
}

func (s *cbRefixStrat) CanonicalSpec() string {
	return fmt.Sprintf("kr_cb_refix_v1(hold=%d)", s.holdDays)
}

func (*cbRefixStrat) Ready() bool { return true }

func (s *cbRefixStrat) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	s.ensureInit()
	f, availUs := ev.Value(), ev.AvailableTs()
	s.feed.onFact(f, availUs, view)
	s.discs.addFact(f, availUs, view)
	return nil
}

func (s *cbRefixStrat) OnWarmupFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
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

func (s *cbRefixStrat) Snapshot() ([]byte, error) {
	s.ensureInit()
	return json.Marshal(cbRefixSnapshot{
		Feed: s.feed, RawDiscs: s.discs.rawSnapshot(),
		ExitBySym: s.exitBySym, Filings: s.filings,
	})
}

func (s *cbRefixStrat) Restore(data []byte) error {
	var snap cbRefixSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	s.feed = snap.Feed
	s.discs.restoreRaw(snap.RawDiscs)
	s.exitBySym = snap.ExitBySym
	s.filings = snap.Filings
	s.ensureInit()
	return nil
}

func validCBRefixDoc(doc mezzanine.Doc, ordered map[string]bool) bool {
	if doc.StockCode == "" || doc.Kind != mezzanine.EventRefix || ordered[doc.StockCode] {
		return false
	}
	if doc.IsUpwardRefix || doc.ConversionPrice <= 0 || doc.PrevPrice <= 0 || doc.ConversionPrice >= doc.PrevPrice {
		return false
	}
	bps := doc.FloorRefixBps.Int64()
	return bps != 0 && bps <= 7500
}

func (s *cbRefixStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	s.ensureInit()
	defer s.feed.clearStep()
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(availUs))
	cleanupInactiveExitDates(view, &s.feed, s.exitBySym, nil)
	fresh := s.filings.take(&s.discs)
	intents := buildScheduledExitOrders(scheduledExitReq{
		view: view, feed: &s.feed, availUs: availUs,
		exitBySym: s.exitBySym, prefix: "cb-exit", due: dueFromSessionStart,
	})
	remCash := view.Cash(view.DefaultRealm(), spec.AssetKRW)
	ordered := make(map[string]bool)
	for _, disc := range fresh {
		doc, ok := disc.Detail.(mezzanine.Doc)
		if !ok || !validCBRefixDoc(doc, ordered) {
			continue
		}
		cid := "cb-buy:" + doc.StockCode + ":" + doc.RceptNo + ":" + strconv.FormatInt(availUs, 10)
		ord, reserved, ok := tryFiveSlotBuyOrder(fiveSlotBuyReq{
			view: view, feed: &s.feed, availUs: availUs,
			sym: doc.StockCode, remCash: remCash, cid: cid,
		})
		if !ok {
			continue
		}
		remCash, _ = remCash.Sub(reserved)
		ordered[doc.StockCode] = true
		s.exitBySym[doc.StockCode] = krxCalendar().AddTradingDays(today, s.holdDays)
		intents = append(intents, ord)
	}
	return intents, nil
}

type nxtPostDisclosureStrat struct {
	maxGapBps int64
	holdDays  int
	feed      stratFeedState
	discs     stratDisclosureIndex
	filings   firstSightFilings
	exitBySym map[string]timeline.Date
}

type nxtPostDisclosureSnapshot struct {
	Feed      stratFeedState           `json:"feed"`
	RawDiscs  []stratDisclosureRaw     `json:"raw_discs"`
	Filings   firstSightFilings        `json:"filings"`
	ExitBySym map[string]timeline.Date `json:"exit_by_sym"`
}

func newNXTPostDisclosureStrat(maxGapBps int64, holdDays int) *nxtPostDisclosureStrat {
	return &nxtPostDisclosureStrat{maxGapBps: maxGapBps, holdDays: holdDays}
}

func newDefaultNXTPostDisclosureStrat() runtime.Strategy {
	return newNXTPostDisclosureStrat(600, 5)
}

func (s *nxtPostDisclosureStrat) ensureInit() {
	s.feed.ensureInit()
	s.discs.ensureInit()
	if s.exitBySym == nil {
		s.exitBySym = make(map[string]timeline.Date)
	}
}

func (s *nxtPostDisclosureStrat) CanonicalSpec() string {
	return fmt.Sprintf("kr_nxt_post_disclosure_v1(max_gap_bps=%d,hold=%d)", s.maxGapBps, s.holdDays)
}

func (*nxtPostDisclosureStrat) Ready() bool { return true }

func (s *nxtPostDisclosureStrat) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	s.ensureInit()
	f, availUs := ev.Value(), ev.AvailableTs()
	s.feed.onFact(f, availUs, view)
	s.discs.addFact(f, availUs, view)
	return nil
}

func (s *nxtPostDisclosureStrat) OnWarmupFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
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

func (s *nxtPostDisclosureStrat) Snapshot() ([]byte, error) {
	s.ensureInit()
	return json.Marshal(nxtPostDisclosureSnapshot{
		Feed: s.feed, RawDiscs: s.discs.rawSnapshot(),
		Filings: s.filings, ExitBySym: s.exitBySym,
	})
}

func (s *nxtPostDisclosureStrat) Restore(data []byte) error {
	var snap nxtPostDisclosureSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	s.feed = snap.Feed
	s.discs.restoreRaw(snap.RawDiscs)
	s.filings = snap.Filings
	s.exitBySym = snap.ExitBySym
	s.ensureInit()
	return nil
}

func isTradableNXTBar(bar stratBar, maxGapBps int64) bool {
	if bar.Flags&timeline.FactFlagBarVerifiedRaw == 0 || bar.Flags&timeline.FactFlagBarVITriggered != 0 || bar.Close.Sign() <= 0 || bar.PrevClose.Sign() <= 0 {
		return false
	}
	if bar.Flags&(timeline.FactFlagBarSessionNXTPre|timeline.FactFlagBarSessionNXTAfter) == 0 {
		return false
	}
	gap, okGap := clampedReturnBps(bar.Close, bar.PrevClose)
	return okGap && gap < maxGapBps
}

type nxtEntryReq struct {
	availUs int64
	view    runtime.PortfolioView
	disc    stratDisclosure
	remCash fixed.Int128
	ordered map[string]bool
}

func (s *nxtPostDisclosureStrat) tryNXTEntry(req nxtEntryReq) (runtime.Intent, fixed.Int128, bool) {
	doc, ok := req.disc.Detail.(buyback.Doc)
	if !ok || doc.StockCode == "" || doc.Action != buyback.ActionAcquire {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	id, hasID := s.feed.idForSymbol(doc.StockCode, req.view)
	if !hasID || id.IsZero() {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	bar, hasBar := s.feed.LatestBars[id]
	if !hasBar || !isTradableNXTBar(bar, s.maxGapBps) {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	if req.ordered[doc.StockCode] || !longPositionQty(req.view, id).IsZero() || hasWorkingOrder(req.view, id) {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	qty, reserved, ok := sizeFiveSlotEntry(req.remCash, bar.Close)
	if !ok {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	req.ordered[doc.StockCode] = true
	hold := s.holdDays
	if hold <= 0 {
		hold = 5
	}
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(req.availUs))
	s.exitBySym[doc.StockCode] = krxCalendar().AddTradingDays(today, hold)
	cid := "nxt-buy:" + doc.StockCode + ":" + doc.RceptNo + ":" + strconv.FormatInt(req.availUs, 10)
	return buildIntent(intentBuildReq{
		id: id, realm: realmForInstrument(req.view, id), side: spec.SideBuy,
		orderType: spec.OrderLimit, tif: spec.TIFDay, qty: qty,
		limitPx: bar.Close, intentID: cid,
	}), reserved, true
}

func (s *nxtPostDisclosureStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	s.ensureInit()
	defer s.feed.clearStep()
	fresh := s.filings.take(&s.discs)
	cleanupInactiveExitDates(view, &s.feed, s.exitBySym, nil)
	intents := buildScheduledExitOrders(scheduledExitReq{
		view: view, feed: &s.feed, availUs: availUs,
		exitBySym: s.exitBySym, prefix: "nxt-exit", due: dueFromSessionStart,
	})
	remCash := view.Cash(view.DefaultRealm(), spec.AssetKRW)
	ordered := make(map[string]bool)
	for _, disc := range fresh {
		ord, reserved, ok := s.tryNXTEntry(nxtEntryReq{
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
