package execution

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func orderQuoteCurrency(req OrderRequest) (ledger.Currency, error) {
	ccy, err := marketQuoteCurrency(req.Market)
	if err != nil {
		return "", err
	}
	if req.QuoteCurrency != "" && req.QuoteCurrency != ccy {
		return "", fmt.Errorf("%w: quote currency %q disagrees with %s of market %d", ErrInvalidOrder, req.QuoteCurrency, ccy, req.Market)
	}
	return ccy, nil
}

func marketQuoteCurrency(market instrument.Market) (ledger.Currency, error) {
	switch market {
	case 0, instrument.MarketKRXKOSPI, instrument.MarketKRXKOSDAQ, instrument.MarketKRXETF:
		return ledger.CurrencyKRW, nil
	case instrument.MarketUS:
		return ledger.CurrencyUSD, nil
	case instrument.MarketCryptoSpot, instrument.MarketCryptoPerp:
		return ledger.CurrencyUSDT, nil
	default:
		return "", fmt.Errorf("%w: unknown market %d", ErrInvalidOrder, market)
	}
}

func (g *GuardedExecutor) checkOrderNotionalCapLocked(req OrderRequest, notional fixed.Notional) error {
	quoteCcy, err := orderQuoteCurrency(req)
	if err != nil {
		return err
	}
	ccyCap := g.flags.MaxOrderNotionalByCurrency[quoteCcy]
	if ccyCap.Ticks() > 0 && notional.Ticks() > ccyCap.Ticks() {
		return fmt.Errorf("%w: %s notional=%d cap=%d", ErrOrderNotionalCap, quoteCcy, notional.Ticks(), ccyCap.Ticks())
	}
	if g.flags.MaxOrderKRW.Ticks() <= 0 {
		if g.flags.Mode == ModeLive && ccyCap.Ticks() <= 0 {
			return fmt.Errorf("%w: live order in %s has no notional cap", ErrOrderNotionalCap, quoteCcy)
		}
		return nil
	}
	baseCcy := g.flags.BaseCurrency
	if baseCcy == "" {
		baseCcy = ledger.CurrencyKRW
	}
	if quoteCcy == baseCcy {
		if notional.Ticks() > g.flags.MaxOrderKRW.Ticks() {
			return fmt.Errorf("%w: notional=%d cap=%d", ErrOrderNotionalCap, notional.Ticks(), g.flags.MaxOrderKRW.Ticks())
		}
		return nil
	}
	return g.checkFXConvertedBaseCapLocked(fxCapCheck{
		req: req, quoteCcy: quoteCcy, baseCcy: baseCcy, notional: notional, ccyCap: ccyCap,
	})
}

type fxCapCheck struct {
	req      OrderRequest
	quoteCcy ledger.Currency
	baseCcy  ledger.Currency
	notional fixed.Notional
	ccyCap   fixed.Notional
}

func (g *GuardedExecutor) checkFXConvertedBaseCapLocked(fc fxCapCheck) error {
	fxTicks := fc.req.FXRateToBase.Ticks()
	if fxTicks <= 0 {
		fxTicks = g.flags.FXRatesToBase[fc.quoteCcy].Ticks()
	}
	if fxTicks <= 0 {
		if fc.ccyCap.Ticks() > 0 {
			return nil
		}
		return fmt.Errorf("%w: missing FX rate for %s to %s cap", ErrOrderNotionalCap, fc.quoteCcy, fc.baseCcy)
	}
	baseNotional, err := fixed.MulDivCeil(fc.notional.Ticks(), fxTicks, fixed.Scale)
	if err != nil {
		return fmt.Errorf("%w: fx conversion overflow for %s", ErrOrderNotionalCap, fc.quoteCcy)
	}
	if baseNotional > g.flags.MaxOrderKRW.Ticks() {
		return fmt.Errorf("%w: converted %s notional=%d cap=%d", ErrOrderNotionalCap, fc.baseCcy, baseNotional, g.flags.MaxOrderKRW.Ticks())
	}
	return nil
}

func reducibleExposureTicks(local *ledger.Ledger, symbol string, side ledger.Side) (int64, error) {
	if side == ledger.SideSell {
		return reducibleLongTicks(local, symbol)
	}
	return reducibleShortTicks(local, symbol)
}

func reducibleLongTicks(local *ledger.Ledger, symbol string) (int64, error) {
	var total int64
	if pos := local.Positions[symbol]; pos != nil && pos.Qty.Ticks() > 0 {
		total = pos.Qty.Ticks()
	}
	if dpos := local.DerivPositions[symbol]; dpos != nil && dpos.SignedQty.Ticks() > 0 {
		return fixed.CheckedAdd(total, dpos.SignedQty.Ticks())
	}
	return total, nil
}

func reducibleShortTicks(local *ledger.Ledger, symbol string) (int64, error) {
	var total int64
	if sp := local.ShortPositions[symbol]; sp != nil && sp.Qty.Ticks() > 0 {
		total = sp.Qty.Ticks()
	}
	if dpos := local.DerivPositions[symbol]; dpos != nil && dpos.SignedQty.Ticks() < 0 {
		absShort, err := dpos.SignedQty.Abs()
		if err != nil {
			return 0, err
		}
		return fixed.CheckedAdd(total, absShort.Ticks())
	}
	return total, nil
}

func (g *GuardedExecutor) workingReduceRemainingLocked(symbol string, reduceSide ledger.Side) (int64, error) {
	var workingRem int64
	for _, e := range g.orders {
		if e.Symbol != symbol || !isOpenAtVenueLocal(e) {
			continue
		}
		if e.Side != reduceSide {
			return 0, fmt.Errorf("%w: working opposite order exists on %s", ErrReduceOnlyViolation, symbol)
		}
		rem := e.OrderQty.Ticks() - e.FilledQty.Ticks()
		if rem <= 0 {
			continue
		}
		var err error
		workingRem, err = fixed.CheckedAdd(workingRem, rem)
		if err != nil {
			return 0, err
		}
	}
	return workingRem, nil
}
