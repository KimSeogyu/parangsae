package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type longShortPairStrat struct {
	lookback int
	holdDays int
	locateID string
	feed     stratFeedState
	hist     *barHistory
	exitDate map[string]timeline.Date
}

type longShortPairSnapshot struct {
	Feed     stratFeedState           `json:"feed"`
	Hist     *barHistory              `json:"hist"`
	ExitDate map[string]timeline.Date `json:"exit_date"`
}

func newLongShortPairStrat(lookback, holdDays int, locateID string) *longShortPairStrat {
	return &longShortPairStrat{lookback: lookback, holdDays: holdDays, locateID: locateID}
}

func newDefaultLongShortPairStrat() runtime.Strategy {
	return newLongShortPairStrat(20, 5, "NSDS-PAIR")
}

func (s *longShortPairStrat) ensureInit() {
	s.feed.ensureInit()
	if s.hist == nil {
		s.hist = newBarHistory(s.lookback + 2)
	}
	if s.exitDate == nil {
		s.exitDate = make(map[string]timeline.Date)
	}
}

func (s *longShortPairStrat) CanonicalSpec() string {
	return fmt.Sprintf("kr_long_short_pair_v1(lookback=%d,hold=%d,locate=%s)", s.lookback, s.holdDays, s.locateID)
}

func (s *longShortPairStrat) Ready() bool {
	if s.hist == nil {
		return false
	}
	for _, seq := range s.hist.BySymbol {
		if len(seq.Closes) > s.lookback {
			return true
		}
	}
	return false
}

func (s *longShortPairStrat) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	s.ensureInit()
	s.feed.onFact(ev.Value(), ev.AvailableTs(), view)
	return nil
}

func (s *longShortPairStrat) OnWarmupFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	if err := s.OnFact(ev, view); err != nil {
		return err
	}
	if ev.Value().Kind == timeline.FactBar {
		s.hist.ingestStep(s.feed.StepBars, false)
		s.feed.clearStep()
	}
	return nil
}

func (s *longShortPairStrat) Snapshot() ([]byte, error) {
	s.ensureInit()
	return json.Marshal(longShortPairSnapshot{Feed: s.feed, Hist: s.hist, ExitDate: s.exitDate})
}

func (s *longShortPairStrat) Restore(data []byte) error {
	var snap longShortPairSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	s.feed = snap.Feed
	s.hist = snap.Hist
	s.exitDate = snap.ExitDate
	s.ensureInit()
	s.hist.ensureScratch()
	return nil
}

func (s *longShortPairStrat) buildPairExits(availUs int64, view runtime.PortfolioView) []runtime.Intent {
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(availUs))
	var intents []runtime.Intent
	for _, r := range view.Realms() {
		for _, id := range view.HeldInstruments(r) {
			exp, ok := s.exitDate[id.NativeSymbol]
			if !ok || today.Before(exp) || hasWorkingOrder(view, id) {
				continue
			}
			if lq := longPositionQty(view, id); lq.Sign() > 0 {
				intents = append(intents, buildIntent(intentBuildReq{
					id: id, realm: r, side: spec.SideSell,
					orderType: spec.OrderMarket, tif: spec.TIFDay, qty: lq,
					reduce: true, intentID: makeIntentID("lsp-exit-long", id.NativeSymbol, availUs),
				}))
			}
			if sq := shortPositionQty(view, id); sq.Sign() > 0 {
				intents = append(intents, buildIntent(intentBuildReq{
					id: id, realm: r, side: spec.SideBuy,
					orderType: spec.OrderMarket, tif: spec.TIFDay, qty: sq,
					reduce: true, intentID: makeIntentID("lsp-cover-short", id.NativeSymbol, availUs),
				}))
			}
		}
	}
	return intents
}

func (s *longShortPairStrat) pickPairSymbols() (string, string, bool) {
	type ranked struct {
		sym string
		ret int64
	}
	var cands []ranked
	for _, sym := range s.hist.symbols() {
		if ret, ok := s.hist.windowReturnBps(sym, s.lookback, 0); ok {
			cands = append(cands, ranked{sym: sym, ret: ret})
		}
	}
	if len(cands) < 2 {
		return "", "", false
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].ret != cands[j].ret {
			return cands[i].ret > cands[j].ret
		}
		return cands[i].sym < cands[j].sym
	})
	if cands[0].ret <= cands[len(cands)-1].ret {
		return "", "", false
	}
	return cands[0].sym, cands[len(cands)-1].sym, true
}

type pairLegReq struct {
	availUs int64
	view    runtime.PortfolioView
	sym     string
	remCash fixed.Int128
	isShort bool
}

func (s *longShortPairStrat) tryPairLeg(req pairLegReq) (runtime.Intent, fixed.Int128, bool) {
	id, ok := s.hist.IDs[req.sym]
	if !ok || id.IsZero() {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	bar, ok := s.feed.LatestBars[id]
	if !ok || bar.Flags&timeline.FactFlagBarVerifiedRaw == 0 || bar.Close.Sign() <= 0 {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	qty, reserved, ok := sizeFiveSlotEntry(req.remCash, bar.Close)
	if !ok {
		return runtime.Intent{}, fixed.Int128{}, false
	}
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(req.availUs))
	s.exitDate[req.sym] = krxCalendar().AddTradingDays(today, s.holdDays)
	side, prefix, locate := spec.SideBuy, "lsp-long", ""
	if req.isShort {
		side, prefix, locate = spec.SideSell, "lsp-short", s.locateID
	}
	return buildIntent(intentBuildReq{
		id: id, realm: realmForInstrument(req.view, id), side: side,
		orderType: spec.OrderMarket, tif: spec.TIFDay, qty: qty,
		locateID: locate, intentID: prefix + ":" + req.sym + ":" + strconv.FormatInt(req.availUs, 10),
	}), reserved, true
}

func hasAnyPairPosition(view runtime.PortfolioView) bool {
	for _, r := range view.Realms() {
		if len(view.HeldInstruments(r)) > 0 {
			return true
		}
	}
	return false
}

func (s *longShortPairStrat) cleanupInactiveExits(view runtime.PortfolioView) {
	for sym := range s.exitDate {
		id, ok := s.hist.IDs[sym]
		if !ok {
			continue
		}
		if longPositionQty(view, id).IsZero() && shortPositionQty(view, id).IsZero() && !hasWorkingOrder(view, id) {
			delete(s.exitDate, sym)
		}
	}
}

func (s *longShortPairStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	s.ensureInit()
	s.hist.ingestStep(s.feed.StepBars, false)
	defer s.feed.clearStep()
	s.cleanupInactiveExits(view)
	intents := s.buildPairExits(availUs, view)
	if hasAnyPairPosition(view) {
		return intents, nil
	}
	longSym, shortSym, ok := s.pickPairSymbols()
	if !ok || longSym == shortSym {
		return intents, nil
	}
	longID := s.hist.IDs[longSym]
	shortID := s.hist.IDs[shortSym]
	if hasWorkingOrder(view, longID) || hasWorkingOrder(view, shortID) {
		return intents, nil
	}
	remCash := view.Cash(view.DefaultRealm(), spec.AssetKRW)
	if ord, reserved, ok := s.tryPairLeg(pairLegReq{availUs: availUs, view: view, sym: longSym, remCash: remCash}); ok {
		remCash, _ = remCash.Sub(reserved)
		intents = append(intents, ord)
	}
	if ord, _, ok := s.tryPairLeg(pairLegReq{availUs: availUs, view: view, sym: shortSym, remCash: remCash, isShort: true}); ok {
		intents = append(intents, ord)
	}
	return intents, nil
}
