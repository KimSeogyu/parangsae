package ledger

import (
	"fmt"
	"math/big"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func (l *Ledger) Liquidate(symbol string, markPrice fixed.Price, feeBps fixed.Bps) error {
	if symbol == "" {
		return ErrInvalidAction
	}
	if markPrice.IsZero() {
		return ErrZeroPrice
	}
	if feeBps.Int64() < 0 {
		return fixed.ErrNegative
	}
	if feeBps.Int64() > fixed.BpsDenom {
		return fixed.ErrInvalidBps
	}
	spec, ok := l.Contracts[symbol]
	if !ok {
		return ErrUnknownContract
	}
	pos := l.DerivPositions[symbol]
	if pos == nil || pos.SignedQty.IsZero() {
		return ErrNoPosition
	}
	snap := l.Clone()
	if err := l.liquidateUnchecked(spec, pos, markPrice, feeBps); err != nil {
		l.restoreFrom(snap)
		return err
	}
	return nil
}

func (l *Ledger) liquidateUnchecked(spec ContractSpec, pos *DerivPosition, markPrice fixed.Price, feeBps fixed.Bps) error {
	absQty, err := pos.SignedQty.Abs()
	if err != nil {
		return err
	}
	realizedPnL, err := calcDerivRealizedPnL(pos, markPrice, absQty.Ticks(), spec.Multiplier)
	if err != nil {
		return err
	}
	notional, err := mulPriceQtyRatio(markPrice.Ticks(), absQty.Ticks(), spec.Multiplier.Ticks(), true)
	if err != nil {
		return err
	}
	liqFee, err := fixed.MulDivCeil(notional, feeBps.Int64(), fixed.BpsDenom)
	if err != nil {
		return err
	}
	grossCash, err := fixed.CheckedAdd(pos.SettledMargin.Ticks(), realizedPnL)
	if err != nil {
		return err
	}
	cashDelta, err := fixed.CheckedSub(grossCash, liqFee)
	if err != nil {
		return err
	}
	if err := l.applyDerivCloseAttribution(spec.QuoteCurrency, cashDelta, realizedPnL, liqFee); err != nil {
		return err
	}
	delete(l.DerivPositions, spec.Symbol)
	return l.verifyCurrencyAfterLiquidation(spec.QuoteCurrency)
}

func (l *Ledger) verifyCurrencyAfterLiquidation(ccy Currency) error {
	marks := make(map[string]fixed.Price)
	unitPx, _ := fixed.PriceFromInt(1)
	if ccy == l.effectiveBaseCurrency() {
		for sym := range l.Positions {
			marks[sym] = unitPx
		}
		for sym := range l.ShortPositions {
			marks[sym] = unitPx
		}
	}
	for sym, pos := range l.DerivPositions {
		if spec, ok := l.Contracts[sym]; ok && spec.QuoteCurrency == ccy {
			marks[sym] = pos.EntryPrice
		}
	}
	var lhs, rhs big.Int
	if err := l.verifyCurrencyStep(ccy, marks, &lhs, &rhs); err != nil {
		return err
	}
	if lhs.Cmp(&rhs) != 0 {
		diff := new(big.Int).Sub(&lhs, &rhs)
		return fmt.Errorf("%w: currency %s diff=%s ticks", ErrConservationDrift, ccy, diff.String())
	}
	return nil
}

func (l *Ledger) VerifyMultiConservation(marks map[string]fixed.Price, fxRates map[Currency]fixed.Price) error {
	if !validAccounting(l.Accounting) {
		return fmt.Errorf("%w: %w: %d", ErrConservationDrift, ErrInvalidAccounting, l.Accounting)
	}
	ccys := l.activeCurrencies()
	lhs := make([]big.Int, len(ccys))
	rhs := make([]big.Int, len(ccys))
	for i, c := range ccys {
		if err := l.verifyCurrencyStep(c, marks, &lhs[i], &rhs[i]); err != nil {
			return err
		}
		if lhs[i].Cmp(&rhs[i]) != 0 {
			diff := new(big.Int).Sub(&lhs[i], &rhs[i])
			return fmt.Errorf("%w: currency %s lhs=%s rhs=%s diff=%s ticks", ErrConservationDrift, c, lhs[i].String(), rhs[i].String(), diff.String())
		}
	}
	return l.verifyCrossCurrencyRat(ccys, lhs, rhs, fxRates)
}

func (l *Ledger) verifyCrossCurrencyRat(ccys []Currency, lhs, rhs []big.Int, fxRates map[Currency]fixed.Price) error {
	lhsTotal := new(big.Rat)
	rhsTotal := new(big.Rat)
	for i, c := range ccys {
		rateTicks, err := l.resolveFXRate(c, fxRates)
		if err != nil {
			return err
		}
		rate := new(big.Rat).SetFrac64(rateTicks, fixed.Scale)
		lhsTerm := new(big.Rat).Mul(new(big.Rat).SetInt(&lhs[i]), rate)
		rhsTerm := new(big.Rat).Mul(new(big.Rat).SetInt(&rhs[i]), rate)
		lhsTotal.Add(lhsTotal, lhsTerm)
		rhsTotal.Add(rhsTotal, rhsTerm)
	}
	if lhsTotal.Cmp(rhsTotal) != 0 {
		return fmt.Errorf("%w: cross-currency base mismatch lhs=%s rhs=%s", ErrConservationDrift, lhsTotal.RatString(), rhsTotal.RatString())
	}
	return nil
}

func (l *Ledger) verifyCurrencyStep(ccy Currency, marks map[string]fixed.Price, lhs, rhs *big.Int) error {
	if ccy == l.effectiveBaseCurrency() {
		return l.verifyBaseCurrencyStep(ccy, marks, lhs, rhs)
	}
	return l.verifyForeignCurrencyStep(ccy, marks, lhs, rhs)
}

func (l *Ledger) verifyBaseCurrencyStep(ccy Currency, marks map[string]fixed.Price, lhs, rhs *big.Int) error {
	c := NewConservationCheck()
	c.unrealized.SetInt64(0)
	c.lhs.SetInt64(l.Cash.Ticks())
	c.cashPlusPending.SetInt64(l.Cash.Ticks())
	c.committed.SetInt64(l.Cash.Ticks())
	if err := l.verifyPending(c); err != nil {
		return err
	}
	if err := verifyExtraPending(l.PendingByCurrency[ccy], c); err != nil {
		return err
	}
	var buf [heldSymbolsHint]string
	syms := appendSortedKeys(buf[:0], l.Positions)
	for _, sym := range syms {
		if pos := l.Positions[sym]; pos != nil && pos.CostBasisTicks > 0 {
			c.add(&c.committed, pos.CostBasisTicks)
		}
	}
	if l.Cash.Ticks() < 0 && !l.hasContractInCurrency(ccy) {
		if err := l.verifyNegativeCash(c); err != nil {
			return err
		}
	}
	if err := l.verifyLongPositions(syms, marks, c); err != nil {
		return err
	}
	if err := l.verifyShortPositions(marks, c); err != nil {
		return err
	}
	if err := l.verifyDerivPositionsForCurrency(ccy, marks, &c.lhs, &c.unrealized); err != nil {
		return err
	}
	l.sumConservationRHS(c)
	addMapAttributionToRHS(l, ccy, &c.rhs)
	lhs.Set(&c.lhs)
	rhs.Set(&c.rhs)
	return nil
}

func (l *Ledger) verifyForeignCurrencyStep(ccy Currency, marks map[string]fixed.Price, lhs, rhs *big.Int) error {
	cashTicks := l.CashOf(ccy).Ticks()
	lhs.SetInt64(cashTicks)
	var pendingSum int64
	for i, p := range l.PendingByCurrency[ccy] {
		if p.Amount.Ticks() <= 0 {
			return fmt.Errorf("%w: non-positive pending settlement[%d] in %s", ErrConservationDrift, i, ccy)
		}
		lhs.Add(lhs, big.NewInt(p.Amount.Ticks()))
		var err error
		pendingSum, err = fixed.CheckedAdd(pendingSum, p.Amount.Ticks())
		if err != nil {
			return err
		}
	}
	if cashTicks < 0 && cashTicks+pendingSum < 0 && !l.hasContractInCurrency(ccy) {
		return fmt.Errorf("%w: negative settled cash %d in %s", ErrConservationDrift, cashTicks, ccy)
	}
	var unr big.Int
	if err := l.verifyDerivPositionsForCurrency(ccy, marks, lhs, &unr); err != nil {
		return err
	}
	rhs.Set(&unr)
	addMapAttributionToRHS(l, ccy, rhs)
	return nil
}

func verifyExtraPending(pending []PendingSettlement, c *ConservationCheck) error {
	for i, p := range pending {
		if p.Amount.Ticks() <= 0 {
			return fmt.Errorf("%w: non-positive extra pending settlement[%d]", ErrConservationDrift, i)
		}
		c.add(&c.lhs, p.Amount.Ticks())
		c.add(&c.cashPlusPending, p.Amount.Ticks())
		c.add(&c.committed, p.Amount.Ticks())
	}
	return nil
}

func addMapAttributionToRHS(l *Ledger, ccy Currency, rhs *big.Int) {
	rhs.Add(rhs, big.NewInt(l.InitialByCurrency[ccy].Ticks()))
	rhs.Add(rhs, big.NewInt(l.FXFlowByCurrency[ccy].Ticks()))
	rhs.Add(rhs, big.NewInt(l.RealizedByCurrency[ccy].Ticks()))
	rhs.Add(rhs, big.NewInt(l.FundingByCurrency[ccy].Ticks()))
	rhs.Sub(rhs, big.NewInt(l.FeesByCurrency[ccy].Ticks()))
	rhs.Sub(rhs, big.NewInt(l.TaxesByCurrency[ccy].Ticks()))
}

func (l *Ledger) verifyDerivPositionsForCurrency(ccy Currency, marks map[string]fixed.Price, lhs, unr *big.Int) error {
	var buf [heldSymbolsHint]string
	for _, sym := range appendSortedKeys(buf[:0], l.DerivPositions) {
		pos := l.DerivPositions[sym]
		if pos == nil || pos.SignedQty.IsZero() {
			return fmt.Errorf("%w: non-zero deriv position invariant violated for %s", ErrConservationDrift, sym)
		}
		spec, ok := l.Contracts[sym]
		if !ok {
			return fmt.Errorf("%w: missing contract spec for %s", ErrConservationDrift, sym)
		}
		if spec.QuoteCurrency != ccy {
			continue
		}
		mark, ok := marks[sym]
		if !ok || mark.IsZero() {
			return fmt.Errorf("%w: missing mark for derivative %s", ErrConservationDrift, sym)
		}
		u, err := calcDerivUnrealizedPnL(pos, mark, spec.Multiplier)
		if err != nil {
			return err
		}
		lhs.Add(lhs, big.NewInt(pos.SettledMargin.Ticks()))
		lhs.Add(lhs, big.NewInt(u))
		unr.Add(unr, big.NewInt(u))
	}
	return nil
}

func (l *Ledger) activeCurrencies() []Currency {
	base := l.effectiveBaseCurrency()
	seen := map[Currency]bool{base: true}
	for _, m := range []map[Currency]fixed.Cash{
		l.ForeignCash, l.InitialByCurrency, l.RealizedByCurrency,
		l.FeesByCurrency, l.TaxesByCurrency, l.FundingByCurrency, l.FXFlowByCurrency,
	} {
		for c := range m {
			seen[c] = true
		}
	}
	for c := range l.PendingByCurrency {
		seen[c] = true
	}
	for sym := range l.DerivPositions {
		if spec, ok := l.Contracts[sym]; ok && spec.QuoteCurrency != "" {
			seen[spec.QuoteCurrency] = true
		}
	}
	out := make([]Currency, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (l *Ledger) resolveFXRate(ccy Currency, fxRates map[Currency]fixed.Price) (int64, error) {
	if ccy == l.effectiveBaseCurrency() {
		r, ok := fxRates[ccy]
		if !ok {
			return fixed.Scale, nil
		}
		if r.Ticks() != fixed.Scale {
			return 0, fmt.Errorf("%w: %w: base currency %s rate must be 1", ErrConservationDrift, ErrMissingFXRate, ccy)
		}
		return fixed.Scale, nil
	}
	r, ok := fxRates[ccy]
	if !ok || r.IsZero() {
		return 0, fmt.Errorf("%w: %w: %s", ErrConservationDrift, ErrMissingFXRate, ccy)
	}
	return r.Ticks(), nil
}

func (l *Ledger) hasContractInCurrency(ccy Currency) bool {
	for _, spec := range l.Contracts {
		if spec.QuoteCurrency == ccy {
			return true
		}
	}
	return false
}
