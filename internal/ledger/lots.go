package ledger

import (
	"math/big"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func consumeAvgCostLots(pos *Position, sellQty fixed.Qty, remQtyTicks int64) (int64, error) {
	removedBasis := pos.CostBasisTicks
	if remQtyTicks != 0 {
		var err error
		removedBasis, err = fixed.MulDivTrunc(pos.CostBasisTicks, sellQty.Ticks(), pos.Qty.Ticks())
		if err != nil {
			return 0, err
		}
	}
	nextBasis, err := fixed.CheckedSub(pos.CostBasisTicks, removedBasis)
	if err != nil {
		return 0, err
	}
	nextQty, err := fixed.NewQty(remQtyTicks)
	if err != nil {
		return 0, err
	}
	pos.Qty = nextQty
	pos.CostBasisTicks = nextBasis
	pos.Lots = nil
	return removedBasis, nil
}

type fifoConsumeState struct {
	toSell         int64
	basisRemoved   int64
	remLotQtySum   int64
	remLotBasisSum int64
	newLots        []TaxLot
}

func (s *fifoConsumeState) keepLot(lot TaxLot) error {
	var err error
	s.remLotQtySum, err = fixed.CheckedAdd(s.remLotQtySum, lot.Qty.Ticks())
	if err != nil {
		return err
	}
	s.remLotBasisSum, err = fixed.CheckedAdd(s.remLotBasisSum, lot.CostBasisTicks)
	if err != nil {
		return err
	}
	s.newLots = append(s.newLots, lot)
	return nil
}

func lotsLeftAfterSelling(lots []TaxLot, toSell int64) int {
	for i, lot := range lots {
		if lot.Qty.Ticks() > toSell {
			return len(lots) - i
		}
		toSell -= lot.Qty.Ticks()
	}
	return 0
}

func (s *fifoConsumeState) consumeLot(lot TaxLot) error {
	if lot.Qty.Ticks() <= 0 || lot.CostBasisTicks < 0 {
		return ErrLotMismatch
	}
	if s.toSell == 0 {
		return s.keepLot(lot)
	}
	if lot.Qty.Ticks() <= s.toSell {
		var err error
		s.basisRemoved, err = fixed.CheckedAdd(s.basisRemoved, lot.CostBasisTicks)
		if err != nil {
			return err
		}
		s.toSell -= lot.Qty.Ticks()
		return nil
	}
	partBasis, err := fixed.MulDivTrunc(lot.CostBasisTicks, s.toSell, lot.Qty.Ticks())
	if err != nil {
		return err
	}
	remLotBasis, err := fixed.CheckedSub(lot.CostBasisTicks, partBasis)
	if err != nil {
		return err
	}
	s.basisRemoved, err = fixed.CheckedAdd(s.basisRemoved, partBasis)
	if err != nil {
		return err
	}
	leftQty, err := fixed.NewQty(lot.Qty.Ticks() - s.toSell)
	if err != nil {
		return err
	}
	lot.Qty = leftQty
	lot.CostBasisTicks = remLotBasis
	s.toSell = 0
	return s.keepLot(lot)
}

func finalizeFIFOConsume(pos *Position, state fifoConsumeState, remQtyTicks int64) (int64, error) {
	if state.toSell != 0 {
		return 0, ErrLotMismatch
	}
	nextBasis, err := fixed.CheckedSub(pos.CostBasisTicks, state.basisRemoved)
	if err != nil {
		return 0, err
	}
	if nextBasis < 0 || state.remLotQtySum != remQtyTicks || state.remLotBasisSum != nextBasis {
		return 0, ErrLotMismatch
	}
	if remQtyTicks == 0 && (len(state.newLots) != 0 || nextBasis != 0) {
		return 0, ErrLotMismatch
	}
	nextQty, err := fixed.NewQty(remQtyTicks)
	if err != nil {
		return 0, err
	}
	pos.Qty = nextQty
	pos.CostBasisTicks = nextBasis
	pos.Lots = state.newLots
	return state.basisRemoved, nil
}

func consumePositionLots(pos *Position, sellQty fixed.Qty, mode LotAccounting) (int64, error) {
	remQtyTicks, err := fixed.CheckedSub(pos.Qty.Ticks(), sellQty.Ticks())
	if err != nil {
		return 0, err
	}
	if mode == AccountingAvgCost {
		return consumeAvgCostLots(pos, sellQty, remQtyTicks)
	}
	if mode != AccountingFIFO {
		return 0, ErrInvalidAccounting
	}
	if len(pos.Lots) == 0 {
		return 0, ErrLotMismatch
	}
	state := fifoConsumeState{toSell: sellQty.Ticks()}
	if left := lotsLeftAfterSelling(pos.Lots, state.toSell); left > 0 {
		state.newLots = make([]TaxLot, 0, left)
	}
	for _, lot := range pos.Lots {
		if err := state.consumeLot(lot); err != nil {
			return 0, err
		}
	}
	return finalizeFIFOConsume(pos, state, remQtyTicks)
}

func splitLotCostPrice(basisTicks, qtyTicks int64) (fixed.Price, error) {
	if basisTicks < 0 {
		return fixed.Price{}, fixed.ErrNegative
	}
	if qtyTicks <= 0 {
		return fixed.Price{}, fixed.ErrDivByZero
	}
	cpBig := new(big.Int).Mul(big.NewInt(basisTicks), big.NewInt(fixed.Scale))
	cpBig.Quo(cpBig, big.NewInt(qtyTicks))
	if !cpBig.IsInt64() {
		return fixed.Price{}, fixed.ErrOverflow
	}
	return fixed.NewPrice(cpBig.Int64())
}

func verifyFIFOLotsMatchPosition(pos *Position) error {
	if len(pos.Lots) == 0 {
		return ErrLotMismatch
	}
	var qtySum int64
	var basisSum int64
	for _, lot := range pos.Lots {
		if lot.Qty.Ticks() <= 0 || lot.CostBasisTicks < 0 {
			return ErrLotMismatch
		}
		var err error
		qtySum, err = fixed.CheckedAdd(qtySum, lot.Qty.Ticks())
		if err != nil {
			return err
		}
		basisSum, err = fixed.CheckedAdd(basisSum, lot.CostBasisTicks)
		if err != nil {
			return err
		}
	}
	if qtySum != pos.Qty.Ticks() || basisSum != pos.CostBasisTicks {
		return ErrLotMismatch
	}
	return nil
}
