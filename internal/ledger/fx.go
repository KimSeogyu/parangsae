package ledger

import (
	"fmt"
	"math/big"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type FXConversion struct {
	From   Currency
	To     Currency
	Amount fixed.Cash
	FXRate fixed.Price
	Fee    fixed.Cash
}

type MarginSnapshot struct {
	AccountEquityBase       fixed.Cash
	InitialRequiredBase     fixed.Cash
	MaintenanceRequiredBase fixed.Cash
	AvailableMarginBase     fixed.Cash
	BelowMaintenance        bool
}

func (l *Ledger) DepositCurrency(ccy Currency, amount fixed.Cash) error {
	if !ValidCurrency(ccy) {
		return ErrInvalidCurrency
	}
	if amount.Ticks() < 0 {
		return fixed.ErrNegative
	}
	if amount.Ticks() == 0 {
		return ErrZeroNotional
	}
	snap := l.Clone()
	if ccy == l.effectiveBaseCurrency() {
		nextInit, err := fixed.CheckedAdd(l.InitialCash.Ticks(), amount.Ticks())
		if err != nil {
			l.restoreFrom(snap)
			return err
		}
		if err := l.addCashCurrencyUnchecked(ccy, amount.Ticks()); err != nil {
			l.restoreFrom(snap)
			return err
		}
		l.InitialCash = fixed.NewCash(nextInit)
		return nil
	}
	if err := l.addCashCurrencyUnchecked(ccy, amount.Ticks()); err != nil {
		l.restoreFrom(snap)
		return err
	}
	if err := addCurrencyMap(&l.InitialByCurrency, ccy, amount.Ticks()); err != nil {
		l.restoreFrom(snap)
		return err
	}
	return nil
}

func (l *Ledger) ConvertFX(conv FXConversion) error {
	if !ValidCurrency(conv.From) || !ValidCurrency(conv.To) || conv.From == conv.To {
		return ErrInvalidCurrency
	}
	if conv.Amount.Ticks() < 0 || conv.Fee.Ticks() < 0 {
		return fixed.ErrNegative
	}
	if conv.Amount.Ticks() == 0 {
		return ErrZeroNotional
	}
	if conv.FXRate.IsZero() {
		return ErrZeroPrice
	}
	outflow, err := fixed.CheckedAdd(conv.Amount.Ticks(), conv.Fee.Ticks())
	if err != nil {
		return err
	}
	inflow, err := fixed.MulDivTrunc(conv.Amount.Ticks(), conv.FXRate.Ticks(), fixed.Scale)
	if err != nil {
		return err
	}
	if inflow <= 0 {
		return ErrZeroNotional
	}
	snap := l.Clone()
	if err := l.applyFXUnchecked(conv.From, conv.To, outflow, inflow); err != nil {
		l.restoreFrom(snap)
		return err
	}
	return nil
}

func (l *Ledger) applyFXUnchecked(from, to Currency, outflow, inflow int64) error {
	if err := l.debitCashCurrency(from, outflow); err != nil {
		return err
	}
	if err := l.addCashCurrencyUnchecked(to, inflow); err != nil {
		return err
	}
	if err := addCurrencyMap(&l.FXFlowByCurrency, from, -outflow); err != nil {
		return err
	}
	return addCurrencyMap(&l.FXFlowByCurrency, to, inflow)
}

func (l *Ledger) MarginStatus(marks map[string]fixed.Price, fxRates map[Currency]fixed.Price) (MarginSnapshot, error) {
	ccys := l.activeCurrencies()
	eqNum := new(big.Int)
	for _, c := range ccys {
		rateTicks, err := l.resolveFXRate(c, fxRates)
		if err != nil {
			return MarginSnapshot{}, err
		}
		eqC, err := l.currencyEquity(c, marks)
		if err != nil {
			return MarginSnapshot{}, err
		}
		eqNum.Add(eqNum, new(big.Int).Mul(big.NewInt(eqC), big.NewInt(rateTicks)))
	}
	initBase, maintBase, err := l.sumDerivMarginsBase(marks, fxRates)
	if err != nil {
		return MarginSnapshot{}, err
	}
	eqNum.Quo(eqNum, big.NewInt(fixed.Scale))
	if !eqNum.IsInt64() {
		return MarginSnapshot{}, fixed.ErrOverflow
	}
	eqBase := eqNum.Int64()
	avail, err := fixed.CheckedSub(eqBase, initBase)
	if err != nil {
		return MarginSnapshot{}, err
	}
	return MarginSnapshot{
		AccountEquityBase:       fixed.NewCash(eqBase),
		InitialRequiredBase:     fixed.NewCash(initBase),
		MaintenanceRequiredBase: fixed.NewCash(maintBase),
		AvailableMarginBase:     fixed.NewCash(avail),
		BelowMaintenance:        eqBase < maintBase,
	}, nil
}

func (l *Ledger) sumDerivMarginsBase(marks map[string]fixed.Price, fxRates map[Currency]fixed.Price) (int64, int64, error) {
	var initTotal, maintTotal int64
	var buf [heldSymbolsHint]string
	for _, sym := range appendSortedKeys(buf[:0], l.DerivPositions) {
		initBase, maintBase, err := l.derivPositionMarginsBase(sym, marks, fxRates)
		if err != nil {
			return 0, 0, err
		}
		initTotal, err = fixed.CheckedAdd(initTotal, initBase)
		if err != nil {
			return 0, 0, err
		}
		maintTotal, err = fixed.CheckedAdd(maintTotal, maintBase)
		if err != nil {
			return 0, 0, err
		}
	}
	return initTotal, maintTotal, nil
}

func (l *Ledger) derivPositionMarginsBase(sym string, marks map[string]fixed.Price, fxRates map[Currency]fixed.Price) (int64, int64, error) {
	pos := l.DerivPositions[sym]
	spec, ok := l.Contracts[sym]
	if !ok {
		return 0, 0, ErrUnknownContract
	}
	mark, ok := marks[sym]
	if !ok || mark.IsZero() {
		return 0, 0, fmt.Errorf("%w: %s", ErrMissingMark, sym)
	}
	rateTicks, err := l.resolveFXRate(spec.QuoteCurrency, fxRates)
	if err != nil {
		return 0, 0, err
	}
	absQty, err := pos.SignedQty.Abs()
	if err != nil {
		return 0, 0, err
	}
	notional, err := mulPriceQtyRatio(mark.Ticks(), absQty.Ticks(), spec.Multiplier.Ticks(), true)
	if err != nil {
		return 0, 0, err
	}
	initBase, err := scaleMarginBase(notional, spec.InitialMarginBps.Int64(), rateTicks)
	if err != nil {
		return 0, 0, err
	}
	maintBase, err := scaleMarginBase(notional, spec.MaintenanceMarginBps.Int64(), rateTicks)
	if err != nil {
		return 0, 0, err
	}
	return initBase, maintBase, nil
}

func scaleMarginBase(notional, bps, rateTicks int64) (int64, error) {
	mC, err := fixed.MulDivCeil(notional, bps, fixed.BpsDenom)
	if err != nil {
		return 0, err
	}
	return fixed.MulDivCeil(mC, rateTicks, fixed.Scale)
}

func calcFundingTicks(pos *DerivPosition, markPrice fixed.Price, mult fixed.Ratio, fundingRateTicks int64) (int64, error) {
	num := big.NewInt(-pos.SignedQty.Ticks())
	num.Mul(num, big.NewInt(markPrice.Ticks()))
	num.Mul(num, big.NewInt(mult.Ticks()))
	num.Mul(num, big.NewInt(fundingRateTicks))
	scaleCube := big.NewInt(fixed.Scale)
	scaleCube.Mul(scaleCube, big.NewInt(fixed.Scale))
	scaleCube.Mul(scaleCube, big.NewInt(fixed.Scale))
	num.Quo(num, scaleCube)
	if !num.IsInt64() {
		return 0, fixed.ErrOverflow
	}
	return num.Int64(), nil
}

func (l *Ledger) applyDerivCloseAttribution(ccy Currency, netCash, pnlTicks, feeTicks int64) error {
	if err := l.addCashCurrencyUnchecked(ccy, netCash); err != nil {
		return err
	}
	if err := addCurrencyMap(&l.RealizedByCurrency, ccy, pnlTicks); err != nil {
		return err
	}
	return addCurrencyMap(&l.FeesByCurrency, ccy, feeTicks)
}

func (l *Ledger) validateContractActive(symbol string, date timeline.Date) (ContractSpec, error) {
	if symbol == "" {
		return ContractSpec{}, ErrInvalidAction
	}
	spec, ok := l.Contracts[symbol]
	if !ok {
		return ContractSpec{}, ErrUnknownContract
	}
	if !spec.IsPerpetual && !spec.Expiry.IsZero() && !date.IsZero() && date.After(spec.Expiry) {
		return ContractSpec{}, ErrInvalidAction
	}
	return spec, nil
}

func (l *Ledger) currencyEquity(ccy Currency, marks map[string]fixed.Price) (int64, error) {
	var eq int64
	if ccy == l.effectiveBaseCurrency() {
		spotEq, err := l.Equity(marks)
		if err != nil {
			return 0, err
		}
		pendingExtra, err := pendingSliceSum(l.PendingByCurrency[ccy])
		if err != nil {
			return 0, err
		}
		eq, err = fixed.CheckedAdd(spotEq.Ticks(), pendingExtra)
		if err != nil {
			return 0, err
		}
	} else {
		pendingC, err := pendingSliceSum(l.PendingByCurrency[ccy])
		if err != nil {
			return 0, err
		}
		eq, err = fixed.CheckedAdd(l.CashOf(ccy).Ticks(), pendingC)
		if err != nil {
			return 0, err
		}
	}
	return l.addDerivCurrencyEquity(ccy, eq, marks)
}

func (l *Ledger) addDerivCurrencyEquity(ccy Currency, eq int64, marks map[string]fixed.Price) (int64, error) {
	var buf [heldSymbolsHint]string
	for _, sym := range appendSortedKeys(buf[:0], l.DerivPositions) {
		pos := l.DerivPositions[sym]
		spec, ok := l.Contracts[sym]
		if !ok {
			return 0, ErrUnknownContract
		}
		if spec.QuoteCurrency != ccy {
			continue
		}
		mark, ok := marks[sym]
		if !ok || mark.IsZero() {
			return 0, fmt.Errorf("%w: %s", ErrMissingMark, sym)
		}
		unr, err := calcDerivUnrealizedPnL(pos, mark, spec.Multiplier)
		if err != nil {
			return 0, err
		}
		eq, err = fixed.CheckedAdd(eq, pos.SettledMargin.Ticks())
		if err != nil {
			return 0, err
		}
		eq, err = fixed.CheckedAdd(eq, unr)
		if err != nil {
			return 0, err
		}
	}
	return eq, nil
}
