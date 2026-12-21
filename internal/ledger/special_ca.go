package ledger

import (
	"math/big"

	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
)

func floorActionQty(qty fixed.Qty, num, den int64, market instrument.Market) (fixed.Qty, error) {
	if qty.IsZero() {
		return fixed.Qty{}, nil
	}
	t, err := fixed.MulDivFloor(qty.Ticks(), num, den)
	if err != nil {
		return fixed.Qty{}, err
	}
	if market != instrument.MarketUS {
		t = (t / fixed.Scale) * fixed.Scale
	}
	if t <= 0 {
		return fixed.Qty{}, nil
	}
	return fixed.NewQty(t)
}

func (l *Ledger) applyCashoutQtyUnchecked(pos *Position, settleQty fixed.Qty, act CorpAction, reduceLocked bool) error {
	gross, err := fixed.CalcNotionalFloor(act.CashPerShare, settleQty)
	if err != nil {
		return err
	}
	if gross.Ticks() <= 0 {
		return ErrInvalidAction
	}
	tax, err := gross.FeeCeil(act.TaxBps)
	if err != nil {
		return err
	}
	if tax.Ticks() > gross.Ticks() {
		return ErrInvalidAction
	}
	removedBasis, err := consumePositionLots(pos, settleQty, l.Accounting)
	if err != nil {
		return err
	}
	if reduceLocked {
		nextLockedTicks, err := fixed.CheckedSub(pos.LockedQty.Ticks(), settleQty.Ticks())
		if err != nil {
			return err
		}
		if nextLockedTicks < 0 {
			return ErrSharesLocked
		}
		nextLocked, err := fixed.NewQty(nextLockedTicks)
		if err != nil {
			return err
		}
		pos.LockedQty = nextLocked
	}
	netProceeds, err := fixed.CheckedSub(gross.Ticks(), tax.Ticks())
	if err != nil {
		return err
	}
	pnl, err := fixed.CheckedSub(gross.Ticks(), removedBasis)
	if err != nil {
		return err
	}
	nextCash, err := fixed.CheckedAdd(l.Cash.Ticks(), netProceeds)
	if err != nil {
		return err
	}
	nextRealized, err := fixed.CheckedAdd(l.RealizedPnL.Ticks(), pnl)
	if err != nil {
		return err
	}
	nextTaxes, err := fixed.CheckedAdd(l.TaxesPaid.Ticks(), tax.Ticks())
	if err != nil {
		return err
	}
	l.Cash = fixed.NewCash(nextCash)
	l.RealizedPnL = fixed.NewCash(nextRealized)
	l.TaxesPaid = fixed.NewCash(nextTaxes)
	if pos.Qty.IsZero() {
		delete(l.Positions, act.Symbol)
	}
	return nil
}

func (l *Ledger) applyTenderProRataUnchecked(pos *Position, act CorpAction) error {
	acceptQty, err := floorActionQty(pos.Qty, act.Num, act.Den, act.Market)
	if err != nil {
		return err
	}
	if acceptQty.IsZero() {
		return nil
	}
	return l.applyCashoutQtyUnchecked(pos, acceptQty, act, false)
}

func (l *Ledger) applyAppraisalLockUnchecked(pos *Position, act CorpAction) error {
	unlockedTicks := pos.Qty.Ticks() - pos.LockedQty.Ticks()
	if unlockedTicks <= 0 {
		return nil
	}
	unlocked, err := fixed.NewQty(unlockedTicks)
	if err != nil {
		return err
	}
	lockAdd, err := floorActionQty(unlocked, act.Num, act.Den, act.Market)
	if err != nil {
		return err
	}
	if lockAdd.IsZero() {
		return nil
	}
	nextLockedTicks, err := fixed.CheckedAdd(pos.LockedQty.Ticks(), lockAdd.Ticks())
	if err != nil {
		return err
	}
	if nextLockedTicks > pos.Qty.Ticks() {
		nextLockedTicks = pos.Qty.Ticks()
	}
	nextLocked, err := fixed.NewQty(nextLockedTicks)
	if err != nil {
		return err
	}
	pos.LockedQty = nextLocked
	return nil
}

func (l *Ledger) applyAppraisalSettleUnchecked(pos *Position, act CorpAction) error {
	if pos.LockedQty.IsZero() {
		return nil
	}
	settleQty := pos.LockedQty
	if act.Num > 0 {
		var err error
		settleQty, err = floorActionQty(pos.LockedQty, act.Num, act.Den, act.Market)
		if err != nil {
			return err
		}
	}
	if settleQty.IsZero() {
		return nil
	}
	return l.applyCashoutQtyUnchecked(pos, settleQty, act, true)
}

func (l *Ledger) applySpinOffUnchecked(pos *Position, act CorpAction) error {
	childQty, err := floorActionQty(pos.Qty, act.Num, act.Den, act.Market)
	if err != nil {
		return err
	}
	if childQty.IsZero() {
		return nil
	}
	parentQtyTicks, err := fixed.CheckedSub(pos.Qty.Ticks(), childQty.Ticks())
	if err != nil {
		return err
	}
	parentQty, err := fixed.NewQty(parentQtyTicks)
	if err != nil {
		return err
	}
	childPos := l.Positions[act.EntitlementSymbol]
	if childPos == nil {
		childPos = &Position{Symbol: act.EntitlementSymbol}
		l.Positions[act.EntitlementSymbol] = childPos
	}
	if l.Accounting == AccountingAvgCost {
		childBasis, err := fixed.MulDivTrunc(pos.CostBasisTicks, childQty.Ticks(), pos.Qty.Ticks())
		if err != nil {
			return err
		}
		parentBasis, err := fixed.CheckedSub(pos.CostBasisTicks, childBasis)
		if err != nil {
			return err
		}
		nextChildQtyTicks, err := fixed.CheckedAdd(childPos.Qty.Ticks(), childQty.Ticks())
		if err != nil {
			return err
		}
		nextChildQty, err := fixed.NewQty(nextChildQtyTicks)
		if err != nil {
			return err
		}
		nextChildBasis, err := fixed.CheckedAdd(childPos.CostBasisTicks, childBasis)
		if err != nil {
			return err
		}
		childPos.Qty = nextChildQty
		childPos.CostBasisTicks = nextChildBasis
		childPos.Lots = nil
		if parentQty.IsZero() {
			delete(l.Positions, act.Symbol)
		} else {
			pos.Qty = parentQty
			pos.CostBasisTicks = parentBasis
			pos.Lots = nil
		}
		return nil
	}
	if l.Accounting != AccountingFIFO {
		return ErrInvalidAccounting
	}
	if err := verifyFIFOLotsMatchPosition(pos); err != nil {
		return err
	}
	unitScale := int64(fixed.Scale)
	if act.Market == instrument.MarketUS {
		unitScale = 1
	}
	bigNum := big.NewInt(act.Num)
	bigDenUnit := new(big.Int).Mul(big.NewInt(act.Den), big.NewInt(unitScale))
	bigUnit := big.NewInt(unitScale)
	cumU := big.NewInt(0)
	prevChildTicks := big.NewInt(0)
	var parentLots []TaxLot
	var childLots []TaxLot
	var parentQtySum int64
	var childQtySum int64
	var parentBasisSum int64
	var childBasisSum int64
	for _, lot := range pos.Lots {
		lotU := new(big.Int).Mul(big.NewInt(lot.Qty.Ticks()), bigNum)
		cumU.Add(cumU, lotU)
		cumChildUnits := new(big.Int).Quo(cumU, bigDenUnit)
		cumChildTicks := new(big.Int).Mul(cumChildUnits, bigUnit)
		lotChildTicksBig := new(big.Int).Sub(cumChildTicks, prevChildTicks)
		prevChildTicks.Set(cumChildTicks)
		if !lotChildTicksBig.IsInt64() {
			return fixed.ErrOverflow
		}
		lotChildTicks := lotChildTicksBig.Int64()
		if lotChildTicks < 0 || lotChildTicks > lot.Qty.Ticks() {
			return ErrLotMismatch
		}
		lotParentTicks := lot.Qty.Ticks() - lotChildTicks
		var lotChildBasis int64
		if lotChildTicks == lot.Qty.Ticks() {
			lotChildBasis = lot.CostBasisTicks
		} else if lotChildTicks > 0 {
			lotChildBasis, err = fixed.MulDivTrunc(lot.CostBasisTicks, lotChildTicks, lot.Qty.Ticks())
			if err != nil {
				return err
			}
		}
		lotParentBasis, err := fixed.CheckedSub(lot.CostBasisTicks, lotChildBasis)
		if err != nil {
			return err
		}
		if lotParentTicks > 0 {
			pq, err := fixed.NewQty(lotParentTicks)
			if err != nil {
				return err
			}
			pp, err := splitLotCostPrice(lotParentBasis, lotParentTicks)
			if err != nil {
				return err
			}
			parentLots = append(parentLots, TaxLot{
				Qty:            pq,
				CostPrice:      pp,
				CostBasisTicks: lotParentBasis,
				AcquiredDate:   lot.AcquiredDate,
			})
			parentQtySum, err = fixed.CheckedAdd(parentQtySum, lotParentTicks)
			if err != nil {
				return err
			}
			parentBasisSum, err = fixed.CheckedAdd(parentBasisSum, lotParentBasis)
			if err != nil {
				return err
			}
		}
		if lotChildTicks > 0 {
			cq, err := fixed.NewQty(lotChildTicks)
			if err != nil {
				return err
			}
			cp, err := splitLotCostPrice(lotChildBasis, lotChildTicks)
			if err != nil {
				return err
			}
			childLots = append(childLots, TaxLot{
				Qty:            cq,
				CostPrice:      cp,
				CostBasisTicks: lotChildBasis,
				AcquiredDate:   lot.AcquiredDate,
			})
			childQtySum, err = fixed.CheckedAdd(childQtySum, lotChildTicks)
			if err != nil {
				return err
			}
			childBasisSum, err = fixed.CheckedAdd(childBasisSum, lotChildBasis)
			if err != nil {
				return err
			}
		}
	}
	if childQtySum != childQty.Ticks() || parentQtySum != parentQty.Ticks() {
		return ErrLotMismatch
	}
	nextChildQtyTicks, err := fixed.CheckedAdd(childPos.Qty.Ticks(), childQty.Ticks())
	if err != nil {
		return err
	}
	nextChildQty, err := fixed.NewQty(nextChildQtyTicks)
	if err != nil {
		return err
	}
	nextChildBasis, err := fixed.CheckedAdd(childPos.CostBasisTicks, childBasisSum)
	if err != nil {
		return err
	}
	childPos.Qty = nextChildQty
	childPos.CostBasisTicks = nextChildBasis
	childPos.Lots = append(childPos.Lots, childLots...)
	if parentQty.IsZero() {
		delete(l.Positions, act.Symbol)
	} else {
		pos.Qty = parentQty
		pos.CostBasisTicks = parentBasisSum
		pos.Lots = parentLots
	}
	return nil
}
