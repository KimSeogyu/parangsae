package ledger

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func (l *Ledger) AccrueIdleCashInterest(annualRateBps fixed.Bps, days int64) error {
	return l.accrueIdleCashInterest(nil, annualRateBps, days)
}

func (l *Ledger) AccrueIdleCashInterestWithMarks(marks map[string]fixed.Price, annualRateBps fixed.Bps, days int64) error {
	return l.accrueIdleCashInterest(marks, annualRateBps, days)
}

func shortEncumbrance(sym string, sp *ShortPosition, marks map[string]fixed.Price) (int64, error) {
	enc := sp.ProceedsBasisTicks
	if marks == nil {
		return enc, nil
	}
	mark, ok := marks[sym]
	if !ok {
		return 0, ErrConservationDrift
	}
	mtm, err := fixed.CalcNotionalCeil(mark, sp.Qty)
	if err != nil {
		return 0, err
	}
	if mtm.Ticks() > enc {
		enc = mtm.Ticks()
	}
	return enc, nil
}

func (l *Ledger) freeCashForInterest(marks map[string]fixed.Price) (int64, error) {
	freeCash := l.Cash.Ticks()
	var buf [heldSymbolsHint]string
	for _, sym := range appendSortedKeys(buf[:0], l.ShortPositions) {
		sp := l.ShortPositions[sym]
		if sp == nil || sp.Qty.IsZero() {
			continue
		}
		enc, err := shortEncumbrance(sym, sp, marks)
		if err != nil {
			return 0, err
		}
		freeCash, err = fixed.CheckedSub(freeCash, enc)
		if err != nil {
			return 0, err
		}
	}
	return freeCash, nil
}

func (l *Ledger) hasPositiveShortEquity(marks map[string]fixed.Price) (bool, error) {
	if marks == nil || len(l.ShortPositions) == 0 {
		return true, nil
	}
	eq, err := l.Equity(marks)
	if err != nil {
		return false, err
	}
	return eq.Ticks() > 0, nil
}

func (l *Ledger) creditInterest(interestTicks int64) error {
	if interestTicks <= 0 {
		return nil
	}
	inc := fixed.NewCash(interestTicks)
	nextCash, err := l.Cash.Add(inc)
	if err != nil {
		return err
	}
	nextInt, err := l.InterestEarned.Add(inc)
	if err != nil {
		return err
	}
	l.Cash = nextCash
	l.InterestEarned = nextInt
	return nil
}

func (l *Ledger) accrueIdleCashInterest(marks map[string]fixed.Price, annualRateBps fixed.Bps, days int64) error {
	if annualRateBps.Int64() < 0 || days < 0 {
		return fixed.ErrNegative
	}
	if annualRateBps.Int64() == 0 || days == 0 || l.Cash.Ticks() <= 0 {
		return nil
	}
	ok, err := l.hasPositiveShortEquity(marks)
	if err != nil || !ok {
		return err
	}
	freeCash, err := l.freeCashForInterest(marks)
	if err != nil || freeCash <= 0 {
		return err
	}
	num, err := fixed.CheckedMul(annualRateBps.Int64(), days)
	if err != nil {
		return err
	}
	denom, err := fixed.CheckedMul(fixed.BpsDenom, 365)
	if err != nil {
		return err
	}
	interestTicks, err := fixed.MulDivFloor(freeCash, num, denom)
	if err != nil {
		return err
	}
	return l.creditInterest(interestTicks)
}
