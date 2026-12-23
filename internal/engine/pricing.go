package engine

import (
	"errors"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

type fillNotionalReq struct {
	led    *ledger.Ledger
	symbol string
	isBuy  bool
	price  fixed.Price
	qty    fixed.Qty
}

func calcPositiveNotionalCeil(price fixed.Price, qtyTicks int64) (fixed.Notional, error) {
	q, err := fixed.NewQty(qtyTicks)
	if err != nil {
		return fixed.Notional{}, err
	}
	n, err := fixed.CalcNotionalCeil(price, q)
	if err != nil {
		return fixed.Notional{}, err
	}
	if n.Ticks() <= 0 {
		return fixed.Notional{}, ledger.ErrZeroNotional
	}
	return n, nil
}

func calcPositiveNotionalFloor(price fixed.Price, qtyTicks int64) (fixed.Notional, error) {
	q, err := fixed.NewQty(qtyTicks)
	if err != nil {
		return fixed.Notional{}, err
	}
	n, err := fixed.CalcNotionalFloor(price, q)
	if err != nil {
		return fixed.Notional{}, err
	}
	if n.Ticks() <= 0 {
		return fixed.Notional{}, ledger.ErrZeroNotional
	}
	return n, nil
}

func isBelowOneTick(price fixed.Price, qtyTicks int64) bool {
	_, err := calcPositiveNotionalFloor(price, qtyTicks)
	return errors.Is(err, ledger.ErrZeroNotional)
}

func calcBuyNotional(req fillNotionalReq) (fixed.Notional, error) {
	sp := req.led.ShortPositions[req.symbol]
	if sp == nil || sp.Qty.IsZero() {
		return calcPositiveNotionalCeil(req.price, req.qty.Ticks())
	}
	coverTicks := min(req.qty.Ticks(), sp.Qty.Ticks())
	coverNotional, err := calcPositiveNotionalCeil(req.price, coverTicks)
	if err != nil {
		return fixed.Notional{}, err
	}
	remTicks := req.qty.Ticks() - coverTicks
	if remTicks == 0 {
		return coverNotional, nil
	}
	longNotional, err := calcPositiveNotionalCeil(req.price, remTicks)
	if err != nil {
		return fixed.Notional{}, err
	}
	combined, err := fixed.CheckedAdd(coverNotional.Ticks(), longNotional.Ticks())
	if err != nil {
		return fixed.Notional{}, err
	}
	return fixed.NewNotional(combined)
}

func calcSellNotional(req fillNotionalReq) (fixed.Notional, error) {
	var longSellTicks int64
	if pos := req.led.Positions[req.symbol]; pos != nil && !pos.Qty.IsZero() {
		longSellTicks = min(req.qty.Ticks(), pos.Qty.Ticks())
	}
	var longTicks, shortTicks int64
	if longSellTicks > 0 {
		n, err := calcPositiveNotionalFloor(req.price, longSellTicks)
		if err != nil {
			return fixed.Notional{}, err
		}
		longTicks = n.Ticks()
	}
	if shortOpenTicks := req.qty.Ticks() - longSellTicks; shortOpenTicks > 0 {
		n, err := calcPositiveNotionalFloor(req.price, shortOpenTicks)
		if err != nil {
			return fixed.Notional{}, err
		}
		shortTicks = n.Ticks()
	}
	combined, err := fixed.CheckedAdd(longTicks, shortTicks)
	if err != nil {
		return fixed.Notional{}, err
	}
	if combined <= 0 {
		return fixed.Notional{}, ledger.ErrZeroNotional
	}
	return fixed.NewNotional(combined)
}

func calcFillNotional(req fillNotionalReq) (fixed.Notional, error) {
	if req.isBuy {
		return calcBuyNotional(req)
	}
	return calcSellNotional(req)
}
