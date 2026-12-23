package main

import (
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type liveReplaySpec struct {
	warmupSessions   int
	totalReturn      bool
	singleStepWarmup bool
}

type liveMonthlyPlanSnapshot struct {
	DecidedOn    timeline.Date    `json:"decided_on"`
	TargetShares map[string]int64 `json:"target_shares,omitempty"`
}

func liveReplaySpecOf(strat engine.Strategy) liveReplaySpec {
	if _, ok := strat.(*monthlyETFStrat); ok {
		return liveReplaySpec{warmupSessions: monthlyETFHistorySessions, totalReturn: true, singleStepWarmup: true}
	}
	return liveReplaySpec{warmupSessions: liveAdapterWarmupSessions}
}

func requirePinnedLiveUniverse(strat engine.Strategy, members []liveUniverseMember) error {
	s, ok := strat.(*monthlyETFStrat)
	if !ok {
		return nil
	}
	listed := make(map[string]bool, len(members))
	for _, m := range members {
		if err := s.universe.requireMember(m.symbol, m.market); err != nil {
			return err
		}
		listed[m.symbol] = true
	}
	for _, symbol := range s.universe.symbols() {
		if !listed[symbol] {
			return fmt.Errorf("%w: %s of %s is missing", errETFUniverseMismatch, symbol, s.universe.name)
		}
	}
	return nil
}

func totalReturnSymbolHistory(m liveUniverseMember, w liveAdapterWindow, dual []kis.DualDailyBar) (liveSymbolHistory, error) {
	bars, recs, err := ReconcileSymbolTimeline(reconcileRequest{symbol: m.symbol, market: m.market, fromDate: w.from, toDate: w.to, kisDualBars: dual})
	if err != nil {
		return liveSymbolHistory{}, err
	}
	actions := make(map[timeline.Date][]timeline.Fact, len(recs))
	for _, rec := range recs {
		fact, _, err := checkStreamRecord(rec)
		if err != nil {
			return liveSymbolHistory{}, err
		}
		actions[rec.Date] = append(actions[rec.Date], fact)
	}
	return liveSymbolHistory{bars: bars, actions: actions}, nil
}

func (s *monthlyETFStrat) restorePlan(plan monthlyETFPlan) error {
	if plan.decidedOn.IsZero() {
		return fmt.Errorf("live adapter: %s snapshot carries no monthly plan", s.name)
	}
	for symbol := range plan.targetShares {
		if !s.universe.contains(symbol) {
			return fmt.Errorf("live adapter: %s snapshot plan holds %s outside %s", s.name, symbol, s.universe.name)
		}
	}
	s.plan = plan.clone()
	return nil
}

func encodeLiveMonthlyPlan(plan monthlyETFPlan) *liveMonthlyPlanSnapshot {
	if plan.decidedOn.IsZero() {
		return nil
	}
	return &liveMonthlyPlanSnapshot{DecidedOn: plan.decidedOn, TargetShares: plan.clone().targetShares}
}

func decodeLiveMonthlyPlan(snap *liveMonthlyPlanSnapshot, decidedThrough timeline.Date) (monthlyETFPlan, error) {
	if snap == nil {
		return monthlyETFPlan{}, nil
	}
	if !instrument.IsKRXTradingDay(snap.DecidedOn) || snap.DecidedOn.After(decidedThrough) {
		return monthlyETFPlan{}, fmt.Errorf("decode ledger snapshot: monthly plan decided_on %q is not a KRX session up to %s", snap.DecidedOn.ISO(), decidedThrough.ISO())
	}
	for symbol, shares := range snap.TargetShares {
		if err := errors.Join(opendart.ValidateKRXSymbol(symbol), requireNonNegativeShares(symbol, shares)); err != nil {
			return monthlyETFPlan{}, fmt.Errorf("decode ledger snapshot: monthly plan: %w", err)
		}
	}
	return monthlyETFPlan{decidedOn: snap.DecidedOn, targetShares: snap.TargetShares}, nil
}

func requireNonNegativeShares(symbol string, shares int64) error {
	if shares < 0 {
		return fmt.Errorf("negative target %d for %s", shares, symbol)
	}
	return nil
}
