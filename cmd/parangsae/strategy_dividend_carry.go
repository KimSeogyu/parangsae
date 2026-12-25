package main

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/KimSeogyu/parangsae/internal/event/governance"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type dividendCarryStrat struct {
	minYieldBps   int64
	entryLeadDays int
	feed          stratFeedState
	discs         stratDisclosureIndex
	exitBySym     map[string]timeline.Date
	seenRcepts    map[string]bool
}

type dividendCarrySnapshot struct {
	Feed       stratFeedState           `json:"feed"`
	RawDiscs   []stratDisclosureRaw     `json:"raw_discs"`
	ExitBySym  map[string]timeline.Date `json:"exit_by_sym"`
	SeenRcepts map[string]bool          `json:"seen_rcepts"`
}

func newDividendCarryStrat(entryLeadDays int) *dividendCarryStrat {
	return &dividendCarryStrat{minYieldBps: 400, entryLeadDays: entryLeadDays}
}

func newDefaultDividendCarryStrat() runtime.Strategy {
	return newDividendCarryStrat(10)
}

func (s *dividendCarryStrat) ensureInit() {
	s.feed.ensureInit()
	s.discs.ensureInit()
	if s.exitBySym == nil {
		s.exitBySym = make(map[string]timeline.Date)
	}
	if s.seenRcepts == nil {
		s.seenRcepts = make(map[string]bool)
	}
}

func (s *dividendCarryStrat) CanonicalSpec() string {
	return fmt.Sprintf("kr_dividend_carry_v1(min_yield_bps=%d,lead_days=%d)", s.minYieldBps, s.entryLeadDays)
}

func (*dividendCarryStrat) Ready() bool { return true }

func (s *dividendCarryStrat) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	s.ensureInit()
	f, availUs := ev.Value(), ev.AvailableTs()
	s.feed.onFact(f, availUs, view)
	s.discs.addFact(f, availUs, view)
	return nil
}

func (s *dividendCarryStrat) OnWarmupFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	if err := s.OnFact(ev, view); err != nil {
		return err
	}
	if ev.Value().Kind == timeline.FactBar {
		s.feed.clearStep()
	}
	return nil
}

func (s *dividendCarryStrat) Snapshot() ([]byte, error) {
	s.ensureInit()
	return json.Marshal(dividendCarrySnapshot{
		Feed: s.feed, RawDiscs: s.discs.rawSnapshot(),
		ExitBySym: s.exitBySym, SeenRcepts: s.seenRcepts,
	})
}

func (s *dividendCarryStrat) Restore(data []byte) error {
	var snap dividendCarrySnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	s.feed = snap.Feed
	s.discs.restoreRaw(snap.RawDiscs)
	s.exitBySym = snap.ExitBySym
	s.seenRcepts = snap.SeenRcepts
	s.ensureInit()
	return nil
}

func meetsDividendYield(view runtime.PortfolioView, feed *stratFeedState, doc governance.Doc, minYieldBps int64) bool {
	id, ok := feed.idForSymbol(doc.StockCode, view)
	if !ok {
		return false
	}
	bar, hasBar := feed.LatestBars[id]
	if !hasBar || bar.Flags&timeline.FactFlagBarVerifiedRaw == 0 || bar.Close.Sign() <= 0 {
		return false
	}
	dpsVal, err := fixed.Int128FromInt(doc.DPS)
	if err != nil {
		return false
	}
	yield128, err := dpsVal.MulDivFloor(fixed.Int128FromRaw(fixed.BpsDenom), bar.Close)
	if err != nil {
		return false
	}
	yieldBps, err := yield128.RawToInt64()
	return err == nil && yieldBps >= minYieldBps
}

type dividendEntryReq struct {
	availUs int64
	view    runtime.PortfolioView
	disc    stratDisclosure
	remCash fixed.Int128
	ordered map[string]bool
}

func (s *dividendCarryStrat) tryDividendEntry(req dividendEntryReq) (runtime.Intent, fixed.Int128, bool) {
	doc, ok := req.disc.Detail.(governance.Doc)
	if !ok || doc.Kind != governance.EventDividend || doc.StockCode == "" || doc.RecordDate.IsZero() || doc.DPS <= 0 {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	root := disclosureLineageRoot(doc.RceptNo, s.discs.parent)
	if s.seenRcepts[doc.RceptNo] || s.seenRcepts[root] {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	cal := krxCalendar()
	lastCum := cal.AddTradingDays(cal.ExRightsDate(doc.RecordDate), -1)
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(req.availUs))
	if !today.Before(lastCum) || today.Before(cal.AddTradingDays(lastCum, -s.entryLeadDays)) || req.ordered[doc.StockCode] || !meetsDividendYield(req.view, &s.feed, doc, s.minYieldBps) {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	cid := "div-buy:" + doc.StockCode + ":" + doc.RceptNo + ":" + strconv.FormatInt(req.availUs, 10)
	ord, reserved, ok := tryFiveSlotBuyOrder(fiveSlotBuyReq{
		view: req.view, feed: &s.feed, availUs: req.availUs,
		sym: doc.StockCode, remCash: req.remCash, cid: cid,
	})
	if !ok {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	req.ordered[doc.StockCode] = true
	s.seenRcepts[doc.RceptNo] = true
	s.seenRcepts[root] = true
	s.exitBySym[doc.StockCode] = lastCum
	return ord, reserved, true
}

func (s *dividendCarryStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	s.ensureInit()
	defer s.feed.clearStep()
	cleanupInactiveExitDates(view, &s.feed, s.exitBySym, nil)
	activeDiscs := s.discs.activeList()
	syncLineageSeen(activeDiscs, s.discs.parent, s.seenRcepts)
	intents := buildScheduledExitOrders(scheduledExitReq{
		view: view, feed: &s.feed, availUs: availUs,
		exitBySym: s.exitBySym, prefix: "div-exit", due: dueAfterSessionClose,
	})
	remCash := view.Cash(view.DefaultRealm(), spec.AssetKRW)
	ordered := make(map[string]bool)
	for _, disc := range activeDiscs {
		ord, reserved, ok := s.tryDividendEntry(dividendEntryReq{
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
