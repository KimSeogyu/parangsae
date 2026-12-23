package ledger

import (
	"math/big"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func calcLongSellTicks(pos *Position, ev FillEvent) (int64, error) {
	if pos == nil || pos.Qty.IsZero() {
		if !ev.AllowShort {
			return 0, ErrInsufficientShares
		}
		return 0, nil
	}
	if pos.LockedQty.Ticks() > 0 && ev.Qty.Ticks() > pos.Qty.Ticks()-pos.LockedQty.Ticks() {
		return 0, ErrSharesLocked
	}
	if pos.Qty.Ticks() >= ev.Qty.Ticks() {
		return ev.Qty.Ticks(), nil
	}
	if ev.AllowShort {
		return pos.Qty.Ticks(), nil
	}
	return 0, ErrInsufficientShares
}

func (l *Ledger) sellLongPosition(pos *Position, ev FillEvent, longSellTicks int64) (int64, error) {
	longSellQty, err := fixed.NewQty(longSellTicks)
	if err != nil {
		return 0, err
	}
	longNotional, err := fixed.CalcNotionalFloor(ev.Price, longSellQty)
	if err != nil {
		return 0, err
	}
	if longNotional.Ticks() <= 0 {
		return 0, ErrZeroNotional
	}
	removedBasis, err := consumePositionLots(pos, longSellQty, l.Accounting)
	if err != nil {
		return 0, err
	}
	grossPnL, err := fixed.CheckedSub(longNotional.Ticks(), removedBasis)
	if err != nil {
		return 0, err
	}
	nextRealized, err := fixed.CheckedAdd(l.RealizedPnL.Ticks(), grossPnL)
	if err != nil {
		return 0, err
	}
	l.RealizedPnL = fixed.NewCash(nextRealized)
	if pos.Qty.IsZero() {
		delete(l.Positions, ev.Symbol)
	}
	return longNotional.Ticks(), nil
}

func (l *Ledger) openShortFromSell(ev FillEvent, shortOpenTicks int64) (int64, error) {
	shortQty, err := fixed.NewQty(shortOpenTicks)
	if err != nil {
		return 0, err
	}
	shortNotional, err := fixed.CalcNotionalFloor(ev.Price, shortQty)
	if err != nil {
		return 0, err
	}
	if shortNotional.Ticks() <= 0 {
		return 0, ErrZeroNotional
	}
	if err := l.applyShortOpenUnchecked(ev, shortQty, shortNotional.Ticks()); err != nil {
		return 0, err
	}
	return shortNotional.Ticks(), nil
}

type sellSettlement struct {
	longSellTicks     int64
	shortOpenTicks    int64
	longNotionalTicks int64
	netProceeds       int64
	totalCost         int64
}

func (l *Ledger) addCashChecked(delta int64) error {
	nextCash, err := fixed.CheckedAdd(l.Cash.Ticks(), delta)
	if err != nil {
		return err
	}
	if nextCash < 0 {
		return ErrInsufficientCash
	}
	l.Cash = fixed.NewCash(nextCash)
	return nil
}

func (l *Ledger) settleSplitSellProceeds(ev FillEvent, s sellSettlement) error {
	longCost, err := fixed.MulDivTrunc(s.totalCost, s.longSellTicks, ev.Qty.Ticks())
	if err != nil {
		return err
	}
	longNetProceeds, err := fixed.CheckedSub(s.longNotionalTicks, longCost)
	if err != nil {
		return err
	}
	if longNetProceeds <= 0 {
		return l.addCashChecked(s.netProceeds)
	}
	shortNetProceeds, err := fixed.CheckedSub(s.netProceeds, longNetProceeds)
	if err != nil {
		return err
	}
	l.Pending = append(l.Pending, PendingSettlement{
		SettleDate: ev.SettleDate,
		Amount:     fixed.NewCash(longNetProceeds),
		Tag:        ev.Symbol,
	})
	return l.addCashChecked(shortNetProceeds)
}

func (l *Ledger) settleImmediateProceeds(netProceeds, shortOpenTicks int64) error {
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
	return nil
}

func (l *Ledger) applySellFill(ev FillEvent, totalCost int64) error {
	pos := l.Positions[ev.Symbol]
	longSellTicks, err := calcLongSellTicks(pos, ev)
	if err != nil {
		return err
	}
	var longNotionalTicks int64
	if longSellTicks > 0 {
		longNotionalTicks, err = l.sellLongPosition(pos, ev, longSellTicks)
		if err != nil {
			return err
		}
	}
	shortOpenTicks := ev.Qty.Ticks() - longSellTicks
	var shortNotionalTicks int64
	if shortOpenTicks > 0 {
		shortNotionalTicks, err = l.openShortFromSell(ev, shortOpenTicks)
		if err != nil {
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
		return l.settleSplitSellProceeds(ev, sellSettlement{
			longSellTicks:     longSellTicks,
			shortOpenTicks:    shortOpenTicks,
			longNotionalTicks: longNotionalTicks,
			netProceeds:       netProceeds,
			totalCost:         totalCost,
		})
	}
	if netProceeds > 0 && ev.SettleDate.After(ev.Date) && shortOpenTicks == 0 {
		l.Pending = append(l.Pending, PendingSettlement{
			SettleDate: ev.SettleDate,
			Amount:     fixed.NewCash(netProceeds),
			Tag:        ev.Symbol,
		})
		return nil
	}
	return l.settleImmediateProceeds(netProceeds, shortOpenTicks)
}
