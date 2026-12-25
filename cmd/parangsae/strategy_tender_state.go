package main

import (
	"encoding/json"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type tenderExchangeStrat struct {
	minDiscountBps int64
	feed           stratFeedState
	discs          stratDisclosureIndex
	targetExit     map[string]timeline.Date
	entryEndDate   map[string]timeline.Date
	pendingRcept   map[string]string
	entryRoot      map[string]string
	entryAvail     map[string]int64
	cancelledAvail map[string]int64
	entered        map[string]bool
	filledRcepts   map[string]bool
}

type tenderExchangeSnapshot struct {
	Feed           stratFeedState           `json:"feed"`
	RawDiscs       []stratDisclosureRaw     `json:"raw_discs"`
	TargetExit     map[string]timeline.Date `json:"target_exit"`
	EntryEndDate   map[string]timeline.Date `json:"entry_end_date"`
	PendingRcept   map[string]string        `json:"pending_rcept"`
	EntryRoot      map[string]string        `json:"entry_root"`
	EntryAvail     map[string]int64         `json:"entry_avail"`
	CancelledAvail map[string]int64         `json:"cancelled_avail"`
	Entered        map[string]bool          `json:"entered"`
	FilledRcepts   map[string]bool          `json:"filled_rcepts"`
}

type activeOfferInfo struct {
	doc     tender.OfferDoc
	availUs int64
	rceptNo string
}

func newTenderExchangeStrat(minDiscountBps int64) *tenderExchangeStrat {
	return &tenderExchangeStrat{minDiscountBps: minDiscountBps}
}

func newDefaultTenderExchangeStrat() runtime.Strategy {
	return newTenderExchangeStrat(100)
}

func (s *tenderExchangeStrat) ensureInit() {
	s.feed.ensureInit()
	s.discs.ensureInit()
	if s.targetExit != nil {
		return
	}
	s.targetExit = make(map[string]timeline.Date)
	s.entryEndDate = make(map[string]timeline.Date)
	s.pendingRcept = make(map[string]string)
	s.entryRoot = make(map[string]string)
	s.entryAvail = make(map[string]int64)
	s.cancelledAvail = make(map[string]int64)
	s.entered = make(map[string]bool)
	s.filledRcepts = make(map[string]bool)
}

func (s *tenderExchangeStrat) CanonicalSpec() string {
	return fmt.Sprintf("kr_tender_exchange_v1(min_discount_bps=%d)", s.minDiscountBps)
}

func (*tenderExchangeStrat) Ready() bool { return true }

func (s *tenderExchangeStrat) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	s.ensureInit()
	f, availUs := ev.Value(), ev.AvailableTs()
	s.feed.onFact(f, availUs, view)
	s.discs.addFact(f, availUs, view)
	return nil
}

func (s *tenderExchangeStrat) OnWarmupFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	if err := s.OnFact(ev, view); err != nil {
		return err
	}
	if ev.Value().Kind == timeline.FactBar {
		s.feed.clearStep()
	}
	return nil
}

func (s *tenderExchangeStrat) Snapshot() ([]byte, error) {
	s.ensureInit()
	return json.Marshal(tenderExchangeSnapshot{
		Feed: s.feed, RawDiscs: s.discs.rawSnapshot(),
		TargetExit: s.targetExit, EntryEndDate: s.entryEndDate,
		PendingRcept: s.pendingRcept, EntryRoot: s.entryRoot,
		EntryAvail: s.entryAvail, CancelledAvail: s.cancelledAvail,
		Entered: s.entered, FilledRcepts: s.filledRcepts,
	})
}

func (s *tenderExchangeStrat) Restore(data []byte) error {
	var snap tenderExchangeSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	s.feed = snap.Feed
	s.discs.restoreRaw(snap.RawDiscs)
	s.targetExit = snap.TargetExit
	s.entryEndDate = snap.EntryEndDate
	s.pendingRcept = snap.PendingRcept
	s.entryRoot = snap.EntryRoot
	s.entryAvail = snap.EntryAvail
	s.cancelledAvail = snap.CancelledAvail
	s.entered = snap.Entered
	s.filledRcepts = snap.FilledRcepts
	s.ensureInit()
	return nil
}

func (s *tenderExchangeStrat) markSymbolActiveOffersFilled(sym string, active []stratDisclosure) {
	if sym == "" {
		return
	}
	if r := s.pendingRcept[sym]; r != "" {
		s.filledRcepts[r] = true
		if root := disclosureLineageRoot(r, s.discs.parent); root != "" {
			s.filledRcepts[root] = true
		}
	}
	entryRoot := s.entryRoot[sym]
	for _, disc := range active {
		doc, ok := disc.Detail.(tender.OfferDoc)
		if !ok || doc.StockCode != sym || doc.RceptNo == "" {
			continue
		}
		docRoot := disclosureLineageRoot(doc.RceptNo, s.discs.parent)
		if entryRoot == "" || docRoot == entryRoot {
			s.filledRcepts[doc.RceptNo] = true
			s.filledRcepts[docRoot] = true
		}
	}
}

func (s *tenderExchangeStrat) syncHeldAndCleanup(view runtime.PortfolioView, active []stratDisclosure, heldIDs []spec.InstrumentID) {
	for _, id := range heldIDs {
		s.entered[id.NativeSymbol] = true
		s.markSymbolActiveOffersFilled(id.NativeSymbol, active)
	}
	for sym := range s.entered {
		s.markSymbolActiveOffersFilled(sym, active)
	}
	for sym := range s.targetExit {
		id, ok := s.feed.idForSymbol(sym, view)
		if ok && (!longPositionQty(view, id).IsZero() || hasWorkingOrder(view, id)) {
			continue
		}
		delete(s.targetExit, sym)
		delete(s.entryEndDate, sym)
		delete(s.pendingRcept, sym)
		delete(s.entryRoot, sym)
		delete(s.entryAvail, sym)
		delete(s.entered, sym)
	}
}

func (s *tenderExchangeStrat) markCancelledOffers(resDoc tender.ResultDoc, disc stratDisclosure, discRoot string, active []stratDisclosure) {
	for _, ad := range active {
		od, isOffer := ad.Detail.(tender.OfferDoc)
		if !isOffer || od.StockCode != resDoc.StockCode || ad.AvailUs > disc.AvailUs || od.RceptNo == "" {
			continue
		}
		odRoot := disclosureLineageRoot(od.RceptNo, s.discs.parent)
		if disc.Supersedes == "" || odRoot == discRoot {
			s.filledRcepts[od.RceptNo] = true
			s.filledRcepts[odRoot] = true
		}
	}
}

func (s *tenderExchangeStrat) cancelMatchesEntry(sym string, disc stratDisclosure, discRoot string) bool {
	entryAv := s.entryAvail[sym]
	entryRoot := s.entryRoot[sym]
	if disc.Supersedes != "" && entryRoot != "" {
		return discRoot == entryRoot
	}
	return (disc.Supersedes != "" && disc.Supersedes == s.pendingRcept[sym]) ||
		entryAv == 0 ||
		disc.AvailUs >= entryAv
}

func (s *tenderExchangeStrat) processTenderCancellations(availUs int64, view runtime.PortfolioView, active []stratDisclosure) map[string]bool {
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(availUs))
	var cancelledHeld map[string]bool
	for _, disc := range active {
		resDoc, ok := disc.Detail.(tender.ResultDoc)
		if !ok || !resDoc.WasCancelled || resDoc.StockCode == "" {
			continue
		}
		if prev := s.cancelledAvail[resDoc.StockCode]; disc.AvailUs > prev {
			s.cancelledAvail[resDoc.StockCode] = disc.AvailUs
		}
		discRoot := disclosureLineageRoot(disc.RceptNo, s.discs.parent)
		s.markCancelledOffers(resDoc, disc, discRoot, active)
		id, hasID := s.feed.idForSymbol(resDoc.StockCode, view)
		if !hasID || longPositionQty(view, id).IsZero() || !s.cancelMatchesEntry(resDoc.StockCode, disc, discRoot) {
			continue
		}
		if cancelledHeld == nil {
			cancelledHeld = make(map[string]bool)
		}
		cancelledHeld[resDoc.StockCode] = true
		s.targetExit[resDoc.StockCode] = today
		s.markSymbolActiveOffersFilled(resDoc.StockCode, active)
	}
	return cancelledHeld
}
