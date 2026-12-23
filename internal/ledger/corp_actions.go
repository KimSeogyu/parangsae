package ledger

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func (l *Ledger) hasShort(symbol string) bool {
	sp := l.ShortPositions[symbol]
	return sp != nil && !sp.Qty.IsZero()
}

func (l *Ledger) applyRightsExerciseAction(act CorpAction) error {
	if l.hasShort(act.Symbol) || l.hasShort(act.EntitlementSymbol) {
		return ErrShortCorpActionConflict
	}
	entPos := l.Positions[act.EntitlementSymbol]
	if entPos == nil || entPos.Qty.IsZero() {
		return nil
	}
	if entPos.LockedQty.Ticks() > 0 {
		return ErrSharesLocked
	}
	snap := l.Clone()
	if err := l.applyRightsExerciseUnchecked(entPos, act); err != nil {
		l.restoreFrom(snap)
		return err
	}
	return nil
}

func (l *Ledger) applyLongOnlyCorpAction(pos *Position, act CorpAction) error {
	if l.hasShort(act.Symbol) {
		return ErrShortCorpActionConflict
	}
	if act.Kind == CorpSpinOff && l.hasShort(act.EntitlementSymbol) {
		return ErrShortCorpActionConflict
	}
	if pos == nil || pos.Qty.IsZero() {
		return nil
	}
	if (act.Kind == CorpTenderProRata || act.Kind == CorpSpinOff) && pos.LockedQty.Ticks() > 0 {
		return ErrSharesLocked
	}
	snap := l.Clone()
	var err error
	switch act.Kind {
	case CorpTenderProRata:
		err = l.applyTenderProRataUnchecked(pos, act)
	case CorpAppraisalLock:
		err = applyAppraisalLockUnchecked(pos, act)
	case CorpAppraisalSettle:
		err = l.applyAppraisalSettleUnchecked(pos, act)
	case CorpSpinOff:
		err = l.applySpinOffUnchecked(pos, act)
	}
	if err != nil {
		l.restoreFrom(snap)
		return err
	}
	return nil
}

func (l *Ledger) applyStandardCorpAction(pos *Position, act CorpAction) error {
	if act.Kind == CorpRightsEntitlement && l.hasShort(act.EntitlementSymbol) {
		return ErrShortCorpActionConflict
	}
	hasLong := pos != nil && !pos.Qty.IsZero()
	hasShort := l.hasShort(act.Symbol)
	if act.Kind == CorpSplit && hasLong && pos.LockedQty.Ticks() > 0 {
		return ErrSharesLocked
	}
	if !hasLong && !hasShort {
		return nil
	}
	snap := l.Clone()
	if hasLong {
		if err := l.applyCorpActionUnchecked(pos, act); err != nil {
			l.restoreFrom(snap)
			return err
		}
	}
	if hasShort {
		if err := l.applyShortCorpActionUnchecked(l.ShortPositions[act.Symbol], act); err != nil {
			l.restoreFrom(snap)
			return err
		}
	}
	return nil
}

func (l *Ledger) ApplyCorpAction(act CorpAction) error {
	if !validAccounting(l.Accounting) {
		return ErrInvalidAccounting
	}
	if err := validateCorpAction(act); err != nil {
		return err
	}
	if act.Kind == CorpRightsExercise {
		return l.applyRightsExerciseAction(act)
	}
	pos := l.Positions[act.Symbol]
	if isLongOnlyCorpAction(act.Kind) {
		return l.applyLongOnlyCorpAction(pos, act)
	}
	return l.applyStandardCorpAction(pos, act)
}

func (l *Ledger) applyRightsExerciseUnchecked(entPos *Position, act CorpAction) error {
	if !validAccounting(l.Accounting) {
		return ErrInvalidAccounting
	}
	newSharesTicks, err := fixed.MulDivFloor(entPos.Qty.Ticks(), act.Num, act.Den)
	if err != nil {
		return err
	}
	newSharesWhole := newSharesTicks / fixed.Scale
	if newSharesWhole <= 0 {
		nextRealized, err := fixed.CheckedSub(l.RealizedPnL.Ticks(), entPos.CostBasisTicks)
		if err != nil {
			return err
		}
		l.RealizedPnL = fixed.NewCash(nextRealized)
		delete(l.Positions, act.EntitlementSymbol)
		return nil
	}
	return l.exerciseRightsShares(entPos, act, newSharesWhole)
}

func (l *Ledger) exerciseRightsShares(entPos *Position, act CorpAction, newSharesWhole int64) error {
	newQty, err := fixed.QtyFromInt(newSharesWhole)
	if err != nil {
		return err
	}
	subCost, err := fixed.CalcNotionalCeil(act.CashPerShare, newQty)
	if err != nil {
		return err
	}
	if l.Cash.Ticks() < subCost.Ticks() {
		return ErrInsufficientCash
	}
	nextCash, err := fixed.CheckedSub(l.Cash.Ticks(), subCost.Ticks())
	if err != nil {
		return err
	}
	addedBasis, err := fixed.CheckedAdd(entPos.CostBasisTicks, subCost.Ticks())
	if err != nil {
		return err
	}
	uPos := l.Positions[act.Symbol]
	if uPos == nil {
		uPos = &Position{Symbol: act.Symbol}
		l.Positions[act.Symbol] = uPos
	}
	nextUQtyTicks, err := fixed.CheckedAdd(uPos.Qty.Ticks(), newQty.Ticks())
	if err != nil {
		return err
	}
	nextUQty, err := fixed.NewQty(nextUQtyTicks)
	if err != nil {
		return err
	}
	nextUBasis, err := fixed.CheckedAdd(uPos.CostBasisTicks, addedBasis)
	if err != nil {
		return err
	}
	if l.Accounting == AccountingFIFO {
		lotPrice, err := splitLotCostPrice(addedBasis, newQty.Ticks())
		if err != nil {
			return err
		}
		uPos.Lots = append(uPos.Lots, TaxLot{
			Qty:            newQty,
			CostPrice:      lotPrice,
			CostBasisTicks: addedBasis,
			AcquiredDate:   act.Date,
		})
	} else {
		uPos.Lots = nil
	}
	l.Cash = fixed.NewCash(nextCash)
	uPos.Qty = nextUQty
	uPos.CostBasisTicks = nextUBasis
	delete(l.Positions, act.EntitlementSymbol)
	return nil
}

func (l *Ledger) applyCashDividendUnchecked(pos *Position, act CorpAction) error {
	div, err := fixed.CalcNotionalFloor(act.CashPerShare, pos.Qty)
	if err != nil {
		return err
	}
	inc := fixed.NewCash(div.Ticks())
	nextCash, err := l.Cash.Add(inc)
	if err != nil {
		return err
	}
	nextDiv, err := l.DividendsEarned.Add(inc)
	if err != nil {
		return err
	}
	l.Cash = nextCash
	l.DividendsEarned = nextDiv
	return nil
}

func (l *Ledger) applyRightsEntitlementUnchecked(pos *Position, act CorpAction) error {
	entTicks, err := fixed.MulDivFloor(pos.Qty.Ticks(), act.Num, act.Den)
	if err != nil {
		return err
	}
	wholeEnt := (entTicks / fixed.Scale) * fixed.Scale
	if wholeEnt <= 0 {
		return nil
	}
	entQty, err := fixed.NewQty(wholeEnt)
	if err != nil {
		return err
	}
	entPos := l.Positions[act.EntitlementSymbol]
	if entPos == nil {
		entPos = &Position{Symbol: act.EntitlementSymbol}
		l.Positions[act.EntitlementSymbol] = entPos
	}
	nextQ, err := fixed.CheckedAdd(entPos.Qty.Ticks(), entQty.Ticks())
	if err != nil {
		return err
	}
	entPos.Qty, err = fixed.NewQty(nextQ)
	if err != nil {
		return err
	}
	if l.Accounting == AccountingFIFO {
		zeroP, _ := fixed.NewPrice(0)
		entPos.Lots = append(entPos.Lots, TaxLot{
			Qty:            entQty,
			CostPrice:      zeroP,
			CostBasisTicks: 0,
			AcquiredDate:   act.Date,
		})
	} else {
		entPos.Lots = nil
	}
	return nil
}

func (l *Ledger) applyDelistUnchecked(pos *Position, act CorpAction) error {
	proceeds, err := fixed.CalcNotionalFloor(act.CashPerShare, pos.Qty)
	if err != nil {
		return err
	}
	pnl, err := fixed.CheckedSub(proceeds.Ticks(), pos.CostBasisTicks)
	if err != nil {
		return err
	}
	nextCash, err := fixed.CheckedAdd(l.Cash.Ticks(), proceeds.Ticks())
	if err != nil {
		return err
	}
	nextRealized, err := fixed.CheckedAdd(l.RealizedPnL.Ticks(), pnl)
	if err != nil {
		return err
	}
	l.Cash = fixed.NewCash(nextCash)
	l.RealizedPnL = fixed.NewCash(nextRealized)
	delete(l.Positions, act.Symbol)
	return nil
}

func (l *Ledger) applyCorpActionUnchecked(pos *Position, act CorpAction) error {
	if !validAccounting(l.Accounting) {
		return ErrInvalidAccounting
	}
	switch act.Kind {
	case CorpCashDividend:
		return l.applyCashDividendUnchecked(pos, act)
	case CorpSplit:
		return l.applySplitUnchecked(pos, act)
	case CorpRightsEntitlement:
		return l.applyRightsEntitlementUnchecked(pos, act)
	case CorpDelist:
		return l.applyDelistUnchecked(pos, act)
	default:
		return ErrInvalidAction
	}
}
