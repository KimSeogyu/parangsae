package engine

import (
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type corpActionSnapshot struct {
	beforeCash       fixed.Cash
	beforeDiv        fixed.Cash
	beforeDivComp    fixed.Cash
	hadSymbolPos     bool
	preLongQtyTicks  int64
	preShortQtyTicks int64
	hadEntPos        bool
}

func (rs *runState) captureActionSnapshot(act ledger.CorpAction) corpActionSnapshot {
	snap := corpActionSnapshot{
		beforeCash:    rs.led.Cash,
		beforeDiv:     rs.led.DividendsEarned,
		beforeDivComp: rs.led.DivCompPaid,
	}
	if pos := rs.led.Positions[act.Symbol]; pos != nil && !pos.Qty.IsZero() {
		snap.hadSymbolPos = true
		snap.preLongQtyTicks = pos.Qty.Ticks()
	}
	if sp := rs.led.ShortPositions[act.Symbol]; sp != nil && !sp.Qty.IsZero() {
		snap.hadSymbolPos = true
		snap.preShortQtyTicks = sp.Qty.Ticks()
	}
	if act.EntitlementSymbol != "" {
		if pos := rs.led.Positions[act.EntitlementSymbol]; pos != nil && !pos.Qty.IsZero() {
			snap.hadEntPos = true
		}
	}
	return snap
}

func (rs *runState) applyStepActions(dt timeline.DecisionTime, ctxDate timeline.Date) error {
	for _, act := range rs.stepActions {
		if err := rs.applySingleCorpAction(dt, ctxDate, act); err != nil {
			return err
		}
	}
	return nil
}

func (rs *runState) applySingleCorpAction(dt timeline.DecisionTime, ctxDate timeline.Date, act ledger.CorpAction) error {
	snap := rs.captureActionSnapshot(act)
	if err := rs.led.ApplyCorpAction(act); err != nil {
		return fmt.Errorf("engine: corporate action on %s %s: %w", act.Symbol, act.Date.ISO(), err)
	}
	switch act.Kind {
	case ledger.CorpCashDividend:
		return rs.applyCashDividendEffect(act, snap)
	case ledger.CorpSplit:
		return rs.applySplitEffect(dt, act, snap)
	case ledger.CorpRightsEntitlement:
		return rs.applyRightsEntitlementEffect(act, snap)
	case ledger.CorpRightsExercise:
		return rs.applyRightsExerciseEffect(ctxDate, act, snap)
	case ledger.CorpDelist:
		return rs.applyDelistEffect(act, snap)
	case ledger.CorpTenderProRata, ledger.CorpAppraisalSettle:
		return rs.applyCashSettlementEffect(act, snap)
	case ledger.CorpSpinOff:
		return rs.applySpinOffEffect(act, snap)
	}
	return nil
}

func (rs *runState) applyCashDividendEffect(act ledger.CorpAction, snap corpActionSnapshot) error {
	if !snap.hadSymbolPos {
		return nil
	}
	deltaDiv, err := fixed.CheckedSub(rs.led.DividendsEarned.Ticks(), snap.beforeDiv.Ticks())
	if err != nil {
		return err
	}
	deltaDivComp, err := fixed.CheckedSub(rs.led.DivCompPaid.Ticks(), snap.beforeDivComp.Ticks())
	if err != nil {
		return err
	}
	netDiv, err := fixed.CheckedSub(deltaDiv, deltaDivComp)
	if err != nil {
		return err
	}
	return rs.addEpisodePnL(act.Symbol, netDiv)
}

func (rs *runState) applyCashSettlementEffect(act ledger.CorpAction, snap corpActionSnapshot) error {
	if !snap.hadSymbolPos {
		return nil
	}
	deltaCash, err := fixed.CheckedSub(rs.led.Cash.Ticks(), snap.beforeCash.Ticks())
	if err != nil {
		return err
	}
	return rs.addEpisodePnL(act.Symbol, deltaCash)
}

func (rs *runState) applySplitEffect(dt timeline.DecisionTime, act ledger.CorpAction, snap corpActionSnapshot) error {
	if act.Num != act.Den && act.Num > 0 && act.Den > 0 {
		if err := rs.applySplitMarks(act); err != nil {
			return err
		}
		if len(rs.queued) > 0 {
			var err error
			rs.queued, err = adjustQueuedOrdersForSplit(rs.queued, splitOrderCtx{
				act:              act,
				latestBars:       rs.latestBars,
				led:              rs.led,
				preLongQtyTicks:  snap.preLongQtyTicks,
				preShortQtyTicks: snap.preShortQtyTicks,
				dt:               dt,
				rejected:         &rs.res.RejectedOrders,
			})
			if err != nil {
				return err
			}
		}
	}
	return rs.applyCashSettlementEffect(act, snap)
}

func (rs *runState) applySplitMarks(act ledger.CorpAction) error {
	rs.unverifyMark(act.Symbol)
	if oldMark, ok := rs.res.Marks[act.Symbol]; ok {
		scaledMark, err := splitMark(oldMark, act)
		if err != nil {
			return err
		}
		rs.res.Marks[act.Symbol] = scaledMark
	}
	if c, quoted := rs.quoteMarks[act.Symbol]; quoted {
		var bidErr, askErr error
		c.bid.price, bidErr = splitMark(c.bid.price, act)
		c.ask.price, askErr = splitMark(c.ask.price, act)
		if err := errors.Join(bidErr, askErr); err != nil {
			return err
		}
		rs.quoteMarks[act.Symbol] = c
	}
	for entSym, spec := range rs.entitlementSpecs {
		if spec.underlying != act.Symbol {
			continue
		}
		if err := rs.scaleEntitlementSubPrice(entSym, spec, act); err != nil {
			return err
		}
	}
	return nil
}

func splitMark(px fixed.Price, act ledger.CorpAction) (fixed.Price, error) {
	if px.IsZero() {
		return px, nil
	}
	scaledTicks, err := fixed.MulDivTrunc(px.Ticks(), act.Den, act.Num)
	if err != nil {
		return fixed.Price{}, err
	}
	return fixed.NewPrice(max(scaledTicks, 1))
}

func (rs *runState) scaleEntitlementSubPrice(entSym string, spec entitlementMarkSpec, act ledger.CorpAction) error {
	delete(rs.res.VerifiedMarks, entSym)
	if spec.subPrice.IsZero() {
		return nil
	}
	scaledTicks, err := fixed.MulDivCeil(spec.subPrice.Ticks(), act.Den, act.Num)
	if err != nil {
		return err
	}
	scaledSub, err := fixed.NewPrice(scaledTicks)
	if err != nil {
		return err
	}
	spec.subPrice = scaledSub
	rs.entitlementSpecs[entSym] = spec
	return nil
}

func (rs *runState) applyRightsEntitlementEffect(act ledger.CorpAction, snap corpActionSnapshot) error {
	if act.EntitlementSymbol == "" || act.Symbol == "" {
		return nil
	}
	if snap.hadSymbolPos {
		if err := rs.reparentEpisodeTree(act.EntitlementSymbol, act.Symbol); err != nil {
			return err
		}
	}
	rs.entitlementSpecs[act.EntitlementSymbol] = entitlementMarkSpec{
		underlying: act.Symbol,
		subPrice:   act.CashPerShare,
	}
	return nil
}

func avgCostBasisPrice(pos *ledger.Position) fixed.Price {
	if pos.CostBasisTicks <= 0 {
		return fixed.Price{}
	}
	avgTicks, err := fixed.MulDivTrunc(pos.CostBasisTicks, fixed.Scale, pos.Qty.Ticks())
	if err != nil || avgTicks < 0 {
		return fixed.Price{}
	}
	pm, err := fixed.NewPrice(avgTicks)
	if err != nil {
		return fixed.Price{}
	}
	return pm
}

func (rs *runState) applyRightsExerciseEffect(ctxDate timeline.Date, act ledger.CorpAction, snap corpActionSnapshot) error {
	if !snap.hadEntPos {
		return nil
	}
	outflow, err := fixed.CheckedSub(snap.beforeCash.Ticks(), rs.led.Cash.Ticks())
	if err != nil {
		return err
	}
	if err := rs.reparentEpisodeTree(act.EntitlementSymbol, act.Symbol); err != nil {
		return err
	}
	r := rootSym(rs.parentSym, act.Symbol)
	ep := rs.activeEpisodes[r]
	if ep == nil {
		ep = &symbolEpisode{symbol: r, entryDate: ctxDate}
		rs.activeEpisodes[r] = ep
	}
	ep.netPnLTicks, err = fixed.CheckedSub(ep.netPnLTicks, outflow)
	if err != nil {
		return err
	}
	ep.entryCostTicks, err = fixed.CheckedAdd(ep.entryCostTicks, outflow)
	if err != nil {
		return err
	}
	if rs.led.Positions[act.EntitlementSymbol] == nil {
		rs.clearSymbolMark(act.EntitlementSymbol)
	}
	rs.setProvisionalExerciseMark(act)
	return nil
}

func (rs *runState) setProvisionalExerciseMark(act ledger.CorpAction) {
	pos := rs.led.Positions[act.Symbol]
	if pos == nil || pos.Qty.IsZero() {
		return
	}
	if _, hasMark := rs.res.Marks[act.Symbol]; hasMark {
		return
	}
	provMark := act.CashPerShare
	if provMark.Ticks() <= 0 {
		provMark = avgCostBasisPrice(pos)
	}
	if provMark.Ticks() < 0 {
		provMark = fixed.Price{}
	}
	rs.res.Marks[act.Symbol] = provMark
	delete(rs.res.VerifiedMarks, act.Symbol)
}

func (rs *runState) applyDelistEffect(act ledger.CorpAction, snap corpActionSnapshot) error {
	rs.delistedSyms[act.Symbol] = true
	if err := rs.applyCashSettlementEffect(act, snap); err != nil {
		return err
	}
	rs.clearSymbolMark(act.Symbol)
	return nil
}

func (rs *runState) applySpinOffEffect(act ledger.CorpAction, snap corpActionSnapshot) error {
	if snap.hadSymbolPos {
		if err := rs.reparentEpisodeTree(act.EntitlementSymbol, act.Symbol); err != nil {
			return err
		}
	}
	rs.unverifyMark(act.Symbol)
	cPos := rs.led.Positions[act.EntitlementSymbol]
	if cPos == nil || cPos.Qty.IsZero() {
		return nil
	}
	if _, hasMark := rs.res.Marks[act.EntitlementSymbol]; !hasMark {
		provMark, hasParentMark := rs.res.Marks[act.Symbol]
		if !hasParentMark {
			provMark = avgCostBasisPrice(cPos)
		}
		rs.res.Marks[act.EntitlementSymbol] = provMark
	}
	delete(rs.res.VerifiedMarks, act.EntitlementSymbol)
	return nil
}
