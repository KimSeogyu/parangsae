package ledger

import (
	"fmt"
	"math/big"

	"parangsae/internal/fixed"
)

func (l *Ledger) sumLongEquity(total int64, marks map[string]fixed.Price) (int64, error) {
	for _, sym := range sortedKeys(l.Positions) {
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
	for _, sym := range sortedKeys(l.ShortPositions) {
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

func (l *Ledger) verifyPending(lhs, cashPlusPending, committed *big.Int) error {
	for i, p := range l.Pending {
		if p.Amount.Ticks() <= 0 {
			return fmt.Errorf("%w: non-positive pending settlement[%d] %d", ErrConservationDrift, i, p.Amount.Ticks())
		}
		amtBig := big.NewInt(p.Amount.Ticks())
		lhs.Add(lhs, amtBig)
		cashPlusPending.Add(cashPlusPending, amtBig)
		committed.Add(committed, amtBig)
	}
	return nil
}

func (l *Ledger) verifyNegativeCash(cashPlusPending, committed *big.Int) error {
	if l.Cash.Ticks() >= 0 {
		return nil
	}
	if len(l.ShortPositions) > 0 {
		return fmt.Errorf("%w: negative settled cash %d with open short positions", ErrConservationDrift, l.Cash.Ticks())
	}
	coveredPending := len(l.Pending) > 0 && cashPlusPending.Sign() >= 0
	bootstrappedPos := !l.hasActivity() && len(l.Positions) > 0 && committed.Sign() >= 0
	if l.InitialCash.Ticks() < 0 || (!coveredPending && !bootstrappedPos) {
		return fmt.Errorf("%w: negative settled cash %d", ErrConservationDrift, l.Cash.Ticks())
	}
	return nil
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
		lotQtySum := new(big.Int)
		lotBasisSum := new(big.Int)
		for _, lot := range pos.Lots {
			if lot.Qty.Ticks() <= 0 || lot.CostBasisTicks < 0 {
				return fmt.Errorf("%w: %w: invalid FIFO lot for %s", ErrConservationDrift, ErrLotMismatch, sym)
			}
			lotQtySum.Add(lotQtySum, big.NewInt(lot.Qty.Ticks()))
			lotBasisSum.Add(lotBasisSum, big.NewInt(lot.CostBasisTicks))
		}
		if lotQtySum.Cmp(big.NewInt(pos.Qty.Ticks())) != 0 || lotBasisSum.Cmp(big.NewInt(pos.CostBasisTicks)) != 0 {
			return fmt.Errorf("%w: %w: FIFO lot sum mismatch for %s", ErrConservationDrift, ErrLotMismatch, sym)
		}
		return nil
	default:
		return fmt.Errorf("%w: %w: %d", ErrConservationDrift, ErrInvalidAccounting, mode)
	}
}

func (l *Ledger) verifyLongPositions(syms []string, marks map[string]fixed.Price, lhs, unrealized *big.Int) error {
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
		lhs.Add(lhs, big.NewInt(val.Ticks()))
		unrealized.Add(unrealized, big.NewInt(val.Ticks()))
		unrealized.Sub(unrealized, big.NewInt(pos.CostBasisTicks))
	}
	return nil
}

func (l *Ledger) verifyShortPositions(marks map[string]fixed.Price, lhs, unrealized *big.Int) error {
	for _, sym := range sortedKeys(l.ShortPositions) {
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
		lhs.Sub(lhs, big.NewInt(val.Ticks()))
		unrealized.Add(unrealized, big.NewInt(sp.ProceedsBasisTicks))
		unrealized.Sub(unrealized, big.NewInt(val.Ticks()))
	}
	return nil
}

func (l *Ledger) conservationRHS(unrealized *big.Int) *big.Int {
	rhs := big.NewInt(l.InitialCash.Ticks())
	rhs.Add(rhs, big.NewInt(l.RealizedPnL.Ticks()))
	rhs.Add(rhs, unrealized)
	rhs.Add(rhs, big.NewInt(l.InterestEarned.Ticks()))
	rhs.Add(rhs, big.NewInt(l.DividendsEarned.Ticks()))
	rhs.Sub(rhs, big.NewInt(l.FeesPaid.Ticks()))
	rhs.Sub(rhs, big.NewInt(l.TaxesPaid.Ticks()))
	rhs.Sub(rhs, big.NewInt(l.BorrowFeesPaid.Ticks()))
	rhs.Sub(rhs, big.NewInt(l.DivCompPaid.Ticks()))
	return rhs
}

func (l *Ledger) VerifyConservation(marks map[string]fixed.Price) error {
	if !validAccounting(l.Accounting) {
		return fmt.Errorf("%w: %w: %d", ErrConservationDrift, ErrInvalidAccounting, l.Accounting)
	}
	lhs := big.NewInt(l.Cash.Ticks())
	cashPlusPending := big.NewInt(l.Cash.Ticks())
	committed := big.NewInt(l.Cash.Ticks())
	if err := l.verifyPending(lhs, cashPlusPending, committed); err != nil {
		return err
	}
	syms := sortedKeys(l.Positions)
	for _, sym := range syms {
		if pos := l.Positions[sym]; pos != nil && pos.CostBasisTicks > 0 {
			committed.Add(committed, big.NewInt(pos.CostBasisTicks))
		}
	}
	if err := l.verifyNegativeCash(cashPlusPending, committed); err != nil {
		return err
	}
	unrealized := big.NewInt(0)
	if err := l.verifyLongPositions(syms, marks, lhs, unrealized); err != nil {
		return err
	}
	if err := l.verifyShortPositions(marks, lhs, unrealized); err != nil {
		return err
	}
	rhs := l.conservationRHS(unrealized)
	if lhs.Cmp(rhs) != 0 {
		diff := new(big.Int).Sub(lhs, rhs)
		return fmt.Errorf("%w: lhs=%s rhs=%s diff=%s ticks", ErrConservationDrift, lhs.String(), rhs.String(), diff.String())
	}
	return nil
}
