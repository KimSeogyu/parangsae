package main

import (
	"encoding/json"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type flowSmartMoneyStrat struct {
	streakDays          int
	exitSellDays        int
	holdDays            int
	feed                stratFeedState
	hist                *barHistory
	exitBySym           map[string]timeline.Date
	lastEnteredFlowDate map[string]timeline.Date
}

type flowSmartMoneySnapshot struct {
	Feed                stratFeedState           `json:"feed"`
	Hist                *barHistory              `json:"hist"`
	ExitBySym           map[string]timeline.Date `json:"exit_by_sym"`
	LastEnteredFlowDate map[string]timeline.Date `json:"last_entered_flow_date"`
}

func newFlowSmartMoneyStrat(streakDays, exitSellDays, holdDays int) *flowSmartMoneyStrat {
	return &flowSmartMoneyStrat{streakDays: streakDays, exitSellDays: exitSellDays, holdDays: holdDays}
}

func newDefaultFlowSmartMoneyStrat() runtime.Strategy {
	return newFlowSmartMoneyStrat(3, 2, 10)
}

func (s *flowSmartMoneyStrat) ensureInit() {
	s.feed.ensureInit()
	if s.hist == nil {
		s.hist = newBarHistory(4)
	}
	if s.exitBySym == nil {
		s.exitBySym = make(map[string]timeline.Date)
	}
	if s.lastEnteredFlowDate == nil {
		s.lastEnteredFlowDate = make(map[string]timeline.Date)
	}
}

func (s *flowSmartMoneyStrat) CanonicalSpec() string {
	return fmt.Sprintf("kr_flow_smart_money_v1(streak=%d,exit_sell=%d,hold=%d)", s.streakDays, s.exitSellDays, s.holdDays)
}

func (*flowSmartMoneyStrat) Ready() bool { return true }

func (s *flowSmartMoneyStrat) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	s.ensureInit()
	s.feed.onFact(ev.Value(), ev.AvailableTs(), view)
	return nil
}

func (s *flowSmartMoneyStrat) OnWarmupFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	if err := s.OnFact(ev, view); err != nil {
		return err
	}
	if ev.Value().Kind == timeline.FactBar {
		s.hist.ingestStep(s.feed.StepBars, false)
		s.feed.clearStep()
	}
	return nil
}

func (s *flowSmartMoneyStrat) Snapshot() ([]byte, error) {
	s.ensureInit()
	return json.Marshal(flowSmartMoneySnapshot{
		Feed: s.feed, Hist: s.hist,
		ExitBySym: s.exitBySym, LastEnteredFlowDate: s.lastEnteredFlowDate,
	})
}

func (s *flowSmartMoneyStrat) Restore(data []byte) error {
	var snap flowSmartMoneySnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	s.feed = snap.Feed
	s.hist = snap.Hist
	s.exitBySym = snap.ExitBySym
	s.lastEnteredFlowDate = snap.LastEnteredFlowDate
	s.ensureInit()
	s.hist.ensureScratch()
	return nil
}

func (s *flowSmartMoneyStrat) flowExitIntent(availUs int64, view runtime.PortfolioView, r spec.Realm, id spec.InstrumentID) (runtime.Intent, bool) {
	if hasWorkingOrder(view, id) {
		return runtime.Intent{}, false
	}
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(availUs))
	sym := id.NativeSymbol
	ex, hasEx := s.exitBySym[sym]
	sellDate, sellStreak := matchedFlowSignStreak(&s.feed, sym, s.exitSellDays, -1)
	if sellStreak && !sellDate.After(s.lastEnteredFlowDate[sym]) {
		sellStreak = false
	}
	if (!hasEx || today.Before(ex)) && !sellStreak {
		return runtime.Intent{}, false
	}
	qty := longPositionQty(view, id)
	bar, hasBar := s.feed.LatestBars[id]
	if qty.IsZero() || !hasBar || bar.Flags&timeline.FactFlagBarVerifiedRaw == 0 {
		return runtime.Intent{}, false
	}
	return buildIntent(intentBuildReq{
		id: id, realm: r, side: spec.SideSell,
		orderType: spec.OrderMarket, tif: spec.TIFDay, qty: qty,
		reduce: true, intentID: makeIntentID("flow-exit", sym, availUs),
	}), true
}

func (s *flowSmartMoneyStrat) buildFlowExits(availUs int64, view runtime.PortfolioView) []runtime.Intent {
	var intents []runtime.Intent
	for _, r := range view.Realms() {
		for _, id := range view.HeldInstruments(r) {
			if ord, ok := s.flowExitIntent(availUs, view, r, id); ok {
				intents = append(intents, ord)
			}
		}
	}
	return intents
}

func (s *flowSmartMoneyStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	s.ensureInit()
	s.hist.ingestStep(s.feed.StepBars, false)
	defer s.feed.clearStep()
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(availUs))
	cleanupInactiveExitDates(view, &s.feed, s.exitBySym, nil)
	intents := s.buildFlowExits(availUs, view)
	remCash := view.Cash(view.DefaultRealm(), spec.AssetKRW)
	cal := krxCalendar()
	for _, sym := range s.hist.symbols() {
		id := s.hist.IDs[sym]
		if !longPositionQty(view, id).IsZero() || hasWorkingOrder(view, id) {
			continue
		}
		flowDate, okStreak := matchedFlowSignStreak(&s.feed, sym, s.streakDays, 1)
		if !okStreak || !flowDate.After(s.lastEnteredFlowDate[sym]) || flowDate.Before(cal.AddTradingDays(today, -1)) {
			continue
		}
		cid := makeIntentID("flow-buy", sym, availUs)
		ord, reserved, ok := tryFiveSlotBuyOrder(fiveSlotBuyReq{
			view: view, feed: &s.feed, availUs: availUs,
			sym: sym, remCash: remCash, cid: cid,
		})
		if !ok {
			continue
		}
		remCash, _ = remCash.Sub(reserved)
		s.lastEnteredFlowDate[sym] = flowDate
		s.exitBySym[sym] = cal.AddTradingDays(today, s.holdDays)
		intents = append(intents, ord)
	}
	return intents, nil
}

func flowRecordMatchesSign(fRec, pRec stratSeriesRecord, sign int) bool {
	if fRec.Unit != timeline.UnitKRW || pRec.Unit != timeline.UnitKRW || fRec.Date != pRec.Date {
		return false
	}
	if sign > 0 {
		return fRec.Value.Sign() > 0 && pRec.Value.Sign() > 0
	}
	return fRec.Value.Sign() < 0 && pRec.Value.Sign() < 0
}

func matchedFlowSignStreak(feed *stratFeedState, sym string, needDays int, sign int) (timeline.Date, bool) {
	if needDays <= 0 {
		return timeline.Date{}, false
	}
	fHist := feed.SeriesHistory[seriesMapKey("FLOW_FOREIGN_NET_KRW", sym)]
	pHist := feed.SeriesHistory[seriesMapKey("FLOW_PENSION_NET_KRW", sym)]
	if len(fHist) < needDays || len(pHist) < needDays {
		return timeline.Date{}, false
	}
	fTail, pTail := fHist[len(fHist)-needDays:], pHist[len(pHist)-needDays:]
	for i := 0; i < needDays; i++ {
		if !flowRecordMatchesSign(fTail[i], pTail[i], sign) {
			return timeline.Date{}, false
		}
		if i > 0 && !fTail[i].Date.After(fTail[i-1].Date) {
			return timeline.Date{}, false
		}
	}
	return fTail[needDays-1].Date, true
}
