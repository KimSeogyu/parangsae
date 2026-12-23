package ledger

import (
	"math/big"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type spinOffLotAccum struct {
	lots     []TaxLot
	qtySum   int64
	basisSum int64
}

func (a *spinOffLotAccum) add(qtyTicks, basisTicks int64, acquired timeline.Date) error {
	if qtyTicks <= 0 {
		return nil
	}
	q, err := fixed.NewQty(qtyTicks)
	if err != nil {
		return err
	}
	p, err := splitLotCostPrice(basisTicks, qtyTicks)
	if err != nil {
		return err
	}
	a.lots = append(a.lots, TaxLot{
		Qty:            q,
		CostPrice:      p,
		CostBasisTicks: basisTicks,
		AcquiredDate:   acquired,
	})
	a.qtySum, err = fixed.CheckedAdd(a.qtySum, qtyTicks)
	if err != nil {
		return err
	}
	a.basisSum, err = fixed.CheckedAdd(a.basisSum, basisTicks)
	return err
}

func spinOffChildBasis(lot TaxLot, lotChildTicks int64) (int64, error) {
	if lotChildTicks == lot.Qty.Ticks() {
		return lot.CostBasisTicks, nil
	}
	if lotChildTicks == 0 {
		return 0, nil
	}
	return fixed.MulDivTrunc(lot.CostBasisTicks, lotChildTicks, lot.Qty.Ticks())
}

func spinOffFIFOLots(lots []TaxLot, act CorpAction) (spinOffLotAccum, spinOffLotAccum, error) {
	unitScale := int64(fixed.Scale)
	if act.Market == instrument.MarketUS {
		unitScale = 1
	}
	bigNum := big.NewInt(act.Num)
	bigDenUnit := new(big.Int).Mul(big.NewInt(act.Den), big.NewInt(unitScale))
	bigUnit := big.NewInt(unitScale)
	cumU := big.NewInt(0)
	prevChildTicks := big.NewInt(0)
	var parentAcc, childAcc spinOffLotAccum
	for _, lot := range lots {
		cumU.Add(cumU, new(big.Int).Mul(big.NewInt(lot.Qty.Ticks()), bigNum))
		cumChildTicks := new(big.Int).Mul(new(big.Int).Quo(cumU, bigDenUnit), bigUnit)
		lotChildBig := new(big.Int).Sub(cumChildTicks, prevChildTicks)
		prevChildTicks.Set(cumChildTicks)
		if !lotChildBig.IsInt64() {
			return parentAcc, childAcc, fixed.ErrOverflow
		}
		lotChildTicks := lotChildBig.Int64()
		if lotChildTicks < 0 || lotChildTicks > lot.Qty.Ticks() {
			return parentAcc, childAcc, ErrLotMismatch
		}
		lotChildBasis, err := spinOffChildBasis(lot, lotChildTicks)
		if err != nil {
			return parentAcc, childAcc, err
		}
		lotParentBasis, err := fixed.CheckedSub(lot.CostBasisTicks, lotChildBasis)
		if err != nil {
			return parentAcc, childAcc, err
		}
		if err := parentAcc.add(lot.Qty.Ticks()-lotChildTicks, lotParentBasis, lot.AcquiredDate); err != nil {
			return parentAcc, childAcc, err
		}
		if err := childAcc.add(lotChildTicks, lotChildBasis, lot.AcquiredDate); err != nil {
			return parentAcc, childAcc, err
		}
	}
	return parentAcc, childAcc, nil
}

type spinOffPlan struct {
	parent    *Position
	child     *Position
	parentQty fixed.Qty
	childQty  fixed.Qty
	symbol    string
}

func (l *Ledger) applySpinOffAvgCost(p spinOffPlan) error {
	childBasis, err := fixed.MulDivTrunc(p.parent.CostBasisTicks, p.childQty.Ticks(), p.parent.Qty.Ticks())
	if err != nil {
		return err
	}
	nextChildQtyTicks, err := fixed.CheckedAdd(p.child.Qty.Ticks(), p.childQty.Ticks())
	if err != nil {
		return err
	}
	nextChildQty, err := fixed.NewQty(nextChildQtyTicks)
	if err != nil {
		return err
	}
	nextChildBasis, err := fixed.CheckedAdd(p.child.CostBasisTicks, childBasis)
	if err != nil {
		return err
	}
	p.child.Qty = nextChildQty
	p.child.CostBasisTicks = nextChildBasis
	p.child.Lots = nil
	if p.parentQty.IsZero() {
		delete(l.Positions, p.symbol)
		return nil
	}
	parentBasis, err := fixed.CheckedSub(p.parent.CostBasisTicks, childBasis)
	if err != nil {
		return err
	}
	p.parent.Qty = p.parentQty
	p.parent.CostBasisTicks = parentBasis
	p.parent.Lots = nil
	return nil
}

func (l *Ledger) applySpinOffFIFO(p spinOffPlan, act CorpAction) error {
	if err := verifyFIFOLotsMatchPosition(p.parent); err != nil {
		return err
	}
	parentAcc, childAcc, err := spinOffFIFOLots(p.parent.Lots, act)
	if err != nil {
		return err
	}
	if childAcc.qtySum != p.childQty.Ticks() || parentAcc.qtySum != p.parentQty.Ticks() {
		return ErrLotMismatch
	}
	nextChildQtyTicks, err := fixed.CheckedAdd(p.child.Qty.Ticks(), p.childQty.Ticks())
	if err != nil {
		return err
	}
	nextChildQty, err := fixed.NewQty(nextChildQtyTicks)
	if err != nil {
		return err
	}
	nextChildBasis, err := fixed.CheckedAdd(p.child.CostBasisTicks, childAcc.basisSum)
	if err != nil {
		return err
	}
	p.child.Qty = nextChildQty
	p.child.CostBasisTicks = nextChildBasis
	p.child.Lots = append(p.child.Lots, childAcc.lots...)
	if p.parentQty.IsZero() {
		delete(l.Positions, p.symbol)
		return nil
	}
	p.parent.Qty = p.parentQty
	p.parent.CostBasisTicks = parentAcc.basisSum
	p.parent.Lots = parentAcc.lots
	return nil
}

func (l *Ledger) applySpinOffUnchecked(pos *Position, act CorpAction) error {
	childQty, err := floorActionQty(pos.Qty, act.Num, act.Den, act.Market)
	if err != nil || childQty.IsZero() {
		return err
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
	plan := spinOffPlan{
		parent:    pos,
		child:     childPos,
		parentQty: parentQty,
		childQty:  childQty,
		symbol:    act.Symbol,
	}
	switch l.Accounting {
	case AccountingAvgCost:
		return l.applySpinOffAvgCost(plan)
	case AccountingFIFO:
		return l.applySpinOffFIFO(plan, act)
	default:
		return ErrInvalidAccounting
	}
}
