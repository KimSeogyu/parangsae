package ledger

import (
	"errors"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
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

type shortConsumeState struct {
	toCover      int64
	basisRemoved int64
	newLots      []ShortLot
}

func (s *shortConsumeState) consumeLot(lot ShortLot) error {
	if s.toCover == 0 {
		s.newLots = append(s.newLots, lot)
		return nil
	}
	if lot.Qty.Ticks() <= s.toCover {
		var err error
		s.basisRemoved, err = fixed.CheckedAdd(s.basisRemoved, lot.ProceedsBasisTicks)
		if err != nil {
			return err
		}
		s.toCover -= lot.Qty.Ticks()
		return nil
	}
	partBasis, err := fixed.MulDivFloor(lot.ProceedsBasisTicks, s.toCover, lot.Qty.Ticks())
	if err != nil {
		return err
	}
	remBasis, err := fixed.CheckedSub(lot.ProceedsBasisTicks, partBasis)
	if err != nil {
		return err
	}
	s.basisRemoved, err = fixed.CheckedAdd(s.basisRemoved, partBasis)
	if err != nil {
		return err
	}
	leftQty, err := fixed.NewQty(lot.Qty.Ticks() - s.toCover)
	if err != nil {
		return err
	}
	lot.Qty = leftQty
	lot.ProceedsBasisTicks = remBasis
	s.newLots = append(s.newLots, lot)
	s.toCover = 0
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
	state := shortConsumeState{toCover: coverQty.Ticks()}
	for _, lot := range sp.Lots {
		if err := state.consumeLot(lot); err != nil {
			return 0, err
		}
	}
	if state.toCover != 0 {
		return 0, ErrInsufficientShares
	}
	nextBasis, err := fixed.CheckedSub(sp.ProceedsBasisTicks, state.basisRemoved)
	if err != nil {
		return 0, err
	}
	nextQty, err := fixed.NewQty(remQtyTicks)
	if err != nil {
		return 0, err
	}
	sp.Qty = nextQty
	sp.ProceedsBasisTicks = nextBasis
	sp.Lots = state.newLots
	return state.basisRemoved, nil
}

func (l *Ledger) chargeShortLotBorrowFee(lot ShortLot, mark fixed.Price, days, denom int64) error {
	if lot.BorrowFeeBps.Int64() <= 0 {
		return nil
	}
	notional, err := fixed.CalcNotionalCeil(mark, lot.Qty)
	if err != nil {
		return err
	}
	num, err := fixed.CheckedMul(lot.BorrowFeeBps.Int64(), days)
	if err != nil {
		return err
	}
	feeTicks, err := fixed.MulDivCeil(notional.Ticks(), num, denom)
	if err != nil || feeTicks <= 0 {
		return err
	}
	nextCash, err := fixed.CheckedSub(l.Cash.Ticks(), feeTicks)
	if err != nil {
		return err
	}
	if nextCash < 0 {
		return ErrInsufficientCash
	}
	nextBorrow, err := fixed.CheckedAdd(l.BorrowFeesPaid.Ticks(), feeTicks)
	if err != nil {
		return err
	}
	l.Cash = fixed.NewCash(nextCash)
	l.BorrowFeesPaid = fixed.NewCash(nextBorrow)
	return nil
}

func (l *Ledger) accrueShortSymbolFees(sym string, marks map[string]fixed.Price, days, denom int64) error {
	sp := l.ShortPositions[sym]
	if sp == nil || sp.Qty.IsZero() {
		return nil
	}
	mark, ok := marks[sym]
	if !ok {
		return ErrConservationDrift
	}
	if mark.IsZero() {
		return nil
	}
	for _, lot := range sp.Lots {
		if err := l.chargeShortLotBorrowFee(lot, mark, days, denom); err != nil {
			return err
		}
	}
	return nil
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
	var buf [heldSymbolsHint]string
	for _, sym := range appendSortedKeys(buf[:0], l.ShortPositions) {
		if err := l.accrueShortSymbolFees(sym, marks, days, denom); err != nil {
			l.restoreFrom(snap)
			return err
		}
	}
	return nil
}
