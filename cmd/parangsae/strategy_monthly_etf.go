package main

import (
	"errors"
	"fmt"
	"maps"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const monthlyETFHistorySessions = 300

var (
	errETFUniverseMismatch = errors.New("stream symbols differ from the pinned ETF universe")
	errETFHistoryInvalid   = errors.New("ETF price history is unusable")
)

type monthlyETFPlan struct {
	decidedOn    timeline.Date
	targetShares map[string]int64
}

type monthlyETFStrat struct {
	name     string
	rule     monthlyETFRule
	universe pinnedETFUniverse
	seen     map[string]bool
	hist     totalReturnHistory
	plan     monthlyETFPlan
}

type monthlyETFSpec struct {
	key      string
	name     string
	rule     monthlyETFRule
	universe pinnedETFUniverse
}

var monthlyETFSpecs = []monthlyETFSpec{
	{"etf_equal_weight", "kr_etf_equal_weight_v1", equalWeightRule{}, multiAssetETFUniverse},
	{"etf_risk_parity_v2", "kr_etf_risk_parity_v2", inverseVolRule{volSessions: 60}, multiAssetETFUniverse},
	{"etf_tsmom_12_1", "kr_etf_tsmom_12_1_v1", momentumRule{window: returnWindow{months: 12, skip: 1}, slots: 12}, multiAssetETFUniverse},
	{"etf_trend_10m", "kr_etf_trend_10m_v1", movingAverageRule{months: 10}, multiAssetETFUniverse},
	{"etf_relative_strength", "kr_etf_relative_strength_v1", momentumRule{window: returnWindow{months: 12, skip: 1}, slots: 3}, multiAssetETFUniverse},
	{"etf_sector_mom_12_1", "kr_etf_sector_mom_12_1_v1", momentumRule{window: returnWindow{months: 12, skip: 1}, slots: 3}, sectorETFUniverse},
	{"etf_sector_lowvol", "kr_etf_sector_lowvol_v1", lowVolRule{volSessions: 252, slots: 3}, sectorETFUniverse},
	{"etf_sector_reversal_1m", "kr_etf_sector_reversal_1m_v1", reversalRule{window: returnWindow{months: 1}, slots: 3}, sectorETFUniverse},
}

func monthlyETFFactory(key string) (func() engine.Strategy, error) {
	for _, spec := range monthlyETFSpecs {
		if spec.key == key {
			return func() engine.Strategy { return newMonthlyETFStrat(spec) }, nil
		}
	}
	return nil, fmt.Errorf("unknown monthly ETF strategy %q", key)
}

func newMonthlyETFStrat(spec monthlyETFSpec) *monthlyETFStrat {
	return &monthlyETFStrat{
		name:     spec.name,
		rule:     spec.rule,
		universe: spec.universe,
		seen:     make(map[string]bool),
		hist:     totalReturnHistory{series: make(map[string][]datedClose)},
	}
}

func (p monthlyETFPlan) clone() monthlyETFPlan {
	return monthlyETFPlan{decidedOn: p.decidedOn, targetShares: maps.Clone(p.targetShares)}
}

func lastCompletedMonth(session timeline.Date) int {
	month := monthIndex(session)
	if monthIndex(instrument.AddKRXTradingDays(session, 1)) == month {
		return month - 1
	}
	return month
}

func (s *monthlyETFStrat) Name() string { return s.name }

func (s *monthlyETFStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	closed, err := s.ingest(ctx)
	if err != nil || !closed {
		return nil, err
	}
	month := lastCompletedMonth(ctx.Date())
	if s.plan.decidedOn.IsZero() || month > lastCompletedMonth(s.plan.decidedOn) {
		if s.plan, err = s.newPlan(ctx, month); err != nil {
			return nil, err
		}
	}
	return s.outstandingOrders(ctx), nil
}

func (s *monthlyETFStrat) ingest(ctx *engine.CausalContext) (bool, error) {
	closed := false
	for cf := range ctx.StepFacts() {
		switch p := cf.Value().Payload.(type) {
		case pit.MarketBar:
			if err := s.ingestBar(p); err != nil {
				return false, err
			}
			closed = closed || p.Date == ctx.Date()
		case ledger.CorpAction:
			if err := s.ingestCorpAction(p); err != nil {
				return false, err
			}
		}
	}
	return closed, nil
}

func (s *monthlyETFStrat) ingestBar(bar pit.MarketBar) error {
	if err := s.universe.requireMember(bar.Symbol, resolveBarMarket(bar)); err != nil {
		return err
	}
	s.seen[bar.Symbol] = true
	if isVerifiedTradedBar(bar) {
		s.hist.add(bar.Symbol, bar.Date, bar.RawClose)
	}
	return nil
}

func (s *monthlyETFStrat) ingestCorpAction(act ledger.CorpAction) error {
	if err := s.universe.requireMember(act.Symbol, instrument.MarketKRXETF); err != nil {
		return err
	}
	switch act.Kind {
	case ledger.CorpCashDividend:
		return s.hist.applyDistribution(act.Symbol, act.CashPerShare)
	case ledger.CorpSplit:
		return s.applySplit(act)
	case ledger.CorpDelist:
		delete(s.hist.series, act.Symbol)
		return nil
	default:
		return fmt.Errorf("%w: %s has unsupported corporate action kind %d on %s", errETFHistoryInvalid, act.Symbol, act.Kind, act.Date.ISO())
	}
}

func (s *monthlyETFStrat) applySplit(act ledger.CorpAction) error {
	if act.Num <= 0 || act.Den <= 0 {
		return fmt.Errorf("%w: %s split %d/%d on %s", errETFHistoryInvalid, act.Symbol, act.Num, act.Den, act.Date.ISO())
	}
	if target := s.plan.targetShares[act.Symbol]; target > 0 {
		scaled, err := fixed.MulDivFloor(target, act.Num, act.Den)
		if err != nil {
			return err
		}
		s.plan.targetShares[act.Symbol] = scaled
	}
	return s.hist.rescale(act.Symbol, act.Den, act.Num)
}

func (s *monthlyETFStrat) newPlan(ctx *engine.CausalContext, month int) (monthlyETFPlan, error) {
	if err := s.universe.requireSeen(s.seen, month); err != nil {
		return monthlyETFPlan{}, err
	}
	s.hist.dropBefore(instrument.AddKRXTradingDays(ctx.Date(), -(monthlyETFHistorySessions - 1)))
	weights, err := s.rule.weightsBps(s.hist, s.universe, month)
	if err != nil {
		return monthlyETFPlan{}, err
	}
	plan := monthlyETFPlan{decidedOn: ctx.Date()}
	if len(weights) == 0 {
		return plan, nil
	}
	equity, err := ctx.Equity()
	if err != nil {
		return monthlyETFPlan{}, err
	}
	plan.targetShares, err = s.sizeTargets(equity, weights)
	return plan, err
}

func (s *monthlyETFStrat) sizeTargets(equity fixed.Cash, weights map[string]int64) (map[string]int64, error) {
	shares := make(map[string]int64, len(s.universe.assets)+1)
	for _, symbol := range s.universe.symbols() {
		shares[symbol] = 0
		px, ok := s.hist.lastClose(symbol)
		if !ok || weights[symbol] == 0 {
			continue
		}
		value, err := fixed.MulDivFloor(equity.Ticks(), weights[symbol], fixed.BpsDenom)
		if err != nil {
			return nil, err
		}
		unitCost, err := fixed.MulDivCeil(px.Ticks(), fixed.BpsDenom+rebalanceReserveBps, fixed.BpsDenom)
		if err != nil {
			return nil, err
		}
		shares[symbol] = value / unitCost
	}
	return shares, nil
}

func (s *monthlyETFStrat) outstandingOrders(ctx *engine.CausalContext) []execution.OrderRequest {
	if len(s.plan.targetShares) == 0 {
		return nil
	}
	symbols := s.universe.symbols()
	for _, symbol := range symbols {
		if ctx.HasPendingOrder(symbol) {
			return nil
		}
	}
	batch := rebalanceBatch{remCashTicks: ctx.Cash().Ticks()}
	for _, symbol := range symbols {
		bar, ok := ctx.LatestBar(symbol)
		if !ok || bar.Date != ctx.Date() || !isVerifiedTradedBar(bar) {
			continue
		}
		batch.add(buildRebalanceDelta(rebalanceOrderCtx{
			ctx: ctx, cfg: rebalanceConfig{tif: execution.TIFMOC}, sym: symbol, mkt: instrument.MarketKRXETF, bar: bar, remCashTicks: batch.remCashTicks,
		}, s.plan.targetShares[symbol], ctx.PositionQty(symbol).WholeInt()))
	}
	return batch.orders
}
