package ledger

import (
	"fmt"
	"math/big"

	"parangsae/internal/fixed"
)

func (l *Ledger) sumLongEquity(total int64, marks map[string]fixed.Price) (int64, error) {
	var buf [heldSymbolsHint]string
	for _, sym := range appendSortedKeys(buf[:0], l.Positions) {
		pos := l.Positions[sym]
		mark, ok := marks[sym]
		if !ok {
			return 0, fmt.Errorf("missing mark for %s", sym)
		}
		val, err := fixed.CalcNotional(mark, pos.Qty)
		if err != nil {
			return 0, err
		}
		total, err = fixed.CheckedAdd(total, val.Ticks())
		if err != nil {
			return 0, err
		}
	}
	return total, nil
}

func (l *Ledger) subShortEquity(total int64, marks map[string]fixed.Price) (int64, error) {
	var buf [heldSymbolsHint]string
	for _, sym := range appendSortedKeys(buf[:0], l.ShortPositions) {
		sp := l.ShortPositions[sym]
		if sp == nil || sp.Qty.IsZero() {
			continue
		}
		mark, ok := marks[sym]
		if !ok {
			return 0, fmt.Errorf("missing mark for short %s", sym)
		}
		val, err := fixed.CalcNotional(mark, sp.Qty)
		if err != nil {
			return 0, err
		}
		total, err = fixed.CheckedSub(total, val.Ticks())
		if err != nil {
			return 0, err
		}
	}
	return total, nil
}

func (l *Ledger) Equity(marks map[string]fixed.Price) (fixed.Cash, error) {
	pending, err := l.PendingCash()
	if err != nil {
		return fixed.Cash{}, err
	}
	total, err := fixed.CheckedAdd(l.Cash.Ticks(), pending.Ticks())
	if err != nil {
		return fixed.Cash{}, err
	}
	total, err = l.sumLongEquity(total, marks)
	if err != nil {
		return fixed.Cash{}, err
	}
	total, err = l.subShortEquity(total, marks)
	if err != nil {
		return fixed.Cash{}, err
	}
	return fixed.NewCash(total), nil
}

func (l *Ledger) hasActivity() bool {
	return l.RealizedPnL.Ticks() != 0 ||
		l.FeesPaid.Ticks() != 0 ||
		l.TaxesPaid.Ticks() != 0 ||
		l.BorrowFeesPaid.Ticks() != 0 ||
		l.DivCompPaid.Ticks() != 0 ||
		l.InterestEarned.Ticks() != 0 ||
		l.DividendsEarned.Ticks() != 0
}

func (l *Ledger) verifyPending(s *conservationSums) error {
	for i, p := range l.Pending {
		if p.Amount.Ticks() <= 0 {
			return fmt.Errorf("%w: non-positive pending settlement[%d] %d", ErrConservationDrift, i, p.Amount.Ticks())
		}
		s.add(&s.lhs, p.Amount.Ticks())
		s.add(&s.cashPlusPending, p.Amount.Ticks())
		s.add(&s.committed, p.Amount.Ticks())
	}
	return nil
}

func (l *Ledger) verifyNegativeCash(s *conservationSums) error {
	if l.Cash.Ticks() >= 0 {
		return nil
	}
	if len(l.ShortPositions) > 0 {
		return fmt.Errorf("%w: negative settled cash %d with open short positions", ErrConservationDrift, l.Cash.Ticks())
	}
	coveredPending := len(l.Pending) > 0 && s.cashPlusPending.Sign() >= 0
	bootstrappedPos := !l.hasActivity() && len(l.Positions) > 0 && s.committed.Sign() >= 0
	if l.InitialCash.Ticks() < 0 || (!coveredPending && !bootstrappedPos) {
		return fmt.Errorf("%w: negative settled cash %d", ErrConservationDrift, l.Cash.Ticks())
	}
	return nil
}

func (s *conservationSums) verifyLongPositionLots(sym string, pos *Position, mode LotAccounting) error {
	switch mode {
	case AccountingAvgCost:
		if len(pos.Lots) != 0 {
			return fmt.Errorf("%w: %w: unexpected lots in avg-cost position %s", ErrConservationDrift, ErrLotMismatch, sym)
		}
		return nil
	case AccountingFIFO:
		if len(pos.Lots) == 0 {
			return fmt.Errorf("%w: %w: empty FIFO lots for %s", ErrConservationDrift, ErrLotMismatch, sym)
		}
		s.lotQty.SetInt64(0)
		s.lotBasis.SetInt64(0)
		for _, lot := range pos.Lots {
			if lot.Qty.Ticks() <= 0 || lot.CostBasisTicks < 0 {
				return fmt.Errorf("%w: %w: invalid FIFO lot for %s", ErrConservationDrift, ErrLotMismatch, sym)
			}
			s.add(&s.lotQty, lot.Qty.Ticks())
			s.add(&s.lotBasis, lot.CostBasisTicks)
		}
		if !s.equals(&s.lotQty, pos.Qty.Ticks()) || !s.equals(&s.lotBasis, pos.CostBasisTicks) {
			return fmt.Errorf("%w: %w: FIFO lot sum mismatch for %s", ErrConservationDrift, ErrLotMismatch, sym)
		}
		return nil
	default:
		return fmt.Errorf("%w: %w: %d", ErrConservationDrift, ErrInvalidAccounting, mode)
	}
}

func (l *Ledger) verifyLongPositions(syms []string, marks map[string]fixed.Price, s *conservationSums) error {
	for _, sym := range syms {
		pos := l.Positions[sym]
		if pos == nil || pos.Qty.Ticks() <= 0 {
			return fmt.Errorf("%w: non-positive position qty for %s", ErrConservationDrift, sym)
		}
		if pos.CostBasisTicks < 0 {
			return fmt.Errorf("%w: negative cost basis for %s", ErrConservationDrift, sym)
		}
		if pos.LockedQty.Ticks() < 0 || pos.LockedQty.Ticks() > pos.Qty.Ticks() {
			return fmt.Errorf("%w: invalid locked qty %d for %s (qty=%d)", ErrConservationDrift, pos.LockedQty.Ticks(), sym, pos.Qty.Ticks())
		}
		if err := s.verifyLongPositionLots(sym, pos, l.Accounting); err != nil {
			return err
		}
		mark, ok := marks[sym]
		if !ok {
			return fmt.Errorf("%w: missing mark for %s", ErrConservationDrift, sym)
		}
		val, err := fixed.CalcNotional(mark, pos.Qty)
		if err != nil {
			return err
		}
		s.add(&s.lhs, val.Ticks())
		s.add(&s.unrealized, val.Ticks())
		s.sub(&s.unrealized, pos.CostBasisTicks)
	}
	return nil
}

func (l *Ledger) verifyShortPositions(marks map[string]fixed.Price, s *conservationSums) error {
	var buf [heldSymbolsHint]string
	for _, sym := range appendSortedKeys(buf[:0], l.ShortPositions) {
		sp := l.ShortPositions[sym]
		if sp == nil || sp.Qty.Ticks() <= 0 {
			return fmt.Errorf("%w: non-positive short position qty for %s", ErrConservationDrift, sym)
		}
		if lp := l.Positions[sym]; lp != nil && !lp.Qty.IsZero() {
			return fmt.Errorf("%w: simultaneous long and short position for %s", ErrConservationDrift, sym)
		}
		if err := verifyShortLotsMatchPosition(sp); err != nil {
			return fmt.Errorf("%w: %w: short lots mismatch for %s", ErrConservationDrift, err, sym)
		}
		mark, ok := marks[sym]
		if !ok {
			return fmt.Errorf("%w: missing mark for short %s", ErrConservationDrift, sym)
		}
		val, err := fixed.CalcNotional(mark, sp.Qty)
		if err != nil {
			return err
		}
		s.sub(&s.lhs, val.Ticks())
		s.add(&s.unrealized, sp.ProceedsBasisTicks)
		s.sub(&s.unrealized, val.Ticks())
	}
	return nil
}

func (l *Ledger) sumConservationRHS(s *conservationSums) {
	s.rhs.SetInt64(l.InitialCash.Ticks())
	s.add(&s.rhs, l.RealizedPnL.Ticks())
	s.rhs.Add(&s.rhs, &s.unrealized)
	s.add(&s.rhs, l.InterestEarned.Ticks())
	s.add(&s.rhs, l.DividendsEarned.Ticks())
	s.sub(&s.rhs, l.FeesPaid.Ticks())
	s.sub(&s.rhs, l.TaxesPaid.Ticks())
	s.sub(&s.rhs, l.BorrowFeesPaid.Ticks())
	s.sub(&s.rhs, l.DivCompPaid.Ticks())
}

func (l *Ledger) VerifyConservation(marks map[string]fixed.Price) error {
	if !validAccounting(l.Accounting) {
		return fmt.Errorf("%w: %w: %d", ErrConservationDrift, ErrInvalidAccounting, l.Accounting)
	}
	s := newConservationSums()
	s.lhs.SetInt64(l.Cash.Ticks())
	s.cashPlusPending.SetInt64(l.Cash.Ticks())
	s.committed.SetInt64(l.Cash.Ticks())
	if err := l.verifyPending(s); err != nil {
		return err
	}
	var buf [heldSymbolsHint]string
	syms := appendSortedKeys(buf[:0], l.Positions)
	for _, sym := range syms {
		if pos := l.Positions[sym]; pos != nil && pos.CostBasisTicks > 0 {
			s.add(&s.committed, pos.CostBasisTicks)
		}
	}
	if err := l.verifyNegativeCash(s); err != nil {
		return err
	}
	if err := l.verifyLongPositions(syms, marks, s); err != nil {
		return err
	}
	if err := l.verifyShortPositions(marks, s); err != nil {
		return err
	}
	l.sumConservationRHS(s)
	if s.lhs.Cmp(&s.rhs) != 0 {
		diff := new(big.Int).Sub(&s.lhs, &s.rhs)
		return fmt.Errorf("%w: lhs=%s rhs=%s diff=%s ticks", ErrConservationDrift, s.lhs.String(), s.rhs.String(), diff.String())
	}
	return nil
}
