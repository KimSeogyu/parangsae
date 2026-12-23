package ledger

import (
	"fmt"
	"math/big"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (l *Ledger) applyShortCashDividendUnchecked(sp *ShortPosition, act CorpAction) error {
	div, err := fixed.CalcNotionalCeil(act.CashPerShare, sp.Qty)
	if err != nil {
		return err
	}
	nextCash, err := fixed.CheckedSub(l.Cash.Ticks(), div.Ticks())
	if err != nil {
		return err
	}
	if nextCash < 0 {
		return ErrInsufficientCash
	}
	nextDC, err := fixed.CheckedAdd(l.DivCompPaid.Ticks(), div.Ticks())
	if err != nil {
		return err
	}
	l.Cash = fixed.NewCash(nextCash)
	l.DivCompPaid = fixed.NewCash(nextDC)
	return nil
}

func (l *Ledger) applyShortDelistUnchecked(sp *ShortPosition, act CorpAction) error {
	payout, err := fixed.CalcNotionalCeil(act.CashPerShare, sp.Qty)
	if err != nil {
		return err
	}
	if err := l.applyShortCILCash(act.Symbol, sp.ProceedsBasisTicks, payout.Ticks()); err != nil {
		return err
	}
	delete(l.ShortPositions, act.Symbol)
	return nil
}

func (l *Ledger) applyShortCILCash(symbol string, basisTicks, cashOutTicks int64) error {
	_ = symbol
	pnl, err := fixed.CheckedSub(basisTicks, cashOutTicks)
	if err != nil {
		return err
	}
	nextCash, err := fixed.CheckedSub(l.Cash.Ticks(), cashOutTicks)
	if err != nil {
		return err
	}
	if nextCash < 0 {
		return ErrInsufficientCash
	}
	nextRealized, err := fixed.CheckedAdd(l.RealizedPnL.Ticks(), pnl)
	if err != nil {
		return err
	}
	l.Cash = fixed.NewCash(nextCash)
	l.RealizedPnL = fixed.NewCash(nextRealized)
	return nil
}

type shortFIFOSplitState struct {
	plan         splitPlan
	remKeep      *big.Int
	cPrev        *big.Int
	prevTicks    *big.Int
	cilBasis     int64
	carryBasis   int64
	keptBasisSum int64
	newLots      []ShortLot
}

func (s *shortFIFOSplitState) splitLotBasis(proceedsBasisTicks int64, take, ui *big.Int) (int64, error) {
	if take.Cmp(ui) >= 0 {
		return proceedsBasisTicks, nil
	}
	kb := new(big.Int).Quo(new(big.Int).Mul(big.NewInt(proceedsBasisTicks), take), ui)
	keptBasis := kb.Int64()
	var err error
	s.cilBasis, err = fixed.CheckedAdd(s.cilBasis, proceedsBasisTicks-keptBasis)
	if err != nil {
		return 0, err
	}
	return keptBasis, nil
}

func (s *shortFIFOSplitState) stepLot(lot ShortLot) error {
	if s.remKeep.Sign() == 0 {
		var err error
		s.cilBasis, err = fixed.CheckedAdd(s.cilBasis, lot.ProceedsBasisTicks)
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
	lotTicks := new(big.Int).Sub(currTicks, s.prevTicks)
	s.cPrev.Set(cCurr)
	s.prevTicks.Set(currTicks)
	if !lotTicks.IsInt64() {
		return fixed.ErrOverflow
	}
	keptBasis, err := s.splitLotBasis(lot.ProceedsBasisTicks, take, ui)
	if err != nil {
		return err
	}
	if lotTicks.Sign() <= 0 {
		s.carryBasis, err = fixed.CheckedAdd(s.carryBasis, keptBasis)
		return err
	}
	lotBasis, err := fixed.CheckedAdd(keptBasis, s.carryBasis)
	if err != nil {
		return err
	}
	s.carryBasis = 0
	lq, err := fixed.NewQty(lotTicks.Int64())
	if err != nil {
		return err
	}
	s.keptBasisSum, err = fixed.CheckedAdd(s.keptBasisSum, lotBasis)
	if err != nil {
		return err
	}
	lot.Qty = lq
	lot.ProceedsBasisTicks = lotBasis
	s.newLots = append(s.newLots, lot)
	return nil
}

func (s *shortFIFOSplitState) finalizeCarry() error {
	if s.carryBasis <= 0 {
		return nil
	}
	if len(s.newLots) == 0 {
		return ErrLotMismatch
	}
	last := &s.newLots[len(s.newLots)-1]
	mergedBasis, err := fixed.CheckedAdd(last.ProceedsBasisTicks, s.carryBasis)
	if err != nil {
		return err
	}
	last.ProceedsBasisTicks = mergedBasis
	s.keptBasisSum, err = fixed.CheckedAdd(s.keptBasisSum, s.carryBasis)
	return err
}

func (l *Ledger) applyShortSplitUnchecked(sp *ShortPosition, act CorpAction) error {
	if err := verifyShortLotsMatchPosition(sp); err != nil {
		return err
	}
	if act.Num == act.Den {
		return nil
	}
	plan, err := computeSplitPlan(sp.Qty.Ticks(), act)
	if err != nil {
		return err
	}
	if plan.wBig.Sign() == 0 {
		if err := l.applyShortCILCash(act.Symbol, sp.ProceedsBasisTicks, plan.cilCashTicks); err != nil {
			return err
		}
		delete(l.ShortPositions, act.Symbol)
		return nil
	}
	state := shortFIFOSplitState{
		plan:      plan,
		remKeep:   new(big.Int).Sub(plan.uTotal, plan.rBig),
		cPrev:     big.NewInt(0),
		prevTicks: big.NewInt(0),
	}
	for _, lot := range sp.Lots {
		if err := state.stepLot(lot); err != nil {
			return err
		}
	}
	if err := state.finalizeCarry(); err != nil {
		return err
	}
	if plan.cilCashTicks > 0 || state.cilBasis != 0 {
		if err := l.applyShortCILCash(act.Symbol, state.cilBasis, plan.cilCashTicks); err != nil {
			return err
		}
	}
	sp.Qty = plan.nextQty
	sp.ProceedsBasisTicks = state.keptBasisSum
	sp.Lots = state.newLots
	return nil
}

func (l *Ledger) applyShortCorpActionUnchecked(sp *ShortPosition, act CorpAction) error {
	switch act.Kind {
	case CorpCashDividend:
		return l.applyShortCashDividendUnchecked(sp, act)
	case CorpDelist:
		return l.applyShortDelistUnchecked(sp, act)
	case CorpSplit:
		return l.applyShortSplitUnchecked(sp, act)
	case CorpRightsEntitlement:
		return fmt.Errorf("%w: %w", ErrShortCorpActionConflict, ErrShortRightsConflict)
	default:
		return ErrInvalidAction
	}
}

func (l *Ledger) ShortLiability(marks map[string]fixed.Price) (fixed.Cash, error) {
	var total int64
	for sym, sp := range l.ShortPositions {
		if sp == nil || sp.Qty.IsZero() {
			continue
		}
		mark, ok := marks[sym]
		if !ok {
			return fixed.Cash{}, ErrConservationDrift
		}
		val, err := fixed.CalcNotional(mark, sp.Qty)
		if err != nil {
			return fixed.Cash{}, err
		}
		total, err = fixed.CheckedAdd(total, val.Ticks())
		if err != nil {
			return fixed.Cash{}, err
		}
	}
	return fixed.NewCash(total), nil
}

func (l *Ledger) ShortCollateralRequired(marks map[string]fixed.Price, collateralBps fixed.Bps) (fixed.Cash, error) {
	if collateralBps.Int64() < 0 {
		return fixed.Cash{}, fixed.ErrNegative
	}
	liab, err := l.ShortLiability(marks)
	if err != nil {
		return fixed.Cash{}, err
	}
	if liab.Ticks() == 0 || collateralBps.Int64() == 0 {
		return fixed.Cash{}, nil
	}
	req, err := fixed.MulDivCeil(liab.Ticks(), collateralBps.Int64(), fixed.BpsDenom)
	if err != nil {
		return fixed.Cash{}, err
	}
	return fixed.NewCash(req), nil
}

func (l *Ledger) ExpiredShortQty(symbol string, asOf timeline.Date) (fixed.Qty, error) {
	sp := l.ShortPositions[symbol]
	if sp == nil || sp.Qty.IsZero() {
		return fixed.Qty{}, nil
	}
	var expired int64
	for _, lot := range sp.Lots {
		if !lot.MaturityDate.IsZero() && !lot.MaturityDate.After(asOf) {
			var err error
			expired, err = fixed.CheckedAdd(expired, lot.Qty.Ticks())
			if err != nil {
				return fixed.Qty{}, err
			}
		}
	}
	if expired == 0 {
		return fixed.Qty{}, nil
	}
	return fixed.NewQty(expired)
}
