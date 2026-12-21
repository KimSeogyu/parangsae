package ledger

import (
	"errors"
	"fmt"
	"math/big"
	"sort"

	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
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
	CorpRightsExercise
	CorpDelist
	CorpTenderProRata
	CorpAppraisalLock
	CorpAppraisalSettle
	CorpSpinOff
)

var (
	ErrZeroPrice               = errors.New("ledger: zero price")
	ErrZeroQty                 = errors.New("ledger: zero quantity")
	ErrZeroNotional            = errors.New("ledger: zero fill notional")
	ErrInvalidSide             = errors.New("ledger: invalid order side")
	ErrInsufficientCash        = errors.New("ledger: insufficient settled cash")
	ErrInsufficientShares      = errors.New("ledger: insufficient shares")
	ErrLotMismatch             = errors.New("ledger: FIFO tax lots out of sync with position quantity")
	ErrConservationDrift       = errors.New("ledger: accounting conservation violated")
	ErrInvalidAction           = errors.New("ledger: invalid corporate action")
	ErrInvalidAccounting       = errors.New("ledger: invalid lot accounting mode")
	ErrSharesLocked            = errors.New("ledger: shares locked for appraisal rights")
	ErrShortCorpActionConflict = errors.New("ledger: short position conflicts with corporate action")
)

func validAccounting(mode LotAccounting) bool {
	return mode == AccountingFIFO || mode == AccountingAvgCost
}

type TaxLot struct {
	Qty            fixed.Qty
	CostPrice      fixed.Price
	CostBasisTicks int64
	AcquiredDate   timeline.Date
}

type Position struct {
	Symbol         string
	Qty            fixed.Qty
	LockedQty      fixed.Qty
	Lots           []TaxLot
	CostBasisTicks int64
}

type PendingSettlement struct {
	SettleDate timeline.Date
	Amount     fixed.Cash
	Tag        string
}

type FillEvent struct {
	Date         timeline.Date
	SettleDate   timeline.Date
	Symbol       string
	Side         Side
	Qty          fixed.Qty
	Price        fixed.Price
	Fee          fixed.Notional
	Tax          fixed.Notional
	AllowShort   bool
	LocateID     string
	BorrowFeeBps fixed.Bps
	MaturityDays int
}

type CorpAction struct {
	Date              timeline.Date
	Symbol            string
	Market            instrument.Market `json:"market,omitempty"`
	Kind              CorpActionKind
	Num               int64
	Den               int64
	CashPerShare      fixed.Price
	TaxBps            fixed.Bps `json:"tax_bps,omitempty"`
	EntitlementSymbol string
}

type Ledger struct {
	InitialCash     fixed.Cash
	Cash            fixed.Cash
	Pending         []PendingSettlement
	Positions       map[string]*Position
	ShortPositions  map[string]*ShortPosition
	RealizedPnL     fixed.Cash
	FeesPaid        fixed.Cash
	TaxesPaid       fixed.Cash
	BorrowFeesPaid  fixed.Cash
	DivCompPaid     fixed.Cash
	InterestEarned  fixed.Cash
	DividendsEarned fixed.Cash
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
	var pending []PendingSettlement
	if len(l.Pending) > 0 {
		pending = make([]PendingSettlement, len(l.Pending))
		copy(pending, l.Pending)
	}
	cp := &Ledger{
		InitialCash:     l.InitialCash,
		Cash:            l.Cash,
		Pending:         pending,
		Positions:       make(map[string]*Position, len(l.Positions)),
		ShortPositions:  cloneShortPositions(l.ShortPositions),
		RealizedPnL:     l.RealizedPnL,
		FeesPaid:        l.FeesPaid,
		TaxesPaid:       l.TaxesPaid,
		BorrowFeesPaid:  l.BorrowFeesPaid,
		DivCompPaid:     l.DivCompPaid,
		InterestEarned:  l.InterestEarned,
		DividendsEarned: l.DividendsEarned,
		Accounting:      l.Accounting,
	}
	for sym, pos := range l.Positions {
		var lots []TaxLot
		if len(pos.Lots) > 0 {
			lots = make([]TaxLot, len(pos.Lots))
			copy(lots, pos.Lots)
		}
		cp.Positions[sym] = &Position{
			Symbol:         pos.Symbol,
			Qty:            pos.Qty,
			LockedQty:      pos.LockedQty,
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
	l.ShortPositions = src.ShortPositions
	l.RealizedPnL = src.RealizedPnL
	l.FeesPaid = src.FeesPaid
	l.TaxesPaid = src.TaxesPaid
	l.BorrowFeesPaid = src.BorrowFeesPaid
	l.DivCompPaid = src.DivCompPaid
	l.InterestEarned = src.InterestEarned
	l.DividendsEarned = src.DividendsEarned
	l.Accounting = src.Accounting
}

func (l *Ledger) UnlockedQty(symbol string) fixed.Qty {
	pos := l.Positions[symbol]
	if pos == nil || pos.Qty.IsZero() {
		return fixed.Qty{}
	}
	u := pos.Qty.Ticks() - pos.LockedQty.Ticks()
	if u <= 0 {
		return fixed.Qty{}
	}
	q, err := fixed.NewQty(u)
	if err != nil {
		return fixed.Qty{}
	}
	return q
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
	hasDue := false
	for _, p := range l.Pending {
		if !p.SettleDate.After(date) {
			hasDue = true
			break
		}
	}
	if !hasDue {
		return nil
	}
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
	return l.accrueIdleCashInterest(nil, annualRateBps, days)
}

func (l *Ledger) AccrueIdleCashInterestWithMarks(marks map[string]fixed.Price, annualRateBps fixed.Bps, days int64) error {
	return l.accrueIdleCashInterest(marks, annualRateBps, days)
}

func (l *Ledger) accrueIdleCashInterest(marks map[string]fixed.Price, annualRateBps fixed.Bps, days int64) error {
	if annualRateBps.Int64() < 0 || days < 0 {
		return fixed.ErrNegative
	}
	if annualRateBps.Int64() == 0 || days == 0 || l.Cash.Ticks() <= 0 {
		return nil
	}
	if marks != nil && len(l.ShortPositions) > 0 {
		eq, err := l.Equity(marks)
		if err != nil {
			return err
		}
		if eq.Ticks() <= 0 {
			return nil
		}
	}
	freeCash := l.Cash.Ticks()
	shortSyms := make([]string, 0, len(l.ShortPositions))
	for sym := range l.ShortPositions {
		shortSyms = append(shortSyms, sym)
	}
	sort.Strings(shortSyms)
	for _, sym := range shortSyms {
		sp := l.ShortPositions[sym]
		if sp == nil || sp.Qty.IsZero() {
			continue
		}
		enc := sp.ProceedsBasisTicks
		if marks != nil {
			mark, ok := marks[sym]
			if !ok {
				return ErrConservationDrift
			}
			mtm, err := fixed.CalcNotionalCeil(mark, sp.Qty)
			if err != nil {
				return err
			}
			if mtm.Ticks() > enc {
				enc = mtm.Ticks()
			}
		}
		var err error
		freeCash, err = fixed.CheckedSub(freeCash, enc)
		if err != nil {
			return err
		}
	}
	if freeCash <= 0 {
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
	interestTicks, err := fixed.MulDivFloor(freeCash, num, denom)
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
	if !validAccounting(l.Accounting) {
		return ErrInvalidAccounting
	}
	if ev.Side != SideBuy && ev.Side != SideSell {
		return ErrInvalidSide
	}
	if ev.Price.IsZero() {
		return ErrZeroPrice
	}
	if ev.Qty.IsZero() {
		return ErrZeroQty
	}
	if ev.Symbol == "" {
		return ErrInvalidAction
	}
	snap := l.Clone()
	if err := l.applyFillUnchecked(ev); err != nil {
		l.restoreFrom(snap)
		return err
	}
	return nil
}

func (l *Ledger) applyFillUnchecked(ev FillEvent) error {
	if !validAccounting(l.Accounting) {
		return ErrInvalidAccounting
	}
	totalCost, err := fixed.CheckedAdd(ev.Fee.Ticks(), ev.Tax.Ticks())
	if err != nil {
		return err
	}
	if ev.Side == SideBuy {
		remBuyTicks := ev.Qty.Ticks()
		sp := l.ShortPositions[ev.Symbol]
		if sp != nil && !sp.Qty.IsZero() {
			coverTicks := min(remBuyTicks, sp.Qty.Ticks())
			coverQty, err := fixed.NewQty(coverTicks)
			if err != nil {
				return err
			}
			coverNotional, err := fixed.CalcNotionalCeil(ev.Price, coverQty)
			if err != nil {
				return err
			}
			if coverNotional.Ticks() <= 0 {
				return ErrZeroNotional
			}
			removedBasis, err := consumeShortLotsFIFO(sp, coverQty)
			if err != nil {
				return err
			}
			grossPnL, err := fixed.CheckedSub(removedBasis, coverNotional.Ticks())
			if err != nil {
				return err
			}
			nextRealized, err := fixed.CheckedAdd(l.RealizedPnL.Ticks(), grossPnL)
			if err != nil {
				return err
			}
			l.RealizedPnL = fixed.NewCash(nextRealized)
			if sp.Qty.IsZero() {
				delete(l.ShortPositions, ev.Symbol)
			}
			remBuyTicks -= coverTicks
			if remBuyTicks == 0 {
				outflow, err := fixed.CheckedAdd(coverNotional.Ticks(), totalCost)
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
				if nextCash < 0 {
					return ErrInsufficientCash
				}
				l.Cash = fixed.NewCash(nextCash)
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
			longQty, err := fixed.NewQty(remBuyTicks)
			if err != nil {
				return err
			}
			longNotional, err := fixed.CalcNotionalCeil(ev.Price, longQty)
			if err != nil {
				return err
			}
			if longNotional.Ticks() <= 0 {
				return ErrZeroNotional
			}
			combinedNotional, err := fixed.CheckedAdd(coverNotional.Ticks(), longNotional.Ticks())
			if err != nil {
				return err
			}
			outflow, err := fixed.CheckedAdd(combinedNotional, totalCost)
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
			if nextCash < 0 {
				return ErrInsufficientCash
			}
			l.Cash = fixed.NewCash(nextCash)
			pos := l.Positions[ev.Symbol]
			if pos == nil {
				pos = &Position{Symbol: ev.Symbol}
				l.Positions[ev.Symbol] = pos
			}
			nextQtyTicks, err := fixed.CheckedAdd(pos.Qty.Ticks(), longQty.Ticks())
			if err != nil {
				return err
			}
			pos.Qty, err = fixed.NewQty(nextQtyTicks)
			if err != nil {
				return err
			}
			pos.CostBasisTicks, err = fixed.CheckedAdd(pos.CostBasisTicks, longNotional.Ticks())
			if err != nil {
				return err
			}
			if l.Accounting == AccountingFIFO {
				pos.Lots = append(pos.Lots, TaxLot{
					Qty:            longQty,
					CostPrice:      ev.Price,
					CostBasisTicks: longNotional.Ticks(),
					AcquiredDate:   ev.Date,
				})
			}
		} else {
			notional, err := fixed.CalcNotionalCeil(ev.Price, ev.Qty)
			if err != nil {
				return err
			}
			if notional.Ticks() <= 0 {
				return ErrZeroNotional
			}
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
			if nextCash < 0 {
				return ErrInsufficientCash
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
			if l.Accounting == AccountingFIFO {
				pos.Lots = append(pos.Lots, TaxLot{
					Qty:            ev.Qty,
					CostPrice:      ev.Price,
					CostBasisTicks: notional.Ticks(),
					AcquiredDate:   ev.Date,
				})
			}
		}
	} else {
		pos := l.Positions[ev.Symbol]
		var longSellTicks int64
		if pos != nil && !pos.Qty.IsZero() {
			if pos.LockedQty.Ticks() > 0 && ev.Qty.Ticks() > pos.Qty.Ticks()-pos.LockedQty.Ticks() {
				return ErrSharesLocked
			}
			if pos.Qty.Ticks() >= ev.Qty.Ticks() {
				longSellTicks = ev.Qty.Ticks()
			} else if ev.AllowShort {
				longSellTicks = pos.Qty.Ticks()
			} else {
				return ErrInsufficientShares
			}
		} else if !ev.AllowShort {
			return ErrInsufficientShares
		}
		var longNotionalTicks int64
		if longSellTicks > 0 {
			longSellQty, err := fixed.NewQty(longSellTicks)
			if err != nil {
				return err
			}
			longNotional, err := fixed.CalcNotionalFloor(ev.Price, longSellQty)
			if err != nil {
				return err
			}
			if longNotional.Ticks() <= 0 {
				return ErrZeroNotional
			}
			longNotionalTicks = longNotional.Ticks()
			removedBasis, err := consumePositionLots(pos, longSellQty, l.Accounting)
			if err != nil {
				return err
			}
			grossPnL, err := fixed.CheckedSub(longNotionalTicks, removedBasis)
			if err != nil {
				return err
			}
			nextRealized, err := fixed.CheckedAdd(l.RealizedPnL.Ticks(), grossPnL)
			if err != nil {
				return err
			}
			l.RealizedPnL = fixed.NewCash(nextRealized)
			if pos.Qty.IsZero() {
				delete(l.Positions, ev.Symbol)
			}
		}
		var shortNotionalTicks int64
		shortOpenTicks := ev.Qty.Ticks() - longSellTicks
		if shortOpenTicks > 0 {
			shortQty, err := fixed.NewQty(shortOpenTicks)
			if err != nil {
				return err
			}
			shortNotional, err := fixed.CalcNotionalFloor(ev.Price, shortQty)
			if err != nil {
				return err
			}
			if shortNotional.Ticks() <= 0 {
				return ErrZeroNotional
			}
			shortNotionalTicks = shortNotional.Ticks()
			if err := l.applyShortOpenUnchecked(ev, shortQty, shortNotionalTicks); err != nil {
				return err
			}
		}
		combinedNotional, err := fixed.CheckedAdd(longNotionalTicks, shortNotionalTicks)
		if err != nil {
			return err
		}
		netProceeds, err := fixed.CheckedSub(combinedNotional, totalCost)
		if err != nil {
			return err
		}
		if longSellTicks > 0 && shortOpenTicks > 0 && ev.SettleDate.After(ev.Date) {
			longCost, err := fixed.MulDivTrunc(totalCost, longSellTicks, ev.Qty.Ticks())
			if err != nil {
				return err
			}
			longNetProceeds, err := fixed.CheckedSub(longNotionalTicks, longCost)
			if err != nil {
				return err
			}
			shortNetProceeds, err := fixed.CheckedSub(netProceeds, longNetProceeds)
			if err != nil {
				return err
			}
			if longNetProceeds > 0 {
				l.Pending = append(l.Pending, PendingSettlement{
					SettleDate: ev.SettleDate,
					Amount:     fixed.NewCash(longNetProceeds),
					Tag:        ev.Symbol,
				})
				nextCash, err := fixed.CheckedAdd(l.Cash.Ticks(), shortNetProceeds)
				if err != nil {
					return err
				}
				if nextCash < 0 {
					return ErrInsufficientCash
				}
				l.Cash = fixed.NewCash(nextCash)
			} else {
				nextCash, err := fixed.CheckedAdd(l.Cash.Ticks(), netProceeds)
				if err != nil {
					return err
				}
				if nextCash < 0 {
					return ErrInsufficientCash
				}
				l.Cash = fixed.NewCash(nextCash)
			}
		} else if netProceeds > 0 && ev.SettleDate.After(ev.Date) && shortOpenTicks == 0 {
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
			if nextCash < 0 {
				if shortOpenTicks > 0 || len(l.ShortPositions) > 0 || len(l.Pending) == 0 {
					return ErrInsufficientCash
				}
				pendingSum := big.NewInt(nextCash)
				for _, p := range l.Pending {
					pendingSum.Add(pendingSum, big.NewInt(p.Amount.Ticks()))
				}
				if pendingSum.Sign() < 0 {
					return ErrInsufficientCash
				}
			}
			l.Cash = fixed.NewCash(nextCash)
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
	if mode == AccountingAvgCost {
		var removedBasis int64
		if remQtyTicks == 0 {
			removedBasis = pos.CostBasisTicks
		} else {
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
	if mode != AccountingFIFO {
		return 0, ErrInvalidAccounting
	}
	if len(pos.Lots) == 0 {
		return 0, ErrLotMismatch
	}
	toSell := sellQty.Ticks()
	var basisRemoved int64
	var remLotQtySum int64
	var remLotBasisSum int64
	var newLots []TaxLot
	for i := 0; i < len(pos.Lots); i++ {
		lot := pos.Lots[i]
		if lot.Qty.Ticks() <= 0 || lot.CostBasisTicks < 0 {
			return 0, ErrLotMismatch
		}
		if toSell == 0 {
			remLotQtySum, err = fixed.CheckedAdd(remLotQtySum, lot.Qty.Ticks())
			if err != nil {
				return 0, err
			}
			remLotBasisSum, err = fixed.CheckedAdd(remLotBasisSum, lot.CostBasisTicks)
			if err != nil {
				return 0, err
			}
			newLots = append(newLots, lot)
			continue
		}
		if lot.Qty.Ticks() <= toSell {
			basisRemoved, err = fixed.CheckedAdd(basisRemoved, lot.CostBasisTicks)
			if err != nil {
				return 0, err
			}
			toSell -= lot.Qty.Ticks()
		} else {
			partBasis, err := fixed.MulDivTrunc(lot.CostBasisTicks, toSell, lot.Qty.Ticks())
			if err != nil {
				return 0, err
			}
			remLotBasis, err := fixed.CheckedSub(lot.CostBasisTicks, partBasis)
			if err != nil {
				return 0, err
			}
			basisRemoved, err = fixed.CheckedAdd(basisRemoved, partBasis)
			if err != nil {
				return 0, err
			}
			leftQty, err := fixed.NewQty(lot.Qty.Ticks() - toSell)
			if err != nil {
				return 0, err
			}
			lot.Qty = leftQty
			lot.CostBasisTicks = remLotBasis
			remLotQtySum, err = fixed.CheckedAdd(remLotQtySum, leftQty.Ticks())
			if err != nil {
				return 0, err
			}
			remLotBasisSum, err = fixed.CheckedAdd(remLotBasisSum, remLotBasis)
			if err != nil {
				return 0, err
			}
			newLots = append(newLots, lot)
			toSell = 0
		}
	}
	if toSell != 0 {
		return 0, ErrLotMismatch
	}
	nextBasis, err := fixed.CheckedSub(pos.CostBasisTicks, basisRemoved)
	if err != nil {
		return 0, err
	}
	if nextBasis < 0 || remLotQtySum != remQtyTicks || remLotBasisSum != nextBasis {
		return 0, ErrLotMismatch
	}
	if remQtyTicks == 0 && (len(newLots) != 0 || nextBasis != 0) {
		return 0, ErrLotMismatch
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
	if !validAccounting(l.Accounting) {
		return ErrInvalidAccounting
	}
	switch act.Kind {
	case CorpCashDividend:
		if act.Symbol == "" || act.CashPerShare.Ticks() <= 0 || act.Num != 0 || act.Den != 0 || act.EntitlementSymbol != "" || act.TaxBps.Int64() != 0 {
			return ErrInvalidAction
		}
	case CorpSplit:
		if act.Symbol == "" || act.Num <= 0 || act.Den <= 0 || act.CashPerShare.Ticks() < 0 || act.EntitlementSymbol != "" || act.TaxBps.Int64() != 0 {
			return ErrInvalidAction
		}
	case CorpRightsEntitlement:
		if act.Symbol == "" || act.Num <= 0 || act.Den <= 0 || act.EntitlementSymbol == "" || act.EntitlementSymbol == act.Symbol || act.CashPerShare.Ticks() < 0 || act.TaxBps.Int64() != 0 {
			return ErrInvalidAction
		}
	case CorpRightsExercise:
		if act.Symbol == "" || act.EntitlementSymbol == "" || act.EntitlementSymbol == act.Symbol || act.Num <= 0 || act.Den <= 0 || act.CashPerShare.Ticks() <= 0 || act.TaxBps.Int64() != 0 {
			return ErrInvalidAction
		}
		if sp := l.ShortPositions[act.Symbol]; sp != nil && !sp.Qty.IsZero() {
			return ErrShortCorpActionConflict
		}
		if esp := l.ShortPositions[act.EntitlementSymbol]; esp != nil && !esp.Qty.IsZero() {
			return ErrShortCorpActionConflict
		}
		entPos := l.Positions[act.EntitlementSymbol]
		if entPos == nil || entPos.Qty.IsZero() {
			return nil
		}
		if entPos.LockedQty.Ticks() > 0 {
			return ErrSharesLocked
		}
		snap := l.Clone()
		if err := l.applyRightsExerciseUnchecked(entPos, act); err != nil {
			l.restoreFrom(snap)
			return err
		}
		return nil
	case CorpDelist:
		if act.Symbol == "" || act.CashPerShare.Ticks() < 0 || act.Num != 0 || act.Den != 0 || act.EntitlementSymbol != "" || act.TaxBps.Int64() != 0 {
			return ErrInvalidAction
		}
	case CorpTenderProRata:
		if act.Symbol == "" || act.Num <= 0 || act.Den <= 0 || act.Num > act.Den || act.CashPerShare.Ticks() <= 0 || act.EntitlementSymbol != "" || act.TaxBps.Int64() < 0 || act.TaxBps.Int64() > fixed.BpsDenom {
			return ErrInvalidAction
		}
	case CorpAppraisalLock:
		if act.Symbol == "" || act.Num <= 0 || act.Den <= 0 || act.Num > act.Den || act.EntitlementSymbol != "" || act.TaxBps.Int64() != 0 {
			return ErrInvalidAction
		}
	case CorpAppraisalSettle:
		if act.Symbol == "" || act.CashPerShare.Ticks() <= 0 || act.EntitlementSymbol != "" || act.TaxBps.Int64() < 0 || act.TaxBps.Int64() > fixed.BpsDenom {
			return ErrInvalidAction
		}
		if (act.Num != 0 || act.Den != 0) && (act.Num <= 0 || act.Den <= 0 || act.Num > act.Den) {
			return ErrInvalidAction
		}
	case CorpSpinOff:
		if act.Symbol == "" || act.EntitlementSymbol == "" || act.EntitlementSymbol == act.Symbol || act.Num <= 0 || act.Den <= 0 || act.Num >= act.Den || act.CashPerShare.Ticks() != 0 || act.TaxBps.Int64() != 0 {
			return ErrInvalidAction
		}
	default:
		return ErrInvalidAction
	}

	pos := l.Positions[act.Symbol]
	sp := l.ShortPositions[act.Symbol]
	hasLong := pos != nil && !pos.Qty.IsZero()
	hasShort := sp != nil && !sp.Qty.IsZero()
	if act.Kind == CorpTenderProRata || act.Kind == CorpAppraisalLock || act.Kind == CorpAppraisalSettle || act.Kind == CorpSpinOff {
		if hasShort {
			return ErrShortCorpActionConflict
		}
		if act.Kind == CorpSpinOff {
			if esp := l.ShortPositions[act.EntitlementSymbol]; esp != nil && !esp.Qty.IsZero() {
				return ErrShortCorpActionConflict
			}
		}
		if !hasLong {
			return nil
		}
		if (act.Kind == CorpTenderProRata || act.Kind == CorpSpinOff) && pos.LockedQty.Ticks() > 0 {
			return ErrSharesLocked
		}
		snap := l.Clone()
		var err error
		switch act.Kind {
		case CorpTenderProRata:
			err = l.applyTenderProRataUnchecked(pos, act)
		case CorpAppraisalLock:
			err = l.applyAppraisalLockUnchecked(pos, act)
		case CorpAppraisalSettle:
			err = l.applyAppraisalSettleUnchecked(pos, act)
		case CorpSpinOff:
			err = l.applySpinOffUnchecked(pos, act)
		}
		if err != nil {
			l.restoreFrom(snap)
			return err
		}
		return nil
	}
	if act.Kind == CorpRightsEntitlement {
		if esp := l.ShortPositions[act.EntitlementSymbol]; esp != nil && !esp.Qty.IsZero() {
			return ErrShortCorpActionConflict
		}
	}
	if act.Kind == CorpSplit && hasLong && pos.LockedQty.Ticks() > 0 {
		return ErrSharesLocked
	}
	if !hasLong && !hasShort {
		return nil
	}
	snap := l.Clone()
	if hasLong {
		if err := l.applyCorpActionUnchecked(pos, act); err != nil {
			l.restoreFrom(snap)
			return err
		}
	}
	if hasShort {
		if err := l.applyShortCorpActionUnchecked(sp, act); err != nil {
			l.restoreFrom(snap)
			return err
		}
	}
	return nil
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

func (l *Ledger) applyRightsExerciseUnchecked(entPos *Position, act CorpAction) error {
	if !validAccounting(l.Accounting) {
		return ErrInvalidAccounting
	}
	newSharesTicks, err := fixed.MulDivFloor(entPos.Qty.Ticks(), act.Num, act.Den)
	if err != nil {
		return err
	}
	newSharesWhole := newSharesTicks / fixed.Scale
	if newSharesWhole <= 0 {
		nextRealized, err := fixed.CheckedSub(l.RealizedPnL.Ticks(), entPos.CostBasisTicks)
		if err != nil {
			return err
		}
		l.RealizedPnL = fixed.NewCash(nextRealized)
		delete(l.Positions, act.EntitlementSymbol)
		return nil
	}
	newQty, err := fixed.QtyFromInt(newSharesWhole)
	if err != nil {
		return err
	}
	subCost, err := fixed.CalcNotionalCeil(act.CashPerShare, newQty)
	if err != nil {
		return err
	}
	if l.Cash.Ticks() < subCost.Ticks() {
		return ErrInsufficientCash
	}
	nextCash, err := fixed.CheckedSub(l.Cash.Ticks(), subCost.Ticks())
	if err != nil {
		return err
	}
	addedBasis, err := fixed.CheckedAdd(entPos.CostBasisTicks, subCost.Ticks())
	if err != nil {
		return err
	}
	uPos := l.Positions[act.Symbol]
	if uPos == nil {
		uPos = &Position{Symbol: act.Symbol}
		l.Positions[act.Symbol] = uPos
	}
	nextUQtyTicks, err := fixed.CheckedAdd(uPos.Qty.Ticks(), newQty.Ticks())
	if err != nil {
		return err
	}
	nextUQty, err := fixed.NewQty(nextUQtyTicks)
	if err != nil {
		return err
	}
	nextUBasis, err := fixed.CheckedAdd(uPos.CostBasisTicks, addedBasis)
	if err != nil {
		return err
	}
	if l.Accounting == AccountingFIFO {
		lotPrice, err := splitLotCostPrice(addedBasis, newQty.Ticks())
		if err != nil {
			return err
		}
		uPos.Lots = append(uPos.Lots, TaxLot{
			Qty:            newQty,
			CostPrice:      lotPrice,
			CostBasisTicks: addedBasis,
			AcquiredDate:   act.Date,
		})
	} else {
		uPos.Lots = nil
	}
	l.Cash = fixed.NewCash(nextCash)
	uPos.Qty = nextUQty
	uPos.CostBasisTicks = nextUBasis
	delete(l.Positions, act.EntitlementSymbol)
	return nil
}

func (l *Ledger) applyCorpActionUnchecked(pos *Position, act CorpAction) error {
	if !validAccounting(l.Accounting) {
		return ErrInvalidAccounting
	}
	switch act.Kind {
	case CorpCashDividend:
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
		if pos.CostBasisTicks < 0 {
			return ErrConservationDrift
		}
		if l.Accounting == AccountingFIFO {
			if err := verifyFIFOLotsMatchPosition(pos); err != nil {
				return err
			}
		} else if l.Accounting != AccountingAvgCost {
			return ErrInvalidAccounting
		}
		if act.Num == act.Den {
			return nil
		}
		bigS := big.NewInt(fixed.Scale)
		bigD := new(big.Int).Mul(bigS, big.NewInt(act.Den))
		bigNum := big.NewInt(act.Num)
		uTotal := new(big.Int).Mul(big.NewInt(pos.Qty.Ticks()), bigNum)
		wBig := new(big.Int)
		rBig := new(big.Int)
		wBig.QuoRem(uTotal, bigD, rBig)
		if rBig.Sign() > 0 && act.CashPerShare.Ticks() <= 0 {
			return ErrInvalidAction
		}
		var cilCashTicks int64
		if rBig.Sign() > 0 {
			cilNum := new(big.Int).Mul(big.NewInt(act.CashPerShare.Ticks()), rBig)
			cilBig := new(big.Int).Quo(cilNum, bigD)
			if !cilBig.IsInt64() {
				return fixed.ErrOverflow
			}
			cilCashTicks = cilBig.Int64()
		}
		if wBig.Sign() == 0 {
			pnl, err := fixed.CheckedSub(cilCashTicks, pos.CostBasisTicks)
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
			delete(l.Positions, act.Symbol)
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

		var cilBasis int64
		if l.Accounting == AccountingAvgCost {
			if rBig.Sign() > 0 && pos.CostBasisTicks > 0 {
				cbBig := new(big.Int).Mul(big.NewInt(pos.CostBasisTicks), rBig)
				cbBig.Quo(cbBig, uTotal)
				if !cbBig.IsInt64() {
					return fixed.ErrOverflow
				}
				cilBasis = cbBig.Int64()
			}
			pos.Lots = nil
		} else {
			uKeep := new(big.Int).Sub(uTotal, rBig)
			remKeep := new(big.Int).Set(uKeep)
			cPrev := big.NewInt(0)
			prevTicks := big.NewInt(0)
			var carryBasis int64
			var newLots []TaxLot
			for i := 0; i < len(pos.Lots); i++ {
				lot := pos.Lots[i]
				if remKeep.Sign() == 0 {
					cilBasis, err = fixed.CheckedAdd(cilBasis, lot.CostBasisTicks)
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
				lotTicksBig := new(big.Int).Sub(currTicks, prevTicks)
				cPrev = cCurr
				prevTicks = currTicks
				if !lotTicksBig.IsInt64() {
					return fixed.ErrOverflow
				}
				lotQtyTicks := lotTicksBig.Int64()

				keepB := lot.CostBasisTicks
				if take.Cmp(ui) < 0 {
					kbBig := new(big.Int).Mul(big.NewInt(lot.CostBasisTicks), take)
					kbBig.Quo(kbBig, ui)
					keepB = kbBig.Int64()
					lotCil := lot.CostBasisTicks - keepB
					cilBasis, err = fixed.CheckedAdd(cilBasis, lotCil)
					if err != nil {
						return err
					}
				}
				if lotQtyTicks == 0 {
					carryBasis, err = fixed.CheckedAdd(carryBasis, keepB)
					if err != nil {
						return err
					}
					continue
				}
				lotBasis, err := fixed.CheckedAdd(keepB, carryBasis)
				if err != nil {
					return err
				}
				carryBasis = 0
				lotQty, err := fixed.NewQty(lotQtyTicks)
				if err != nil {
					return err
				}
				cpPrice, err := splitLotCostPrice(lotBasis, lotQtyTicks)
				if err != nil {
					return err
				}
				newLots = append(newLots, TaxLot{
					Qty:            lotQty,
					CostPrice:      cpPrice,
					CostBasisTicks: lotBasis,
					AcquiredDate:   lot.AcquiredDate,
				})
			}
			if carryBasis > 0 {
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
			}
			pos.Lots = newLots
		}

		if rBig.Sign() > 0 {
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
		}
		nextBasis, err := fixed.CheckedSub(pos.CostBasisTicks, cilBasis)
		if err != nil {
			return err
		}
		pos.Qty = nextQty
		pos.CostBasisTicks = nextBasis
		return nil

	case CorpRightsEntitlement:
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
		if l.Accounting == AccountingFIFO {
			zeroP, _ := fixed.NewPrice(0)
			entPos.Lots = append(entPos.Lots, TaxLot{
				Qty:            entQty,
				CostPrice:      zeroP,
				CostBasisTicks: 0,
				AcquiredDate:   act.Date,
			})
		} else {
			entPos.Lots = nil
		}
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
	shortSyms := make([]string, 0, len(l.ShortPositions))
	for sym := range l.ShortPositions {
		shortSyms = append(shortSyms, sym)
	}
	sort.Strings(shortSyms)
	for _, sym := range shortSyms {
		sp := l.ShortPositions[sym]
		if sp == nil || sp.Qty.IsZero() {
			continue
		}
		mark, ok := marks[sym]
		if !ok {
			return fixed.Cash{}, fmt.Errorf("missing mark for short %s", sym)
		}
		val, err := fixed.CalcNotional(mark, sp.Qty)
		if err != nil {
			return fixed.Cash{}, err
		}
		total, err = fixed.CheckedSub(total, val.Ticks())
		if err != nil {
			return fixed.Cash{}, err
		}
	}
	return fixed.NewCash(total), nil
}

func (l *Ledger) VerifyConservation(marks map[string]fixed.Price) error {
	if !validAccounting(l.Accounting) {
		return fmt.Errorf("%w: %w: %d", ErrConservationDrift, ErrInvalidAccounting, l.Accounting)
	}
	lhs := big.NewInt(l.Cash.Ticks())
	cashPlusPending := big.NewInt(l.Cash.Ticks())
	committed := big.NewInt(l.Cash.Ticks())
	for i, p := range l.Pending {
		if p.Amount.Ticks() <= 0 {
			return fmt.Errorf("%w: non-positive pending settlement[%d] %d", ErrConservationDrift, i, p.Amount.Ticks())
		}
		amtBig := big.NewInt(p.Amount.Ticks())
		lhs.Add(lhs, amtBig)
		cashPlusPending.Add(cashPlusPending, amtBig)
		committed.Add(committed, amtBig)
	}
	syms := make([]string, 0, len(l.Positions))
	for sym := range l.Positions {
		syms = append(syms, sym)
	}
	sort.Strings(syms)
	for _, sym := range syms {
		if pos := l.Positions[sym]; pos != nil && pos.CostBasisTicks > 0 {
			committed.Add(committed, big.NewInt(pos.CostBasisTicks))
		}
	}
	if l.Cash.Ticks() < 0 {
		if len(l.ShortPositions) > 0 {
			return fmt.Errorf("%w: negative settled cash %d with open short positions", ErrConservationDrift, l.Cash.Ticks())
		}
		hasActivity := l.RealizedPnL.Ticks() != 0 ||
			l.FeesPaid.Ticks() != 0 ||
			l.TaxesPaid.Ticks() != 0 ||
			l.BorrowFeesPaid.Ticks() != 0 ||
			l.DivCompPaid.Ticks() != 0 ||
			l.InterestEarned.Ticks() != 0 ||
			l.DividendsEarned.Ticks() != 0
		coveredPending := len(l.Pending) > 0 && cashPlusPending.Sign() >= 0
		bootstrappedPos := !hasActivity && len(l.Positions) > 0 && committed.Sign() >= 0
		if l.InitialCash.Ticks() < 0 || (!coveredPending && !bootstrappedPos) {
			return fmt.Errorf("%w: negative settled cash %d", ErrConservationDrift, l.Cash.Ticks())
		}
	}
	unrealized := big.NewInt(0)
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
		if l.Accounting == AccountingAvgCost {
			if len(pos.Lots) != 0 {
				return fmt.Errorf("%w: %w: unexpected lots in avg-cost position %s", ErrConservationDrift, ErrLotMismatch, sym)
			}
		} else if l.Accounting == AccountingFIFO {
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
		} else {
			return fmt.Errorf("%w: %w: %d", ErrConservationDrift, ErrInvalidAccounting, l.Accounting)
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
	shortSyms := make([]string, 0, len(l.ShortPositions))
	for sym := range l.ShortPositions {
		shortSyms = append(shortSyms, sym)
	}
	sort.Strings(shortSyms)
	for _, sym := range shortSyms {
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
	rhs := big.NewInt(l.InitialCash.Ticks())
	rhs.Add(rhs, big.NewInt(l.RealizedPnL.Ticks()))
	rhs.Add(rhs, unrealized)
	rhs.Add(rhs, big.NewInt(l.InterestEarned.Ticks()))
	rhs.Add(rhs, big.NewInt(l.DividendsEarned.Ticks()))
	rhs.Sub(rhs, big.NewInt(l.FeesPaid.Ticks()))
	rhs.Sub(rhs, big.NewInt(l.TaxesPaid.Ticks()))
	rhs.Sub(rhs, big.NewInt(l.BorrowFeesPaid.Ticks()))
	rhs.Sub(rhs, big.NewInt(l.DivCompPaid.Ticks()))
	if lhs.Cmp(rhs) != 0 {
		diff := new(big.Int).Sub(lhs, rhs)
		return fmt.Errorf("%w: lhs=%s rhs=%s diff=%s ticks", ErrConservationDrift, lhs.String(), rhs.String(), diff.String())
	}
	return nil
}
