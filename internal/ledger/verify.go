package ledger

import (
	"fmt"
	"math/big"

	"github.com/KimSeogyu/parangsae/internal/fixed"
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

func (l *Ledger) verifyPending(c *ConservationCheck) error {
	for i, p := range l.Pending {
		if p.Amount.Ticks() <= 0 {
			return fmt.Errorf("%w: non-positive pending settlement[%d] %d", ErrConservationDrift, i, p.Amount.Ticks())
		}
		c.add(&c.lhs, p.Amount.Ticks())
		c.add(&c.cashPlusPending, p.Amount.Ticks())
		c.add(&c.committed, p.Amount.Ticks())
	}
	return nil
}

func (l *Ledger) verifyNegativeCash(c *ConservationCheck) error {
	if l.Cash.Ticks() >= 0 {
		return nil
	}
	if len(l.ShortPositions) > 0 {
		return fmt.Errorf("%w: negative settled cash %d with open short positions", ErrConservationDrift, l.Cash.Ticks())
	}
	coveredPending := len(l.Pending) > 0 && c.cashPlusPending.Sign() >= 0
	bootstrappedPos := !l.hasActivity() && len(l.Positions) > 0 && c.committed.Sign() >= 0
	if l.InitialCash.Ticks() < 0 || (!coveredPending && !bootstrappedPos) {
		return fmt.Errorf("%w: negative settled cash %d", ErrConservationDrift, l.Cash.Ticks())
	}
	return nil
}

func drainTicks(left, part int64) int64 {
	if left < 0 {
		return left
	}
	return left - part
}

func verifyLongPositionLots(sym string, pos *Position, mode LotAccounting) error {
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
		qtyLeft, basisLeft := pos.Qty.Ticks(), pos.CostBasisTicks
		for _, lot := range pos.Lots {
			if lot.Qty.Ticks() <= 0 || lot.CostBasisTicks < 0 {
				return fmt.Errorf("%w: %w: invalid FIFO lot for %s", ErrConservationDrift, ErrLotMismatch, sym)
			}
			qtyLeft, basisLeft = drainTicks(qtyLeft, lot.Qty.Ticks()), drainTicks(basisLeft, lot.CostBasisTicks)
		}
		if qtyLeft != 0 || basisLeft != 0 {
			return fmt.Errorf("%w: %w: FIFO lot sum mismatch for %s", ErrConservationDrift, ErrLotMismatch, sym)
		}
		return nil
	default:
		return fmt.Errorf("%w: %w: %d", ErrConservationDrift, ErrInvalidAccounting, mode)
	}
}

func (l *Ledger) verifyLongPositions(syms []string, marks map[string]fixed.Price, c *ConservationCheck) error {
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
		if err := verifyLongPositionLots(sym, pos, l.Accounting); err != nil {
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
		c.add(&c.lhs, val.Ticks())
		c.add(&c.unrealized, val.Ticks())
		c.sub(&c.unrealized, pos.CostBasisTicks)
	}
	return nil
}

func (l *Ledger) verifyShortPositions(marks map[string]fixed.Price, c *ConservationCheck) error {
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
		c.sub(&c.lhs, val.Ticks())
		c.add(&c.unrealized, sp.ProceedsBasisTicks)
		c.sub(&c.unrealized, val.Ticks())
	}
	return nil
}

func (l *Ledger) sumConservationRHS(c *ConservationCheck) {
	c.rhs.SetInt64(l.InitialCash.Ticks())
	c.add(&c.rhs, l.RealizedPnL.Ticks())
	c.rhs.Add(&c.rhs, &c.unrealized)
	c.add(&c.rhs, l.InterestEarned.Ticks())
	c.add(&c.rhs, l.DividendsEarned.Ticks())
	c.sub(&c.rhs, l.FeesPaid.Ticks())
	c.sub(&c.rhs, l.TaxesPaid.Ticks())
	c.sub(&c.rhs, l.BorrowFeesPaid.Ticks())
	c.sub(&c.rhs, l.DivCompPaid.Ticks())
}

func (c *ConservationCheck) Verify(l *Ledger, marks map[string]fixed.Price) error {
	if !validAccounting(l.Accounting) {
		return fmt.Errorf("%w: %w: %d", ErrConservationDrift, ErrInvalidAccounting, l.Accounting)
	}
	c.unrealized.SetInt64(0)
	c.lhs.SetInt64(l.Cash.Ticks())
	c.cashPlusPending.SetInt64(l.Cash.Ticks())
	c.committed.SetInt64(l.Cash.Ticks())
	if err := l.verifyPending(c); err != nil {
		return err
	}
	var buf [heldSymbolsHint]string
	syms := appendSortedKeys(buf[:0], l.Positions)
	for _, sym := range syms {
		if pos := l.Positions[sym]; pos != nil && pos.CostBasisTicks > 0 {
			c.add(&c.committed, pos.CostBasisTicks)
		}
	}
	if err := l.verifyNegativeCash(c); err != nil {
		return err
	}
	if err := l.verifyLongPositions(syms, marks, c); err != nil {
		return err
	}
	if err := l.verifyShortPositions(marks, c); err != nil {
		return err
	}
	l.sumConservationRHS(c)
	if c.lhs.Cmp(&c.rhs) != 0 {
		diff := new(big.Int).Sub(&c.lhs, &c.rhs)
		return fmt.Errorf("%w: lhs=%s rhs=%s diff=%s ticks", ErrConservationDrift, c.lhs.String(), c.rhs.String(), diff.String())
	}
	return nil
}
