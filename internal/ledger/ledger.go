package ledger

import (
	"errors"
	"fmt"
	"math/big"
	"sort"

	"parangsae/internal/fixed"
	"parangsae/internal/timeline"
)

type Side uint8

const (
	SideBuy Side = iota + 1
	SideSell
)

type LotAccounting uint8

const (
	AccountingFIFO LotAccounting = iota + 1
	AccountingAvgCost
)

type CorpActionKind uint8

const (
	CorpSplit CorpActionKind = iota + 1
	CorpCashDividend
	CorpRightsEntitlement
	CorpDelist
)

var (
	ErrZeroPrice          = errors.New("ledger: zero price")
	ErrZeroQty            = errors.New("ledger: zero quantity")
	ErrInsufficientCash   = errors.New("ledger: insufficient settled cash")
	ErrInsufficientShares = errors.New("ledger: insufficient shares")
	ErrConservationDrift  = errors.New("ledger: accounting conservation violated")
	ErrInvalidAction      = errors.New("ledger: invalid corporate action")
)

type TaxLot struct {
	Qty          fixed.Qty
	CostPrice    fixed.Price
	AcquiredDate timeline.Date
}

type Position struct {
	Symbol         string
	Qty            fixed.Qty
	Lots           []TaxLot
	CostBasisTicks int64
}

type PendingSettlement struct {
	SettleDate timeline.Date
	Amount     fixed.Cash
	Tag        string
}

type FillEvent struct {
	Date       timeline.Date
	SettleDate timeline.Date
	Symbol     string
	Side       Side
	Qty        fixed.Qty
	Price      fixed.Price
	Fee        fixed.Notional
	Tax        fixed.Notional
}

type CorpAction struct {
	Date              timeline.Date
	Symbol            string
	Kind              CorpActionKind
	Num               int64
	Den               int64
	CashPerShare      fixed.Price
	EntitlementSymbol string
	EntitlementPrice  fixed.Price
}

type Ledger struct {
	InitialCash     fixed.Cash
	Cash            fixed.Cash
	Pending         []PendingSettlement
	Positions       map[string]*Position
	RealizedPnL     fixed.Cash
	FeesPaid        fixed.Cash
	TaxesPaid       fixed.Cash
	InterestEarned  fixed.Cash
	DividendsEarned fixed.Cash
	FinancingPaid   fixed.Cash
	Accounting      LotAccounting
}

func New(initialCash fixed.Cash, accounting LotAccounting) *Ledger {
	if accounting == 0 {
		accounting = AccountingFIFO
	}
	return &Ledger{
		InitialCash: initialCash,
		Cash:        initialCash,
		Positions:   make(map[string]*Position),
		Accounting:  accounting,
	}
}

func (l *Ledger) Clone() *Ledger {
	cp := &Ledger{
		InitialCash:     l.InitialCash,
		Cash:            l.Cash,
		Pending:         make([]PendingSettlement, len(l.Pending)),
		Positions:       make(map[string]*Position, len(l.Positions)),
		RealizedPnL:     l.RealizedPnL,
		FeesPaid:        l.FeesPaid,
		TaxesPaid:       l.TaxesPaid,
		InterestEarned:  l.InterestEarned,
		DividendsEarned: l.DividendsEarned,
		FinancingPaid:   l.FinancingPaid,
		Accounting:      l.Accounting,
	}
	copy(cp.Pending, l.Pending)
	for sym, pos := range l.Positions {
		lots := make([]TaxLot, len(pos.Lots))
		copy(lots, pos.Lots)
		cp.Positions[sym] = &Position{
			Symbol:         pos.Symbol,
			Qty:            pos.Qty,
			Lots:           lots,
			CostBasisTicks: pos.CostBasisTicks,
		}
	}
	return cp
}

func (l *Ledger) restoreFrom(src *Ledger) {
	l.InitialCash = src.InitialCash
	l.Cash = src.Cash
	l.Pending = src.Pending
	l.Positions = src.Positions
	l.RealizedPnL = src.RealizedPnL
	l.FeesPaid = src.FeesPaid
	l.TaxesPaid = src.TaxesPaid
	l.InterestEarned = src.InterestEarned
	l.DividendsEarned = src.DividendsEarned
	l.FinancingPaid = src.FinancingPaid
	l.Accounting = src.Accounting
}

func (l *Ledger) PendingCash() (fixed.Cash, error) {
	var sum int64
	for _, p := range l.Pending {
		var err error
		sum, err = fixed.CheckedAdd(sum, p.Amount.Ticks())
		if err != nil {
			return fixed.Cash{}, err
		}
	}
	return fixed.NewCash(sum), nil
}

func (l *Ledger) SettlePending(date timeline.Date) error {
	snap := l.Clone()
	var remaining []PendingSettlement
	for _, p := range l.Pending {
		if !p.SettleDate.After(date) {
			nextCash, err := l.Cash.Add(p.Amount)
			if err != nil {
				l.restoreFrom(snap)
				return err
			}
			l.Cash = nextCash
		} else {
			remaining = append(remaining, p)
		}
	}
	l.Pending = remaining
	return nil
}

func (l *Ledger) AccrueIdleCashInterest(annualRateBps fixed.Bps, days int64) error {
	if annualRateBps.Int64() <= 0 || days <= 0 || l.Cash.Ticks() <= 0 {
		return nil
	}
	num, err := fixed.CheckedMul(annualRateBps.Int64(), days)
	if err != nil {
		return err
	}
	denom, err := fixed.CheckedMul(fixed.BpsDenom, 365)
	if err != nil {
		return err
	}
	interestTicks, err := fixed.MulDivFloor(l.Cash.Ticks(), num, denom)
	if err != nil {
		return err
	}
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

func (l *Ledger) ApplyFill(ev FillEvent) error {
	if ev.Price.IsZero() {
		return ErrZeroPrice
	}
	if ev.Qty.IsZero() {
		return ErrZeroQty
	}
	snap := l.Clone()
	if err := l.applyFillUnchecked(ev); err != nil {
		l.restoreFrom(snap)
		return err
	}
	return nil
}

func (l *Ledger) applyFillUnchecked(ev FillEvent) error {
	notional, err := fixed.CalcNotional(ev.Price, ev.Qty)
	if err != nil {
		return err
	}
	totalCost, err := fixed.CheckedAdd(ev.Fee.Ticks(), ev.Tax.Ticks())
	if err != nil {
		return err
	}
	if ev.Side == SideBuy {
		outflow, err := fixed.CheckedAdd(notional.Ticks(), totalCost)
		if err != nil {
			return err
		}
		if l.Cash.Ticks() < outflow {
			return ErrInsufficientCash
		}
		nextCash, err := fixed.CheckedSub(l.Cash.Ticks(), outflow)
		if err != nil {
			return err
		}
		l.Cash = fixed.NewCash(nextCash)
		pos := l.Positions[ev.Symbol]
		if pos == nil {
			pos = &Position{Symbol: ev.Symbol}
			l.Positions[ev.Symbol] = pos
		}
		nextQtyTicks, err := fixed.CheckedAdd(pos.Qty.Ticks(), ev.Qty.Ticks())
		if err != nil {
			return err
		}
		nextQty, err := fixed.NewQty(nextQtyTicks)
		if err != nil {
			return err
		}
		nextBasis, err := fixed.CheckedAdd(pos.CostBasisTicks, notional.Ticks())
		if err != nil {
			return err
		}
		pos.Qty = nextQty
		pos.CostBasisTicks = nextBasis
		pos.Lots = append(pos.Lots, TaxLot{
			Qty:          ev.Qty,
			CostPrice:    ev.Price,
			AcquiredDate: ev.Date,
		})
	} else {
		pos := l.Positions[ev.Symbol]
		if pos == nil || pos.Qty.Ticks() < ev.Qty.Ticks() {
			return ErrInsufficientShares
		}
		removedBasis, err := consumePositionLots(pos, ev.Qty, l.Accounting)
		if err != nil {
			return err
		}
		grossPnL, err := fixed.CheckedSub(notional.Ticks(), removedBasis)
		if err != nil {
			return err
		}
		nextRealized, err := fixed.CheckedAdd(l.RealizedPnL.Ticks(), grossPnL)
		if err != nil {
			return err
		}
		l.RealizedPnL = fixed.NewCash(nextRealized)
		netProceeds, err := fixed.CheckedSub(notional.Ticks(), totalCost)
		if err != nil {
			return err
		}
		if ev.SettleDate.After(ev.Date) {
			l.Pending = append(l.Pending, PendingSettlement{
				SettleDate: ev.SettleDate,
				Amount:     fixed.NewCash(netProceeds),
				Tag:        ev.Symbol,
			})
		} else {
			nextCash, err := fixed.CheckedAdd(l.Cash.Ticks(), netProceeds)
			if err != nil {
				return err
			}
			l.Cash = fixed.NewCash(nextCash)
		}
		if pos.Qty.IsZero() {
			delete(l.Positions, ev.Symbol)
		}
	}
	nextFees, err := fixed.CheckedAdd(l.FeesPaid.Ticks(), ev.Fee.Ticks())
	if err != nil {
		return err
	}
	nextTaxes, err := fixed.CheckedAdd(l.TaxesPaid.Ticks(), ev.Tax.Ticks())
	if err != nil {
		return err
	}
	l.FeesPaid = fixed.NewCash(nextFees)
	l.TaxesPaid = fixed.NewCash(nextTaxes)
	return nil
}

func consumePositionLots(pos *Position, sellQty fixed.Qty, mode LotAccounting) (int64, error) {
	remQtyTicks, err := fixed.CheckedSub(pos.Qty.Ticks(), sellQty.Ticks())
	if err != nil {
		return 0, err
	}
	if mode == AccountingAvgCost || len(pos.Lots) == 0 {
		removedBasis, err := fixed.MulDivTrunc(pos.CostBasisTicks, sellQty.Ticks(), pos.Qty.Ticks())
		if err != nil {
			return 0, err
		}
		if remQtyTicks == 0 {
			removedBasis = pos.CostBasisTicks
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
		if remQtyTicks == 0 {
			pos.Lots = nil
		}
		return removedBasis, nil
	}
	toSell := sellQty.Ticks()
	var basisRemoved int64
	var newLots []TaxLot
	for i := 0; i < len(pos.Lots); i++ {
		lot := pos.Lots[i]
		if toSell == 0 {
			newLots = append(newLots, lot)
			continue
		}
		if lot.Qty.Ticks() <= toSell {
			lotNotional, err := fixed.CalcNotional(lot.CostPrice, lot.Qty)
			if err != nil {
				return 0, err
			}
			basisRemoved, err = fixed.CheckedAdd(basisRemoved, lotNotional.Ticks())
			if err != nil {
				return 0, err
			}
			toSell -= lot.Qty.Ticks()
		} else {
			soldPart, err := fixed.NewQty(toSell)
			if err != nil {
				return 0, err
			}
			partNotional, err := fixed.CalcNotional(lot.CostPrice, soldPart)
			if err != nil {
				return 0, err
			}
			basisRemoved, err = fixed.CheckedAdd(basisRemoved, partNotional.Ticks())
			if err != nil {
				return 0, err
			}
			leftQty, err := fixed.NewQty(lot.Qty.Ticks() - toSell)
			if err != nil {
				return 0, err
			}
			lot.Qty = leftQty
			newLots = append(newLots, lot)
			toSell = 0
		}
	}
	if remQtyTicks == 0 {
		basisRemoved = pos.CostBasisTicks
	}
	nextBasis, err := fixed.CheckedSub(pos.CostBasisTicks, basisRemoved)
	if err != nil {
		return 0, err
	}
	nextQty, err := fixed.NewQty(remQtyTicks)
	if err != nil {
		return 0, err
	}
	pos.Qty = nextQty
	pos.CostBasisTicks = nextBasis
	pos.Lots = newLots
	return basisRemoved, nil
}

func (l *Ledger) ApplyCorpAction(act CorpAction) error {
	pos := l.Positions[act.Symbol]
	if pos == nil || pos.Qty.IsZero() {
		return nil
	}
	snap := l.Clone()
	if err := l.applyCorpActionUnchecked(pos, act); err != nil {
		l.restoreFrom(snap)
		return err
	}
	return nil
}

func (l *Ledger) applyCorpActionUnchecked(pos *Position, act CorpAction) error {
	switch act.Kind {
	case CorpCashDividend:
		if act.CashPerShare.Ticks() <= 0 {
			return ErrInvalidAction
		}
		div, err := fixed.CalcNotionalFloor(act.CashPerShare, pos.Qty)
		if err != nil {
			return err
		}
		inc := fixed.NewCash(div.Ticks())
		nextCash, err := l.Cash.Add(inc)
		if err != nil {
			return err
		}
		nextDiv, err := l.DividendsEarned.Add(inc)
		if err != nil {
			return err
		}
		l.Cash = nextCash
		l.DividendsEarned = nextDiv
		return nil

	case CorpSplit:
		if act.Num <= 0 || act.Den <= 0 {
			return ErrInvalidAction
		}
		exactNewTicks, err := fixed.MulDivFloor(pos.Qty.Ticks(), act.Num, act.Den)
		if err != nil {
			return err
		}
		wholeShares := exactNewTicks / fixed.Scale
		wholeQtyTicks, err := fixed.CheckedMul(wholeShares, fixed.Scale)
		if err != nil {
			return err
		}
		fracTicks := exactNewTicks - wholeQtyTicks
		var cilBasis int64
		if fracTicks > 0 && exactNewTicks > 0 {
			cilBasis, err = fixed.MulDivTrunc(pos.CostBasisTicks, fracTicks, exactNewTicks)
			if err != nil {
				return err
			}
			fracQty, err := fixed.NewQty(fracTicks)
			if err != nil {
				return err
			}
			cilCash, err := fixed.CalcNotionalFloor(act.CashPerShare, fracQty)
			if err != nil {
				return err
			}
			pnl, err := fixed.CheckedSub(cilCash.Ticks(), cilBasis)
			if err != nil {
				return err
			}
			nextCash, err := fixed.CheckedAdd(l.Cash.Ticks(), cilCash.Ticks())
			if err != nil {
				return err
			}
			nextRealized, err := fixed.CheckedAdd(l.RealizedPnL.Ticks(), pnl)
			if err != nil {
				return err
			}
			l.Cash = fixed.NewCash(nextCash)
			l.RealizedPnL = fixed.NewCash(nextRealized)
		}
		nextBasis, err := fixed.CheckedSub(pos.CostBasisTicks, cilBasis)
		if err != nil {
			return err
		}
		nextQty, err := fixed.NewQty(wholeQtyTicks)
		if err != nil {
			return err
		}
		pos.Qty = nextQty
		pos.CostBasisTicks = nextBasis
		if wholeQtyTicks == 0 {
			delete(l.Positions, act.Symbol)
		} else {
			avgTicks, err := fixed.MulDivTrunc(nextBasis, fixed.Scale, wholeQtyTicks)
			if err != nil {
				return err
			}
			avgP, err := fixed.NewPrice(avgTicks)
			if err != nil {
				return err
			}
			pos.Lots = []TaxLot{{Qty: nextQty, CostPrice: avgP, AcquiredDate: act.Date}}
		}
		return nil

	case CorpRightsEntitlement:
		if act.Num <= 0 || act.Den <= 0 || act.EntitlementSymbol == "" {
			return ErrInvalidAction
		}
		entTicks, err := fixed.MulDivFloor(pos.Qty.Ticks(), act.Num, act.Den)
		if err != nil {
			return err
		}
		wholeEnt := (entTicks / fixed.Scale) * fixed.Scale
		if wholeEnt <= 0 {
			return nil
		}
		entQty, err := fixed.NewQty(wholeEnt)
		if err != nil {
			return err
		}
		entPos := l.Positions[act.EntitlementSymbol]
		if entPos == nil {
			entPos = &Position{Symbol: act.EntitlementSymbol}
			l.Positions[act.EntitlementSymbol] = entPos
		}
		nextQ, err := fixed.CheckedAdd(entPos.Qty.Ticks(), entQty.Ticks())
		if err != nil {
			return err
		}
		entPos.Qty, err = fixed.NewQty(nextQ)
		if err != nil {
			return err
		}
		zeroP, _ := fixed.NewPrice(0)
		entPos.Lots = append(entPos.Lots, TaxLot{Qty: entQty, CostPrice: zeroP, AcquiredDate: act.Date})
		return nil

	case CorpDelist:
		proceeds, err := fixed.CalcNotionalFloor(act.CashPerShare, pos.Qty)
		if err != nil {
			return err
		}
		pnl, err := fixed.CheckedSub(proceeds.Ticks(), pos.CostBasisTicks)
		if err != nil {
			return err
		}
		nextCash, err := fixed.CheckedAdd(l.Cash.Ticks(), proceeds.Ticks())
		if err != nil {
			return err
		}
		nextRealized, err := fixed.CheckedAdd(l.RealizedPnL.Ticks(), pnl)
		if err != nil {
			return err
		}
		l.Cash = fixed.NewCash(nextCash)
		l.RealizedPnL = fixed.NewCash(nextRealized)
		delete(l.Positions, act.Symbol)
		return nil
	default:
		return ErrInvalidAction
	}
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
	syms := make([]string, 0, len(l.Positions))
	for sym := range l.Positions {
		syms = append(syms, sym)
	}
	sort.Strings(syms)
	for _, sym := range syms {
		pos := l.Positions[sym]
		mark, ok := marks[sym]
		if !ok {
			return fixed.Cash{}, fmt.Errorf("missing mark for %s", sym)
		}
		val, err := fixed.CalcNotional(mark, pos.Qty)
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

func (l *Ledger) VerifyConservation(marks map[string]fixed.Price) error {
	lhs := big.NewInt(l.Cash.Ticks())
	for _, p := range l.Pending {
		lhs.Add(lhs, big.NewInt(p.Amount.Ticks()))
	}
	unrealized := big.NewInt(0)
	for sym, pos := range l.Positions {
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
	rhs := big.NewInt(l.InitialCash.Ticks())
	rhs.Add(rhs, big.NewInt(l.RealizedPnL.Ticks()))
	rhs.Add(rhs, unrealized)
	rhs.Add(rhs, big.NewInt(l.InterestEarned.Ticks()))
	rhs.Add(rhs, big.NewInt(l.DividendsEarned.Ticks()))
	rhs.Sub(rhs, big.NewInt(l.FeesPaid.Ticks()))
	rhs.Sub(rhs, big.NewInt(l.TaxesPaid.Ticks()))
	rhs.Sub(rhs, big.NewInt(l.FinancingPaid.Ticks()))
	if lhs.Cmp(rhs) != 0 {
		diff := new(big.Int).Sub(lhs, rhs)
		return fmt.Errorf("%w: lhs=%s rhs=%s diff=%s ticks", ErrConservationDrift, lhs.String(), rhs.String(), diff.String())
	}
	return nil
}
