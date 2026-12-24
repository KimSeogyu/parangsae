package ledger

import (
	"errors"
	"math/big"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type Currency string

const (
	CurrencyKRW  Currency = "KRW"
	CurrencyUSD  Currency = "USD"
	CurrencyUSDT Currency = "USDT"
)

var (
	ErrInvalidCurrency   = errors.New("ledger: invalid currency")
	ErrMissingFXRate     = errors.New("ledger: missing FX rate")
	ErrDuplicateContract = errors.New("ledger: duplicate contract")
	ErrUnknownContract   = errors.New("ledger: unknown contract")
	ErrInvalidContract   = errors.New("ledger: invalid contract specification")
	ErrNoPosition        = errors.New("ledger: no derivative position")
	ErrMissingMark       = errors.New("ledger: missing mark price")
)

func ValidCurrency(c Currency) bool {
	return c == CurrencyKRW || c == CurrencyUSD || c == CurrencyUSDT
}

func MarketCurrency(m instrument.Market) Currency {
	switch m {
	case instrument.MarketUS:
		return CurrencyUSD
	case instrument.MarketCryptoSpot, instrument.MarketCryptoPerp:
		return CurrencyUSDT
	default:
		return CurrencyKRW
	}
}

func NewWithCurrency(initialCash fixed.Cash, base Currency, accounting LotAccounting) (*Ledger, error) {
	if !ValidCurrency(base) {
		return nil, ErrInvalidCurrency
	}
	l := New(initialCash, accounting)
	l.BaseCurrency = base
	return l, nil
}

func (l *Ledger) effectiveBaseCurrency() Currency {
	if l.BaseCurrency != "" {
		return l.BaseCurrency
	}
	return CurrencyKRW
}

func (l *Ledger) CashOf(ccy Currency) fixed.Cash {
	if ccy == l.effectiveBaseCurrency() {
		return l.Cash
	}
	return l.ForeignCash[ccy]
}

func (l *Ledger) PendingCashOf(ccy Currency) (fixed.Cash, error) {
	var sum int64
	if ccy == l.effectiveBaseCurrency() {
		for _, p := range l.Pending {
			var err error
			sum, err = fixed.CheckedAdd(sum, p.Amount.Ticks())
			if err != nil {
				return fixed.Cash{}, err
			}
		}
	}
	for _, p := range l.PendingByCurrency[ccy] {
		var err error
		sum, err = fixed.CheckedAdd(sum, p.Amount.Ticks())
		if err != nil {
			return fixed.Cash{}, err
		}
	}
	return fixed.NewCash(sum), nil
}

func (l *Ledger) SettlePendingCurrency(ccy Currency, date timeline.Date) error {
	if !ValidCurrency(ccy) {
		return ErrInvalidCurrency
	}
	if ccy == l.effectiveBaseCurrency() {
		if err := l.SettlePending(date); err != nil {
			return err
		}
	}
	pending := l.PendingByCurrency[ccy]
	hasDue := false
	for _, p := range pending {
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
	for _, p := range pending {
		if p.SettleDate.After(date) {
			remaining = append(remaining, p)
			continue
		}
		if err := l.addCashCurrencyUnchecked(ccy, p.Amount.Ticks()); err != nil {
			l.restoreFrom(snap)
			return err
		}
	}
	if len(remaining) == 0 {
		delete(l.PendingByCurrency, ccy)
		return nil
	}
	l.PendingByCurrency[ccy] = remaining
	return nil
}

func (l *Ledger) addCashCurrencyUnchecked(ccy Currency, deltaTicks int64) error {
	if ccy == l.effectiveBaseCurrency() {
		next, err := fixed.CheckedAdd(l.Cash.Ticks(), deltaTicks)
		if err != nil {
			return err
		}
		l.Cash = fixed.NewCash(next)
		return nil
	}
	if l.ForeignCash == nil {
		l.ForeignCash = make(map[Currency]fixed.Cash)
	}
	next, err := fixed.CheckedAdd(l.ForeignCash[ccy].Ticks(), deltaTicks)
	if err != nil {
		return err
	}
	l.ForeignCash[ccy] = fixed.NewCash(next)
	return nil
}

func (l *Ledger) debitCashCurrency(ccy Currency, amountTicks int64) error {
	if amountTicks < 0 {
		return fixed.ErrNegative
	}
	if l.CashOf(ccy).Ticks() < amountTicks {
		return ErrInsufficientCash
	}
	return l.addCashCurrencyUnchecked(ccy, -amountTicks)
}

func addCurrencyMap(dst *map[Currency]fixed.Cash, ccy Currency, deltaTicks int64) error {
	if deltaTicks == 0 {
		return nil
	}
	if *dst == nil {
		*dst = make(map[Currency]fixed.Cash)
	}
	next, err := fixed.CheckedAdd((*dst)[ccy].Ticks(), deltaTicks)
	if err != nil {
		return err
	}
	(*dst)[ccy] = fixed.NewCash(next)
	return nil
}

func cloneCurrencyCashMap(src map[Currency]fixed.Cash) map[Currency]fixed.Cash {
	if src == nil {
		return nil
	}
	out := make(map[Currency]fixed.Cash, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func clonePendingByCurrency(src map[Currency][]PendingSettlement) map[Currency][]PendingSettlement {
	if src == nil {
		return nil
	}
	out := make(map[Currency][]PendingSettlement, len(src))
	for k, s := range src {
		if len(s) == 0 {
			out[k] = nil
			continue
		}
		cp := make([]PendingSettlement, len(s))
		copy(cp, s)
		out[k] = cp
	}
	return out
}

func cloneContracts(src map[string]ContractSpec) map[string]ContractSpec {
	if src == nil {
		return nil
	}
	out := make(map[string]ContractSpec, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func cloneDerivPositions(src map[string]*DerivPosition) map[string]*DerivPosition {
	if src == nil {
		return nil
	}
	out := make(map[string]*DerivPosition, len(src))
	for k, p := range src {
		if p == nil {
			continue
		}
		cp := *p
		out[k] = &cp
	}
	return out
}

func mulPriceQtyRatio(priceTicks, qtyTicks, multTicks int64, ceil bool) (int64, error) {
	if priceTicks == 0 || qtyTicks == 0 || multTicks == 0 {
		return 0, nil
	}
	num := big.NewInt(priceTicks)
	num.Mul(num, big.NewInt(qtyTicks))
	num.Mul(num, big.NewInt(multTicks))
	scaleSq := new(big.Int).Mul(big.NewInt(fixed.Scale), big.NewInt(fixed.Scale))
	var q, r big.Int
	q.QuoRem(num, scaleSq, &r)
	if ceil && r.Sign() != 0 && num.Sign() > 0 {
		q.Add(&q, big.NewInt(1))
	}
	if !q.IsInt64() {
		return 0, fixed.ErrOverflow
	}
	return q.Int64(), nil
}

func calcDerivUnrealizedPnL(pos *DerivPosition, mark fixed.Price, mult fixed.Ratio) (int64, error) {
	diff, err := fixed.CheckedSub(mark.Ticks(), pos.EntryPrice.Ticks())
	if err != nil {
		return 0, err
	}
	return mulPriceQtyRatio(diff, pos.SignedQty.Ticks(), mult.Ticks(), false)
}

func calcDerivRealizedPnL(pos *DerivPosition, exit fixed.Price, closeTicks int64, mult fixed.Ratio) (int64, error) {
	var diff int64
	var err error
	if pos.SignedQty.Ticks() > 0 {
		diff, err = fixed.CheckedSub(exit.Ticks(), pos.EntryPrice.Ticks())
	} else {
		diff, err = fixed.CheckedSub(pos.EntryPrice.Ticks(), exit.Ticks())
	}
	if err != nil {
		return 0, err
	}
	return mulPriceQtyRatio(diff, closeTicks, mult.Ticks(), false)
}

func weightedAvgEntry(oldEntry fixed.Price, oldAbs int64, fillPrice fixed.Price, addAbs int64) (fixed.Price, error) {
	totalAbs, err := fixed.CheckedAdd(oldAbs, addAbs)
	if err != nil {
		return fixed.Price{}, err
	}
	num := new(big.Int).Mul(big.NewInt(oldEntry.Ticks()), big.NewInt(oldAbs))
	num.Add(num, new(big.Int).Mul(big.NewInt(fillPrice.Ticks()), big.NewInt(addAbs)))
	num.Quo(num, big.NewInt(totalAbs))
	if !num.IsInt64() {
		return fixed.Price{}, fixed.ErrOverflow
	}
	return fixed.NewPrice(num.Int64())
}

func derivRequiredMargin(price fixed.Price, qtyTicks int64, spec ContractSpec) (int64, error) {
	notional, err := mulPriceQtyRatio(price.Ticks(), qtyTicks, spec.Multiplier.Ticks(), true)
	if err != nil {
		return 0, err
	}
	if notional <= 0 {
		return 0, ErrZeroNotional
	}
	return fixed.MulDivCeil(notional, spec.InitialMarginBps.Int64(), fixed.BpsDenom)
}

func pendingSliceSum(pending []PendingSettlement) (int64, error) {
	var sum int64
	for _, p := range pending {
		var err error
		sum, err = fixed.CheckedAdd(sum, p.Amount.Ticks())
		if err != nil {
			return 0, err
		}
	}
	return sum, nil
}
