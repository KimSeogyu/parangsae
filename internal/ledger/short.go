package ledger

import (
	"errors"
	"fmt"
	"math/big"
	"sort"

	"parangsae/internal/fixed"
	"parangsae/internal/timeline"
)

var (
	ErrLocateRequired       = errors.New("ledger: short sale requires non-empty NSDS locate_id")
	ErrInvalidShortMaturity = errors.New("ledger: short maturity days must be in [1, 365]")
	ErrInsufficientMargin   = errors.New("ledger: equity below required short collateral ratio")
	ErrShortRightsConflict  = errors.New("ledger: short position active across rights entitlement")
)

type ShortLot struct {
	Qty                fixed.Qty
	OpenPrice          fixed.Price
	ProceedsBasisTicks int64
	OpenDate           timeline.Date
	MaturityDate       timeline.Date
	BorrowFeeBps       fixed.Bps
	LocateID           string
}

type ShortPosition struct {
	Symbol             string
	Qty                fixed.Qty
	Lots               []ShortLot
	ProceedsBasisTicks int64
}

func cloneShortPositions(src map[string]*ShortPosition) map[string]*ShortPosition {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]*ShortPosition, len(src))
	for sym, sp := range src {
		if sp == nil {
			continue
		}
		var lots []ShortLot
		if len(sp.Lots) > 0 {
			lots = make([]ShortLot, len(sp.Lots))
			copy(lots, sp.Lots)
		}
		out[sym] = &ShortPosition{
			Symbol:             sp.Symbol,
			Qty:                sp.Qty,
			Lots:               lots,
			ProceedsBasisTicks: sp.ProceedsBasisTicks,
		}
	}
	return out
}

func verifyShortLotsMatchPosition(sp *ShortPosition) error {
	if sp == nil || sp.Qty.Ticks() <= 0 || sp.ProceedsBasisTicks < 0 || len(sp.Lots) == 0 {
		return ErrLotMismatch
	}
	var qtySum, basisSum int64
	for _, lot := range sp.Lots {
		if lot.Qty.Ticks() <= 0 || lot.ProceedsBasisTicks < 0 {
			return ErrLotMismatch
		}
		var err error
		qtySum, err = fixed.CheckedAdd(qtySum, lot.Qty.Ticks())
		if err != nil {
			return err
		}
		basisSum, err = fixed.CheckedAdd(basisSum, lot.ProceedsBasisTicks)
		if err != nil {
			return err
		}
	}
	if qtySum != sp.Qty.Ticks() || basisSum != sp.ProceedsBasisTicks {
		return ErrLotMismatch
	}
	return nil
}

func (l *Ledger) applyShortOpenUnchecked(ev FillEvent, qty fixed.Qty, notionalTicks int64) error {
	if ev.LocateID == "" {
		return ErrLocateRequired
	}
	if ev.MaturityDays < 1 || ev.MaturityDays > 365 {
		return ErrInvalidShortMaturity
	}
	if ev.BorrowFeeBps.Int64() < 0 {
		return fixed.ErrNegative
	}
	if l.ShortPositions == nil {
		l.ShortPositions = make(map[string]*ShortPosition)
	}
	sp := l.ShortPositions[ev.Symbol]
	if sp == nil {
		sp = &ShortPosition{Symbol: ev.Symbol}
		l.ShortPositions[ev.Symbol] = sp
	}
	nextQtyTicks, err := fixed.CheckedAdd(sp.Qty.Ticks(), qty.Ticks())
	if err != nil {
		return err
	}
	nextQty, err := fixed.NewQty(nextQtyTicks)
	if err != nil {
		return err
	}
	nextBasis, err := fixed.CheckedAdd(sp.ProceedsBasisTicks, notionalTicks)
	if err != nil {
		return err
	}
	sp.Qty = nextQty
	sp.ProceedsBasisTicks = nextBasis
	sp.Lots = append(sp.Lots, ShortLot{
		Qty:                qty,
		OpenPrice:          ev.Price,
		ProceedsBasisTicks: notionalTicks,
		OpenDate:           ev.Date,
		MaturityDate:       ev.Date.AddDays(ev.MaturityDays),
		BorrowFeeBps:       ev.BorrowFeeBps,
		LocateID:           ev.LocateID,
	})
	return nil
}

func consumeShortLotsFIFO(sp *ShortPosition, coverQty fixed.Qty) (int64, error) {
	if err := verifyShortLotsMatchPosition(sp); err != nil {
		return 0, err
	}
	remQtyTicks, err := fixed.CheckedSub(sp.Qty.Ticks(), coverQty.Ticks())
	if err != nil {
		return 0, err
	}
	toCover := coverQty.Ticks()
	var basisRemoved int64
	var newLots []ShortLot
	for i := 0; i < len(sp.Lots); i++ {
		lot := sp.Lots[i]
		if toCover == 0 {
			newLots = append(newLots, lot)
			continue
		}
		if lot.Qty.Ticks() <= toCover {
			basisRemoved, err = fixed.CheckedAdd(basisRemoved, lot.ProceedsBasisTicks)
			if err != nil {
				return 0, err
			}
			toCover -= lot.Qty.Ticks()
		} else {
			partBasis, err := fixed.MulDivFloor(lot.ProceedsBasisTicks, toCover, lot.Qty.Ticks())
			if err != nil {
				return 0, err
			}
			remBasis, err := fixed.CheckedSub(lot.ProceedsBasisTicks, partBasis)
			if err != nil {
				return 0, err
			}
			basisRemoved, err = fixed.CheckedAdd(basisRemoved, partBasis)
			if err != nil {
				return 0, err
			}
			leftQty, err := fixed.NewQty(lot.Qty.Ticks() - toCover)
			if err != nil {
				return 0, err
			}
			lot.Qty = leftQty
			lot.ProceedsBasisTicks = remBasis
			newLots = append(newLots, lot)
			toCover = 0
		}
	}
	if toCover != 0 {
		return 0, ErrInsufficientShares
	}
	nextBasis, err := fixed.CheckedSub(sp.ProceedsBasisTicks, basisRemoved)
	if err != nil {
		return 0, err
	}
	nextQty, err := fixed.NewQty(remQtyTicks)
	if err != nil {
		return 0, err
	}
	sp.Qty = nextQty
	sp.ProceedsBasisTicks = nextBasis
	sp.Lots = newLots
	return basisRemoved, nil
}

func (l *Ledger) AccrueShortBorrowFees(marks map[string]fixed.Price, days int64) error {
	if days < 0 {
		return fixed.ErrNegative
	}
	if days == 0 || len(l.ShortPositions) == 0 {
		return nil
	}
	snap := l.Clone()
	denom, err := fixed.CheckedMul(fixed.BpsDenom, 365)
	if err != nil {
		return err
	}
	syms := make([]string, 0, len(l.ShortPositions))
	for sym := range l.ShortPositions {
		syms = append(syms, sym)
	}
	sort.Strings(syms)
	for _, sym := range syms {
		sp := l.ShortPositions[sym]
		if sp == nil || sp.Qty.IsZero() {
			continue
		}
		mark, ok := marks[sym]
		if !ok {
			l.restoreFrom(snap)
			return ErrConservationDrift
		}
		if mark.IsZero() {
			continue
		}
		for _, lot := range sp.Lots {
			if lot.BorrowFeeBps.Int64() <= 0 {
				continue
			}
			notional, err := fixed.CalcNotionalCeil(mark, lot.Qty)
			if err != nil {
				l.restoreFrom(snap)
				return err
			}
			num, err := fixed.CheckedMul(lot.BorrowFeeBps.Int64(), days)
			if err != nil {
				l.restoreFrom(snap)
				return err
			}
			feeTicks, err := fixed.MulDivCeil(notional.Ticks(), num, denom)
			if err != nil {
				l.restoreFrom(snap)
				return err
			}
			if feeTicks <= 0 {
				continue
			}
			nextCash, err := fixed.CheckedSub(l.Cash.Ticks(), feeTicks)
			if err != nil {
				l.restoreFrom(snap)
				return err
			}
			if nextCash < 0 {
				l.restoreFrom(snap)
				return ErrInsufficientCash
			}
			nextBorrow, err := fixed.CheckedAdd(l.BorrowFeesPaid.Ticks(), feeTicks)
			if err != nil {
				l.restoreFrom(snap)
				return err
			}
			l.Cash = fixed.NewCash(nextCash)
			l.BorrowFeesPaid = fixed.NewCash(nextBorrow)
		}
	}
	return nil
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

func (l *Ledger) applyShortCorpActionUnchecked(sp *ShortPosition, act CorpAction) error {
	switch act.Kind {
	case CorpCashDividend:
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

	case CorpDelist:
		payout, err := fixed.CalcNotionalCeil(act.CashPerShare, sp.Qty)
		if err != nil {
			return err
		}
		pnl, err := fixed.CheckedSub(sp.ProceedsBasisTicks, payout.Ticks())
		if err != nil {
			return err
		}
		nextCash, err := fixed.CheckedSub(l.Cash.Ticks(), payout.Ticks())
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
		delete(l.ShortPositions, act.Symbol)
		return nil

	case CorpSplit:
		if err := verifyShortLotsMatchPosition(sp); err != nil {
			return err
		}
		if act.Num == act.Den {
			return nil
		}
		bigS := big.NewInt(fixed.Scale)
		bigD := new(big.Int).Mul(bigS, big.NewInt(act.Den))
		bigNum := big.NewInt(act.Num)
		uTotal := new(big.Int).Mul(big.NewInt(sp.Qty.Ticks()), bigNum)
		wBig := new(big.Int)
		rBig := new(big.Int)
		wBig.QuoRem(uTotal, bigD, rBig)
		if rBig.Sign() > 0 && act.CashPerShare.Ticks() <= 0 {
			return ErrInvalidAction
		}
		var cilCashTicks int64
		if rBig.Sign() > 0 {
			cilBig := new(big.Int).Quo(new(big.Int).Mul(big.NewInt(act.CashPerShare.Ticks()), rBig), bigD)
			if !cilBig.IsInt64() {
				return fixed.ErrOverflow
			}
			cilCashTicks = cilBig.Int64()
		}
		if wBig.Sign() == 0 {
			pnl, err := fixed.CheckedSub(sp.ProceedsBasisTicks, cilCashTicks)
			if err != nil {
				return err
			}
			nextCash, err := fixed.CheckedSub(l.Cash.Ticks(), cilCashTicks)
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
			delete(l.ShortPositions, act.Symbol)
			return nil
		}
		if !wBig.IsInt64() {
			return fixed.ErrOverflow
		}
		wholeQtyTicks, err := fixed.CheckedMul(wBig.Int64(), fixed.Scale)
		if err != nil {
			return err
		}
		nextQty, err := fixed.NewQty(wholeQtyTicks)
		if err != nil {
			return err
		}
		uKeep := new(big.Int).Sub(uTotal, rBig)
		var cilBasis int64
		var carryBasis int64
		var keptBasisSum int64
		var newLots []ShortLot
		remKeep := new(big.Int).Set(uKeep)
		cPrev := big.NewInt(0)
		prevTicks := big.NewInt(0)
		for _, lot := range sp.Lots {
			if remKeep.Sign() == 0 {
				cilBasis, err = fixed.CheckedAdd(cilBasis, lot.ProceedsBasisTicks)
				if err != nil {
					return err
				}
				continue
			}
			ui := new(big.Int).Mul(big.NewInt(lot.Qty.Ticks()), bigNum)
			take := new(big.Int).Set(ui)
			if take.Cmp(remKeep) > 0 {
				take.Set(remKeep)
			}
			remKeep.Sub(remKeep, take)
			cCurr := new(big.Int).Add(cPrev, take)
			currTicks := new(big.Int).Mul(new(big.Int).Quo(cCurr, bigD), bigS)
			lotTicks := new(big.Int).Sub(currTicks, prevTicks)
			cPrev.Set(cCurr)
			prevTicks.Set(currTicks)
			if !lotTicks.IsInt64() {
				return fixed.ErrOverflow
			}
			keptBasis := lot.ProceedsBasisTicks
			if take.Cmp(ui) < 0 {
				kb := new(big.Int).Quo(new(big.Int).Mul(big.NewInt(lot.ProceedsBasisTicks), take), ui)
				keptBasis = kb.Int64()
				cilBasis, err = fixed.CheckedAdd(cilBasis, lot.ProceedsBasisTicks-keptBasis)
				if err != nil {
					return err
				}
			}
			if lotTicks.Sign() <= 0 {
				carryBasis, err = fixed.CheckedAdd(carryBasis, keptBasis)
				if err != nil {
					return err
				}
				continue
			}
			lotBasis, err := fixed.CheckedAdd(keptBasis, carryBasis)
			if err != nil {
				return err
			}
			carryBasis = 0
			lq, err := fixed.NewQty(lotTicks.Int64())
			if err != nil {
				return err
			}
			keptBasisSum, err = fixed.CheckedAdd(keptBasisSum, lotBasis)
			if err != nil {
				return err
			}
			lot.Qty = lq
			lot.ProceedsBasisTicks = lotBasis
			newLots = append(newLots, lot)
		}
		if carryBasis > 0 {
			if len(newLots) == 0 {
				return ErrLotMismatch
			}
			last := &newLots[len(newLots)-1]
			mergedBasis, err := fixed.CheckedAdd(last.ProceedsBasisTicks, carryBasis)
			if err != nil {
				return err
			}
			last.ProceedsBasisTicks = mergedBasis
			keptBasisSum, err = fixed.CheckedAdd(keptBasisSum, carryBasis)
			if err != nil {
				return err
			}
		}
		if cilCashTicks > 0 || cilBasis != 0 {
			pnl, err := fixed.CheckedSub(cilBasis, cilCashTicks)
			if err != nil {
				return err
			}
			nextCash, err := fixed.CheckedSub(l.Cash.Ticks(), cilCashTicks)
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
		}
		sp.Qty = nextQty
		sp.ProceedsBasisTicks = keptBasisSum
		sp.Lots = newLots
		return nil

	case CorpRightsEntitlement:
		return fmt.Errorf("%w: %w", ErrShortCorpActionConflict, ErrShortRightsConflict)
	default:
		return ErrInvalidAction
	}
}
