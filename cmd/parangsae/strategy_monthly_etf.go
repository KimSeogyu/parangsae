package main

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const monthlyETFHistorySessions = 300

var (
	errETFUniverseMismatch = errors.New("stream symbols differ from the pinned ETF universe")
	errETFHistoryInvalid   = errors.New("ETF price history is unusable")
)

type monthlyETFPlan struct {
	DecidedOn    timeline.Date    `json:"decided_on"`
	TargetShares map[string]int64 `json:"target_shares"`
}

type monthlyETFStrat struct {
	name       string
	rule       monthlyETFRule
	universe   pinnedETFUniverse
	feed       stratFeedState
	seen       map[string]bool
	ids        map[string]spec.InstrumentID
	hist       totalReturnHistory
	plan       monthlyETFPlan
	closedStep bool
}

type monthlyETFSnapshot struct {
	Feed       stratFeedState               `json:"feed"`
	Seen       map[string]bool              `json:"seen"`
	IDs        map[string]spec.InstrumentID `json:"ids"`
	Hist       totalReturnHistory           `json:"hist"`
	Plan       monthlyETFPlan               `json:"plan"`
	ClosedStep bool                         `json:"closed_step"`
}

func newMonthlyETFStrat(name string, rule monthlyETFRule, universe pinnedETFUniverse) *monthlyETFStrat {
	return &monthlyETFStrat{
		name:     name,
		rule:     rule,
		universe: universe,
		seen:     make(map[string]bool),
		ids:      make(map[string]spec.InstrumentID),
		hist:     totalReturnHistory{Series: make(map[string][]datedClose)},
	}
}

func (s *monthlyETFStrat) ensureInit() {
	s.feed.ensureInit()
	if s.seen == nil {
		s.seen = make(map[string]bool)
	}
	if s.ids == nil {
		s.ids = make(map[string]spec.InstrumentID)
	}
	if s.hist.Series == nil {
		s.hist.Series = make(map[string][]datedClose)
	}
}

func (s *monthlyETFStrat) CanonicalSpec() string {
	return fmt.Sprintf("%s(universe=%s)", s.name, s.universe.name)
}

func (*monthlyETFStrat) Ready() bool { return true }

func lastCompletedMonth(session timeline.Date) int {
	month := monthIndex(session)
	if monthIndex(krxCalendar().AddTradingDays(session, 1)) == month {
		return month - 1
	}
	return month
}

func (s *monthlyETFStrat) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	s.ensureInit()
	f, availUs := ev.Value(), ev.AvailableTs()
	s.feed.onFact(f, availUs, view)
	switch f.Kind {
	case timeline.FactBar:
		return s.ingestBarFact(f, availUs, view)
	case timeline.FactCorpAction:
		return s.ingestCorpActionFact(f, view)
	default:
		return nil
	}
}

func (s *monthlyETFStrat) OnWarmupFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	if err := s.OnFact(ev, view); err != nil {
		return err
	}
	if ev.Value().Kind == timeline.FactBar {
		s.feed.clearStep()
		s.closedStep = false
	}
	return nil
}

func (s *monthlyETFStrat) Snapshot() ([]byte, error) {
	s.ensureInit()
	return json.Marshal(monthlyETFSnapshot{
		Feed: s.feed, Seen: s.seen, IDs: s.ids,
		Hist: s.hist, Plan: s.plan, ClosedStep: s.closedStep,
	})
}

func (s *monthlyETFStrat) Restore(data []byte) error {
	var snap monthlyETFSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	s.feed = snap.Feed
	s.seen = snap.Seen
	s.ids = snap.IDs
	s.hist = snap.Hist
	s.plan = snap.Plan
	s.closedStep = snap.ClosedStep
	s.ensureInit()
	return nil
}

func (s *monthlyETFStrat) ingestBarFact(f timeline.Fact, availUs int64, view runtime.PortfolioView) error {
	id, ok := view.InstrumentByKey(f.InstrumentKey)
	if !ok || id.IsZero() {
		return nil
	}
	if err := s.universe.requireMember(id); err != nil {
		return err
	}
	s.seen[id.NativeSymbol] = true
	s.ids[id.NativeSymbol] = id
	if sb, has := s.feed.LatestBars[id]; has && isVerifiedTradedBar(sb) {
		s.hist.add(id.NativeSymbol, sb.Date, sb.Close)
	}
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(availUs))
	if sb, has := s.feed.LatestBars[id]; has && sb.Date == today {
		s.closedStep = true
	}
	return nil
}

func (s *monthlyETFStrat) ingestCorpActionFact(f timeline.Fact, view runtime.PortfolioView) error {
	act, okAct := f.CorpActionData()
	id, okID := view.InstrumentByKey(f.InstrumentKey)
	if !okAct || !okID || id.IsZero() {
		return nil
	}
	if err := s.universe.requireMember(id); err != nil {
		return err
	}
	switch act.Kind {
	case timeline.CorpActionCashDividend:
		return s.hist.applyDistribution(id.NativeSymbol, act.CashPerShare)
	case timeline.CorpActionSplit:
		return s.applySplit(id.NativeSymbol, act)
	case timeline.CorpActionDelist:
		delete(s.hist.Series, id.NativeSymbol)
		return nil
	default:
		return fmt.Errorf("%w: %s has unsupported corporate action kind %d", errETFHistoryInvalid, id.NativeSymbol, act.Kind)
	}
}

func (s *monthlyETFStrat) applySplit(sym string, act timeline.CorpActionPayload) error {
	if act.Num <= 0 || act.Den <= 0 {
		return fmt.Errorf("%w: %s split %d/%d", errETFHistoryInvalid, sym, act.Num, act.Den)
	}
	if target := s.plan.TargetShares[sym]; target > 0 {
		scaled, err := fixed.Int128FromRaw(target).MulDivFloor(fixed.Int128FromRaw(act.Num), fixed.Int128FromRaw(act.Den))
		if err != nil {
			return err
		}
		v, err := scaled.RawToInt64()
		if err != nil {
			return err
		}
		s.plan.TargetShares[sym] = v
	}
	return s.hist.rescale(sym, act.Den, act.Num)
}

func (s *monthlyETFStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	s.ensureInit()
	closed := s.closedStep
	s.closedStep = false
	defer s.feed.clearStep()
	if !closed {
		return nil, nil
	}
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(availUs))
	month := lastCompletedMonth(today)
	if s.plan.DecidedOn.IsZero() || month > lastCompletedMonth(s.plan.DecidedOn) {
		plan, err := s.newPlan(today, view, month)
		if err != nil {
			return nil, err
		}
		s.plan = plan
	}
	return s.outstandingOrders(availUs, today, view), nil
}

func (s *monthlyETFStrat) newPlan(today timeline.Date, view runtime.PortfolioView, month int) (monthlyETFPlan, error) {
	if err := s.universe.requireSeen(s.seen, month); err != nil {
		return monthlyETFPlan{}, err
	}
	s.hist.dropBefore(krxCalendar().AddTradingDays(today, -(monthlyETFHistorySessions - 1)))
	weights, err := s.rule.weightsBps(s.hist, s.universe, month)
	if err != nil {
		return monthlyETFPlan{}, err
	}
	plan := monthlyETFPlan{DecidedOn: today}
	if len(weights) == 0 {
		return plan, nil
	}
	equity, err := view.Equity(view.DefaultRealm(), spec.AssetKRW)
	if err != nil {
		return monthlyETFPlan{}, err
	}
	plan.TargetShares, err = s.sizeTargets(equity, weights)
	return plan, err
}

func (s *monthlyETFStrat) sizeTargets(equity fixed.Int128, weights map[string]int64) (map[string]int64, error) {
	shares := make(map[string]int64, len(s.universe.assets)+1)
	resNum := fixed.Int128FromRaw(fixed.BpsDenom + rebalanceReserveBps)
	resDen := fixed.Int128FromRaw(fixed.BpsDenom)
	for _, symbol := range s.universe.symbols() {
		shares[symbol] = 0
		px, ok := s.hist.lastClose(symbol)
		if !ok || weights[symbol] == 0 {
			continue
		}
		value, err := equity.MulDivFloor(fixed.Int128FromRaw(weights[symbol]), resDen)
		if err != nil {
			return nil, err
		}
		unitCost, err := px.MulDivCeil(resNum, resDen)
		if err != nil {
			return nil, err
		}
		q, err := value.MulDivFloor(fixed.Int128FromRaw(1), unitCost)
		if err != nil {
			return nil, err
		}
		v, err := q.RawToInt64()
		if err != nil {
			return nil, err
		}
		shares[symbol] = v
	}
	return shares, nil
}

func (s *monthlyETFStrat) outstandingOrders(availUs int64, today timeline.Date, view runtime.PortfolioView) []runtime.Intent {
	if len(s.plan.TargetShares) == 0 {
		return nil
	}
	symbols := s.universe.symbols()
	for _, symbol := range symbols {
		if id, ok := s.ids[symbol]; ok && hasWorkingOrder(view, id) {
			return nil
		}
	}
	batch := rebalanceBatch{remCash: view.Cash(view.DefaultRealm(), spec.AssetKRW)}
	for _, symbol := range symbols {
		id, hasID := s.ids[symbol]
		bar, ok := s.feed.LatestBars[id]
		if !hasID || !ok || bar.Date != today || !isVerifiedTradedBar(bar) {
			continue
		}
		curShares, _ := longPositionQty(view, id).WholeInt64()
		batch.add(buildRebalanceDelta(rebalanceOrderCtx{
			view: view, availUs: availUs, cfg: rebalanceConfig{tif: spec.TIFMOC},
			sym: symbol, id: id, realm: realmForInstrument(view, id),
			bar: bar, remCash: batch.remCash,
		}, s.plan.TargetShares[symbol], curShares))
	}
	return batch.intents
}
