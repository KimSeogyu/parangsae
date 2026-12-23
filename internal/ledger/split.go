package ledger

import (
	"math/big"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type splitPlan struct {
	bigS         *big.Int
	bigD         *big.Int
	bigNum       *big.Int
	uTotal       *big.Int
	wBig         *big.Int
	rBig         *big.Int
	cilCashTicks int64
	nextQty      fixed.Qty
}

func computeSplitPlan(qtyTicks int64, act CorpAction) (splitPlan, error) {
	bigS := big.NewInt(fixed.Scale)
	bigD := new(big.Int).Mul(bigS, big.NewInt(act.Den))
	bigNum := big.NewInt(act.Num)
	uTotal := new(big.Int).Mul(big.NewInt(qtyTicks), bigNum)
	wBig := new(big.Int)
	rBig := new(big.Int)
	wBig.QuoRem(uTotal, bigD, rBig)
	if rBig.Sign() > 0 && act.CashPerShare.Ticks() <= 0 {
		return splitPlan{}, ErrInvalidAction
	}
	var cilCashTicks int64
	if rBig.Sign() > 0 {
		cilNum := new(big.Int).Mul(big.NewInt(act.CashPerShare.Ticks()), rBig)
		cilBig := new(big.Int).Quo(cilNum, bigD)
		if !cilBig.IsInt64() {
			return splitPlan{}, fixed.ErrOverflow
		}
		cilCashTicks = cilBig.Int64()
	}
	plan := splitPlan{
		bigS:         bigS,
		bigD:         bigD,
		bigNum:       bigNum,
		uTotal:       uTotal,
		wBig:         wBig,
		rBig:         rBig,
		cilCashTicks: cilCashTicks,
	}
	if wBig.Sign() == 0 {
		return plan, nil
	}
	if !wBig.IsInt64() {
		return splitPlan{}, fixed.ErrOverflow
	}
	wholeQtyTicks, err := fixed.CheckedMul(wBig.Int64(), fixed.Scale)
	if err != nil {
		return splitPlan{}, err
	}
	nextQty, err := fixed.NewQty(wholeQtyTicks)
	if err != nil {
		return splitPlan{}, err
	}
	plan.nextQty = nextQty
	return plan, nil
}

func (l *Ledger) applySplitAllCIL(symbol string, costBasisTicks, cilCashTicks int64) error {
	pnl, err := fixed.CheckedSub(cilCashTicks, costBasisTicks)
	if err != nil {
		return err
	}
	nextCash, err := fixed.CheckedAdd(l.Cash.Ticks(), cilCashTicks)
	if err != nil {
		return err
	}
	nextRealized, err := fixed.CheckedAdd(l.RealizedPnL.Ticks(), pnl)
	if err != nil {
		return err
	}
	l.Cash = fixed.NewCash(nextCash)
	l.RealizedPnL = fixed.NewCash(nextRealized)
	delete(l.Positions, symbol)
	return nil
}

func computeSplitAvgCostCIL(pos *Position, plan splitPlan) (int64, error) {
	pos.Lots = nil
	if plan.rBig.Sign() <= 0 || pos.CostBasisTicks <= 0 {
		return 0, nil
	}
	cbBig := new(big.Int).Mul(big.NewInt(pos.CostBasisTicks), plan.rBig)
	cbBig.Quo(cbBig, plan.uTotal)
	if !cbBig.IsInt64() {
		return 0, fixed.ErrOverflow
	}
	return cbBig.Int64(), nil
}

type fifoSplitState struct {
	plan       splitPlan
	remKeep    *big.Int
	cPrev      *big.Int
	prevTicks  *big.Int
	cilBasis   int64
	carryBasis int64
	newLots    []TaxLot
}

func (s *fifoSplitState) stepLot(lot TaxLot) error {
	if s.remKeep.Sign() == 0 {
		var err error
		s.cilBasis, err = fixed.CheckedAdd(s.cilBasis, lot.CostBasisTicks)
		return err
	}
	ui := new(big.Int).Mul(big.NewInt(lot.Qty.Ticks()), s.plan.bigNum)
	take := new(big.Int).Set(ui)
	if take.Cmp(s.remKeep) > 0 {
		take.Set(s.remKeep)
	}
	s.remKeep.Sub(s.remKeep, take)

	cCurr := new(big.Int).Add(s.cPrev, take)
	currTicks := new(big.Int).Mul(new(big.Int).Quo(cCurr, s.plan.bigD), s.plan.bigS)
	lotTicksBig := new(big.Int).Sub(currTicks, s.prevTicks)
	s.cPrev = cCurr
	s.prevTicks = currTicks
	if !lotTicksBig.IsInt64() {
		return fixed.ErrOverflow
	}
	lotQtyTicks := lotTicksBig.Int64()

	keepB, err := s.splitLotBasis(lot.CostBasisTicks, take, ui)
	if err != nil {
		return err
	}
	if lotQtyTicks == 0 {
		s.carryBasis, err = fixed.CheckedAdd(s.carryBasis, keepB)
		return err
	}
	return s.appendKeptLot(lot, lotQtyTicks, keepB)
}

func (s *fifoSplitState) splitLotBasis(costBasisTicks int64, take, ui *big.Int) (int64, error) {
	if take.Cmp(ui) >= 0 {
		return costBasisTicks, nil
	}
	kbBig := new(big.Int).Mul(big.NewInt(costBasisTicks), take)
	kbBig.Quo(kbBig, ui)
	keepB := kbBig.Int64()
	var err error
	s.cilBasis, err = fixed.CheckedAdd(s.cilBasis, costBasisTicks-keepB)
	if err != nil {
		return 0, err
	}
	return keepB, nil
}

func (s *fifoSplitState) appendKeptLot(lot TaxLot, lotQtyTicks, keepB int64) error {
	lotBasis, err := fixed.CheckedAdd(keepB, s.carryBasis)
	if err != nil {
		return err
	}
	s.carryBasis = 0
	lotQty, err := fixed.NewQty(lotQtyTicks)
	if err != nil {
		return err
	}
	cpPrice, err := splitLotCostPrice(lotBasis, lotQtyTicks)
	if err != nil {
		return err
	}
	s.newLots = append(s.newLots, TaxLot{
		Qty:            lotQty,
		CostPrice:      cpPrice,
		CostBasisTicks: lotBasis,
		AcquiredDate:   lot.AcquiredDate,
	})
	return nil
}

func mergeCarryIntoLastLot(newLots []TaxLot, carryBasis int64) error {
	if carryBasis <= 0 {
		return nil
	}
	if len(newLots) == 0 {
		return ErrLotMismatch
	}
	last := &newLots[len(newLots)-1]
	mergedBasis, err := fixed.CheckedAdd(last.CostBasisTicks, carryBasis)
	if err != nil {
		return err
	}
	cpPrice, err := splitLotCostPrice(mergedBasis, last.Qty.Ticks())
	if err != nil {
		return err
	}
	last.CostBasisTicks = mergedBasis
	last.CostPrice = cpPrice
	return nil
}

func splitFIFOLots(lots []TaxLot, plan splitPlan) ([]TaxLot, int64, error) {
	uKeep := new(big.Int).Sub(plan.uTotal, plan.rBig)
	state := fifoSplitState{
		plan:      plan,
		remKeep:   new(big.Int).Set(uKeep),
		cPrev:     big.NewInt(0),
		prevTicks: big.NewInt(0),
	}
	for _, lot := range lots {
		if err := state.stepLot(lot); err != nil {
			return nil, 0, err
		}
	}
	if err := mergeCarryIntoLastLot(state.newLots, state.carryBasis); err != nil {
		return nil, 0, err
	}
	return state.newLots, state.cilBasis, nil
}

func (l *Ledger) applyLongCILCash(cilCashTicks, cilBasis int64) error {
	pnl, err := fixed.CheckedSub(cilCashTicks, cilBasis)
	if err != nil {
		return err
	}
	nextCash, err := fixed.CheckedAdd(l.Cash.Ticks(), cilCashTicks)
	if err != nil {
		return err
	}
	nextRealized, err := fixed.CheckedAdd(l.RealizedPnL.Ticks(), pnl)
	if err != nil {
		return err
	}
	l.Cash = fixed.NewCash(nextCash)
	l.RealizedPnL = fixed.NewCash(nextRealized)
	return nil
}

func (l *Ledger) validateSplitPreconditions(pos *Position) error {
	if pos.CostBasisTicks < 0 {
		return ErrConservationDrift
	}
	if l.Accounting == AccountingFIFO {
		return verifyFIFOLotsMatchPosition(pos)
	}
	if l.Accounting != AccountingAvgCost {
		return ErrInvalidAccounting
	}
	return nil
}

func (l *Ledger) applySplitLots(pos *Position, plan splitPlan) (int64, error) {
	if l.Accounting == AccountingAvgCost {
		return computeSplitAvgCostCIL(pos, plan)
	}
	newLots, cilBasis, err := splitFIFOLots(pos.Lots, plan)
	if err != nil {
		return 0, err
	}
	pos.Lots = newLots
	return cilBasis, nil
}

func (l *Ledger) applySplitUnchecked(pos *Position, act CorpAction) error {
	if err := l.validateSplitPreconditions(pos); err != nil {
		return err
	}
	if act.Num == act.Den {
		return nil
	}
	plan, err := computeSplitPlan(pos.Qty.Ticks(), act)
	if err != nil {
		return err
	}
	if plan.wBig.Sign() == 0 {
		return l.applySplitAllCIL(act.Symbol, pos.CostBasisTicks, plan.cilCashTicks)
	}
	cilBasis, err := l.applySplitLots(pos, plan)
	if err != nil {
		return err
	}
	if plan.rBig.Sign() > 0 {
		if err := l.applyLongCILCash(plan.cilCashTicks, cilBasis); err != nil {
			return err
		}
	}
	nextBasis, err := fixed.CheckedSub(pos.CostBasisTicks, cilBasis)
	if err != nil {
		return err
	}
	pos.Qty = plan.nextQty
	pos.CostBasisTicks = nextBasis
	return nil
}
