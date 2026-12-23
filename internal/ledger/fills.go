package ledger

import "github.com/KimSeogyu/parangsae/internal/fixed"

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
	rollback := l.beginFill(ev.Symbol)
	if err := l.applyFillUnchecked(ev); err != nil {
		rollback.undo(l)
		return err
	}
	return nil
}

func (l *Ledger) addFeesAndTaxes(ev FillEvent) error {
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

func (l *Ledger) debitCash(outflow int64) error {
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
	return nil
}

func (l *Ledger) addLongPosition(ev FillEvent, qty fixed.Qty, notionalTicks int64) error {
	pos := l.Positions[ev.Symbol]
	if pos == nil {
		pos = &Position{Symbol: ev.Symbol}
		l.Positions[ev.Symbol] = pos
	}
	nextQtyTicks, err := fixed.CheckedAdd(pos.Qty.Ticks(), qty.Ticks())
	if err != nil {
		return err
	}
	nextQty, err := fixed.NewQty(nextQtyTicks)
	if err != nil {
		return err
	}
	nextBasis, err := fixed.CheckedAdd(pos.CostBasisTicks, notionalTicks)
	if err != nil {
		return err
	}
	pos.Qty = nextQty
	pos.CostBasisTicks = nextBasis
	if l.Accounting == AccountingFIFO {
		pos.Lots = append(pos.Lots, TaxLot{
			Qty:            qty,
			CostPrice:      ev.Price,
			CostBasisTicks: notionalTicks,
			AcquiredDate:   ev.Date,
		})
	}
	return nil
}

func (l *Ledger) coverShortPosition(symbol string, sp *ShortPosition, price fixed.Price, coverQty fixed.Qty) (int64, error) {
	coverNotional, err := fixed.CalcNotionalCeil(price, coverQty)
	if err != nil {
		return 0, err
	}
	if coverNotional.Ticks() <= 0 {
		return 0, ErrZeroNotional
	}
	removedBasis, err := consumeShortLotsFIFO(sp, coverQty)
	if err != nil {
		return 0, err
	}
	grossPnL, err := fixed.CheckedSub(removedBasis, coverNotional.Ticks())
	if err != nil {
		return 0, err
	}
	nextRealized, err := fixed.CheckedAdd(l.RealizedPnL.Ticks(), grossPnL)
	if err != nil {
		return 0, err
	}
	l.RealizedPnL = fixed.NewCash(nextRealized)
	if sp.Qty.IsZero() {
		delete(l.ShortPositions, symbol)
	}
	return coverNotional.Ticks(), nil
}

func calcPositiveNotionalCeil(price fixed.Price, qty fixed.Qty) (int64, error) {
	notional, err := fixed.CalcNotionalCeil(price, qty)
	if err != nil {
		return 0, err
	}
	if notional.Ticks() <= 0 {
		return 0, ErrZeroNotional
	}
	return notional.Ticks(), nil
}

func (l *Ledger) applyBuyOpenOnly(ev FillEvent, totalCost int64) error {
	notionalTicks, err := calcPositiveNotionalCeil(ev.Price, ev.Qty)
	if err != nil {
		return err
	}
	outflow, err := fixed.CheckedAdd(notionalTicks, totalCost)
	if err != nil {
		return err
	}
	if err := l.debitCash(outflow); err != nil {
		return err
	}
	return l.addLongPosition(ev, ev.Qty, notionalTicks)
}

func (l *Ledger) applyBuyWithShortCover(ev FillEvent, sp *ShortPosition, totalCost int64) error {
	coverTicks := min(ev.Qty.Ticks(), sp.Qty.Ticks())
	coverQty, err := fixed.NewQty(coverTicks)
	if err != nil {
		return err
	}
	coverNotionalTicks, err := l.coverShortPosition(ev.Symbol, sp, ev.Price, coverQty)
	if err != nil {
		return err
	}
	remBuyTicks := ev.Qty.Ticks() - coverTicks
	if remBuyTicks == 0 {
		outflow, err := fixed.CheckedAdd(coverNotionalTicks, totalCost)
		if err != nil {
			return err
		}
		return l.debitCash(outflow)
	}
	longQty, err := fixed.NewQty(remBuyTicks)
	if err != nil {
		return err
	}
	longNotionalTicks, err := calcPositiveNotionalCeil(ev.Price, longQty)
	if err != nil {
		return err
	}
	combinedNotional, err := fixed.CheckedAdd(coverNotionalTicks, longNotionalTicks)
	if err != nil {
		return err
	}
	outflow, err := fixed.CheckedAdd(combinedNotional, totalCost)
	if err != nil {
		return err
	}
	if err := l.debitCash(outflow); err != nil {
		return err
	}
	return l.addLongPosition(ev, longQty, longNotionalTicks)
}

func (l *Ledger) applyBuyFill(ev FillEvent, totalCost int64) error {
	sp := l.ShortPositions[ev.Symbol]
	if sp == nil || sp.Qty.IsZero() {
		return l.applyBuyOpenOnly(ev, totalCost)
	}
	return l.applyBuyWithShortCover(ev, sp, totalCost)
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
		err = l.applyBuyFill(ev, totalCost)
	} else {
		err = l.applySellFill(ev, totalCost)
	}
	if err != nil {
		return err
	}
	return l.addFeesAndTaxes(ev)
}
