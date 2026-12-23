package ledger

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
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

func reduceLockedQty(pos *Position, settleQty fixed.Qty) error {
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
	return nil
}

func (l *Ledger) creditCashoutProceeds(grossTicks, taxTicks, removedBasis int64) error {
	netProceeds, err := fixed.CheckedSub(grossTicks, taxTicks)
	if err != nil {
		return err
	}
	pnl, err := fixed.CheckedSub(grossTicks, removedBasis)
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
	nextTaxes, err := fixed.CheckedAdd(l.TaxesPaid.Ticks(), taxTicks)
	if err != nil {
		return err
	}
	l.Cash = fixed.NewCash(nextCash)
	l.RealizedPnL = fixed.NewCash(nextRealized)
	l.TaxesPaid = fixed.NewCash(nextTaxes)
	return nil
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
		if err := reduceLockedQty(pos, settleQty); err != nil {
			return err
		}
	}
	if err := l.creditCashoutProceeds(gross.Ticks(), tax.Ticks(), removedBasis); err != nil {
		return err
	}
	if pos.Qty.IsZero() {
		delete(l.Positions, act.Symbol)
	}
	return nil
}

func (l *Ledger) applyTenderProRataUnchecked(pos *Position, act CorpAction) error {
	acceptQty, err := floorActionQty(pos.Qty, act.Num, act.Den, act.Market)
	if err != nil || acceptQty.IsZero() {
		return err
	}
	return l.applyCashoutQtyUnchecked(pos, acceptQty, act, false)
}

func applyAppraisalLockUnchecked(pos *Position, act CorpAction) error {
	unlockedTicks := pos.Qty.Ticks() - pos.LockedQty.Ticks()
	if unlockedTicks <= 0 {
		return nil
	}
	unlocked, err := fixed.NewQty(unlockedTicks)
	if err != nil {
		return err
	}
	lockAdd, err := floorActionQty(unlocked, act.Num, act.Den, act.Market)
	if err != nil || lockAdd.IsZero() {
		return err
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
