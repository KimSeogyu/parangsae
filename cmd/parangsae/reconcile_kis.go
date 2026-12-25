package main

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

type kisReconcileState struct {
	span                int
	priorTradedDual     kis.DualDailyBar
	prevClose           fixed.Int128
	prevDual            kis.DualDailyBar
	hasPrevDual         bool
	lastDual            kis.DualDailyBar
	hasLastDual         bool
	haltedSincePrevDual bool
	trail               etfFactorTrail
	synthesized         []opendart.CorpActionEvent
	derived             []reconciledCorpAction
}

type kisBarStep struct {
	cur            kis.DualDailyBar
	day            dayCorpActions
	isHalted       bool
	filedOnDate    bool
	filedSincePrev []opendart.CorpActionEvent
	filedSinceHeld []opendart.CorpActionEvent
}

func (st *kisReconcileState) applyBar(req reconcileRequest, idx *corpActionIndex, db kis.DualDailyBar) (timeline.BarPayload, bool, error) {
	b := db.Bar
	if b.Date.After(req.toDate) {
		return timeline.BarPayload{}, false, nil
	}
	if err := st.enterSpan(req, db); err != nil {
		return timeline.BarPayload{}, false, err
	}
	halted := isBarHalted(b)
	if b.Date.Before(req.fromDate) {
		st.observeBeforeWindow(db, halted)
		return timeline.BarPayload{}, false, nil
	}
	b.Symbol = req.symbol
	b.Flags = setBarFlag(b.Flags, timeline.FactFlagBarHalted, halted)
	if !halted && !isBarOHLCValid(b) {
		return timeline.BarPayload{}, false, fmt.Errorf("reconcile kis %s %s: invalid OHLC bounds", req.symbol, b.Date.ISO())
	}
	step := st.newBarStep(idx, kis.DualDailyBar{Bar: b, AdjClose: db.AdjClose}, halted)
	if st.hasLastDual && !halted && !step.cur.HasAdjFactor() && req.board == spec.BoardETF {
		return timeline.BarPayload{}, false, fmt.Errorf("%w: %s %s has no KIS adjusted close, so a distribution on that step cannot be ruled out", ErrUnmappedKISAdjFactorJump, req.symbol, b.Date.ISO())
	}
	prevClose, err := st.computePrevClose(req, step)
	if err != nil {
		return timeline.BarPayload{}, false, err
	}
	b.PrevClose = prevClose
	b.Flags = setBarFlag(b.Flags, timeline.FactFlagBarVerifiedRaw, isBarVerifiedRaw(b) && !halted && isBarOnKRXTickGrid(b, req.board, b.Date))
	st.advancePrev(kis.DualDailyBar{Bar: b, AdjClose: db.AdjClose}, halted)
	return b, true, nil
}

func (st *kisReconcileState) observeBeforeWindow(db kis.DualDailyBar, isHalted bool) {
	if isHalted {
		st.trail.crossIdleSession(db)
	}
	st.advancePrev(db, isHalted)
}

func (st *kisReconcileState) enterSpan(req reconcileRequest, first kis.DualDailyBar) error {
	span := req.spanIndex(first.Bar.Date)
	if span == st.span {
		return nil
	}
	if st.hasLastDual && first.HasAdjFactor() && kis.ClassifyAdjFactorStep(st.lastDual, first) != kis.AdjFactorFlat {
		return fmt.Errorf("%w: %s adjustment factor moved between the collected windows ending %s and starting %s, so a position held across them would be mispriced; widen --event-window or collect the full window", ErrUnmappedKISAdjFactorJump, req.symbol, st.lastDual.Bar.Date.ISO(), first.Bar.Date.ISO())
	}
	*st = kisReconcileState{span: span, priorTradedDual: st.lastTradedDual(), synthesized: st.synthesized, derived: st.derived}
	return nil
}

func (st *kisReconcileState) lastTradedDual() kis.DualDailyBar {
	if st.trail.hasBase || (st.hasPrevDual && !st.priorTradedDual.HasAdjFactor()) {
		return st.trail.base
	}
	return st.priorTradedDual
}

func (st *kisReconcileState) requireHeldFactorExplained(step kisBarStep) error {
	if step.isHalted || st.hasPrevDual {
		return nil
	}
	move := kisFactorMove{prev: st.priorTradedDual, cur: step.cur, filed: step.filedSinceHeld, acrossHalt: len(step.filedSinceHeld) > 0}
	if err := move.requireExplained(); err != nil {
		return fmt.Errorf("%w; the collected window opens inside the halt that hides the step, so widen --event-window or collect the full window", err)
	}
	return nil
}

func (st *kisReconcileState) newBarStep(idx *corpActionIndex, cur kis.DualDailyBar, isHalted bool) kisBarStep {
	d := cur.Bar.Date
	day := idx.byDate[d.Int()]
	step := kisBarStep{
		cur:         cur,
		day:         day,
		isHalted:    isHalted,
		filedOnDate: len(day.splits) > 0 || day.rights != nil,
	}
	if st.hasPrevDual {
		step.filedSincePrev = filedPriceActionsIn(idx.sorted, st.prevDual.Bar.Date, d)
	} else {
		step.filedSinceHeld = filedPriceActionsIn(idx.sorted, st.priorTradedDual.Bar.Date, d)
	}
	return step
}

func (st *kisReconcileState) requireExplainedFactor(step kisBarStep) error {
	if step.isHalted || !st.hasPrevDual {
		return nil
	}
	return kisFactorMove{prev: st.prevDual, cur: step.cur, filed: step.filedSincePrev, acrossHalt: st.haltedSincePrevDual}.requireExplained()
}

func (st *kisReconcileState) advancePrev(dual kis.DualDailyBar, isHalted bool) {
	if dual.HasAdjFactor() {
		st.lastDual, st.hasLastDual = dual, true
	}
	if isHalted {
		st.haltedSincePrevDual = true
	}
	if dual.Bar.Close.IsZero() {
		return
	}
	st.prevClose = dual.Bar.Close
	if !isHalted {
		st.priorTradedDual = st.lastTradedDual()
		st.prevDual, st.hasPrevDual, st.haltedSincePrevDual = dual, true, false
		st.trail = etfFactorTrail{base: dual, hasBase: dual.HasAdjFactor()}
	}
}

func (st *kisReconcileState) computePrevClose(req reconcileRequest, step kisBarStep) (fixed.Int128, error) {
	if err := st.requireHeldFactorExplained(step); err != nil {
		return fixed.Int128{}, fmt.Errorf("reconcile kis %s: %w", req.symbol, err)
	}
	if det, ok := st.detectSplit(req, step); ok {
		return det.basePrev, nil
	}
	b := step.cur.Bar
	effPrev := st.prevClose
	if effPrev.IsZero() {
		effPrev = b.PrevClose
	}
	prevClose := adjustPrevCloseForCorpActions(effPrev, step.day, req.board, b.Date)
	if req.board == spec.BoardETF && len(step.filedSincePrev) == 0 {
		return prevClose, st.deriveETFDistribution(req, step)
	}
	if err := st.requireExplainedFactor(step); err != nil {
		return fixed.Int128{}, fmt.Errorf("reconcile kis %s: %w", req.symbol, err)
	}
	if req.board == spec.BoardETF {
		return prevClose, nil
	}
	if !st.hasLastDual || !step.cur.HasAdjFactor() || step.filedOnDate || kis.ClassifyAdjFactorStep(st.lastDual, step.cur) == kis.AdjFactorFlat {
		return prevClose, nil
	}
	return kisFactorBasePrice(st.lastDual, step.cur, req.board)
}

func (st *kisReconcileState) detectSplit(req reconcileRequest, step kisBarStep) (parSplitDetection, bool) {
	if !st.hasPrevDual || len(step.filedSincePrev) > 0 {
		return parSplitDetection{}, false
	}
	det, ok := detectUnfiledKISParSplit(st.prevDual, step.cur, req.board)
	if ok {
		st.synthesized = append(st.synthesized, opendart.CorpActionEvent{
			StockCode: req.symbol, Kind: opendart.ActionSplit, EffectiveDate: step.cur.Bar.Date, Num: det.num, Den: det.den,
		})
	}
	return det, ok
}

func (st *kisReconcileState) deriveETFDistribution(req reconcileRequest, step kisBarStep) error {
	if !st.trail.hasBase {
		return nil
	}
	cps, isDistribution, err := st.trail.distributionOn(step)
	if err != nil {
		return fmt.Errorf("reconcile kis %s: %w", req.symbol, err)
	}
	if isDistribution {
		st.derived = append(st.derived, reconciledCorpAction{
			Date:   step.cur.Bar.Date,
			Symbol: req.symbol,
			Board:  req.board,
			Payload: timeline.CorpActionPayload{
				Kind:         timeline.CorpActionCashDividend,
				CashPerShare: cps,
			},
			Derived: true,
		})
	}
	return nil
}

func reconcileKISDualBars(req reconcileRequest, idx *corpActionIndex) ([]timeline.BarPayload, error) {
	src, err := dedupAndSortKISDualBars(req.symbol, req.kisDualBars)
	if err != nil {
		return nil, err
	}
	var st kisReconcileState
	outBars := make([]timeline.BarPayload, 0, len(src))
	for _, db := range src {
		b, keep, err := st.applyBar(req, idx, db)
		if err != nil {
			return nil, err
		}
		if keep {
			outBars = append(outBars, b)
		}
	}
	if err := rejectSplitDateConflicts(idx.sorted, st.synthesized); err != nil {
		return nil, fmt.Errorf("reconcile kis %s: %w", req.symbol, err)
	}
	idx.addSynthesizedSplits(st.synthesized)
	idx.derived, idx.lastTradedDual = st.derived, st.lastTradedDual()
	return outBars, nil
}
