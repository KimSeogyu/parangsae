package ledger

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type ContractSpec struct {
	Symbol               string
	QuoteCurrency        Currency
	Multiplier           fixed.Ratio
	InitialMarginBps     fixed.Bps
	MaintenanceMarginBps fixed.Bps
	IsPerpetual          bool
	Expiry               timeline.Date
}

type DerivPosition struct {
	Symbol        string
	SignedQty     fixed.SignedQty
	EntryPrice    fixed.Price
	SettledMargin fixed.Cash
	CumFunding    fixed.Cash
}

type DerivFillEvent struct {
	Date   timeline.Date
	Symbol string
	Side   Side
	Qty    fixed.Qty
	Price  fixed.Price
	Fee    fixed.Notional
}

func (l *Ledger) RegisterContract(spec ContractSpec) error {
	if spec.Symbol == "" || spec.Multiplier.Ticks() <= 0 {
		return ErrInvalidContract
	}
	if !ValidCurrency(spec.QuoteCurrency) {
		return ErrInvalidCurrency
	}
	if spec.MaintenanceMarginBps.Int64() <= 0 || spec.InitialMarginBps.Int64() < spec.MaintenanceMarginBps.Int64() {
		return ErrInvalidContract
	}
	if _, exists := l.Contracts[spec.Symbol]; exists {
		return ErrDuplicateContract
	}
	if l.Contracts == nil {
		l.Contracts = make(map[string]ContractSpec)
	}
	l.Contracts[spec.Symbol] = spec
	return nil
}

func (l *Ledger) ApplyDerivFill(ev DerivFillEvent) error {
	if ev.Side != SideBuy && ev.Side != SideSell {
		return ErrInvalidSide
	}
	if ev.Price.IsZero() {
		return ErrZeroPrice
	}
	if ev.Qty.IsZero() {
		return ErrZeroQty
	}
	spec, err := l.validateContractActive(ev.Symbol, ev.Date)
	if err != nil {
		return err
	}
	snap := l.Clone()
	if err := l.applyDerivFillUnchecked(spec, ev); err != nil {
		l.restoreFrom(snap)
		return err
	}
	return nil
}

func (l *Ledger) applyDerivFillUnchecked(spec ContractSpec, ev DerivFillEvent) error {
	pos := l.DerivPositions[ev.Symbol]
	if pos == nil || pos.SignedQty.IsZero() {
		return l.openDerivLeg(spec, ev, ev.Qty.Ticks(), ev.Fee.Ticks())
	}
	if (pos.SignedQty.Ticks() > 0) == (ev.Side == SideBuy) {
		return l.increaseDerivLeg(spec, pos, ev)
	}
	absOldQty, err := pos.SignedQty.Abs()
	if err != nil {
		return err
	}
	if ev.Qty.Ticks() <= absOldQty.Ticks() {
		return l.reduceDerivLeg(spec, pos, ev, ev.Fee.Ticks())
	}
	return l.flipDerivLeg(spec, pos, ev, absOldQty.Ticks())
}

func (l *Ledger) debitDerivMarginAndFee(spec ContractSpec, price fixed.Price, qtyTicks, feeTicks int64) (int64, error) {
	margin, err := derivRequiredMargin(price, qtyTicks, spec)
	if err != nil {
		return 0, err
	}
	outflow, err := fixed.CheckedAdd(margin, feeTicks)
	if err != nil {
		return 0, err
	}
	if err := l.debitCashCurrency(spec.QuoteCurrency, outflow); err != nil {
		return 0, err
	}
	if err := addCurrencyMap(&l.FeesByCurrency, spec.QuoteCurrency, feeTicks); err != nil {
		return 0, err
	}
	return margin, nil
}

func (l *Ledger) openDerivLeg(spec ContractSpec, ev DerivFillEvent, qtyTicks, feeTicks int64) error {
	margin, err := l.debitDerivMarginAndFee(spec, ev.Price, qtyTicks, feeTicks)
	if err != nil {
		return err
	}
	signed := qtyTicks
	if ev.Side == SideSell {
		signed = -qtyTicks
	}
	if l.DerivPositions == nil {
		l.DerivPositions = make(map[string]*DerivPosition)
	}
	l.DerivPositions[ev.Symbol] = &DerivPosition{
		Symbol:        ev.Symbol,
		SignedQty:     fixed.NewSignedQty(signed),
		EntryPrice:    ev.Price,
		SettledMargin: fixed.NewCash(margin),
	}
	return nil
}

func (l *Ledger) increaseDerivLeg(spec ContractSpec, pos *DerivPosition, ev DerivFillEvent) error {
	margin, err := l.debitDerivMarginAndFee(spec, ev.Price, ev.Qty.Ticks(), ev.Fee.Ticks())
	if err != nil {
		return err
	}
	oldAbs, err := pos.SignedQty.Abs()
	if err != nil {
		return err
	}
	avgEntry, err := weightedAvgEntry(pos.EntryPrice, oldAbs.Ticks(), ev.Price, ev.Qty.Ticks())
	if err != nil {
		return err
	}
	delta := ev.Qty.Ticks()
	if ev.Side == SideSell {
		delta = -delta
	}
	nextSigned, err := fixed.CheckedAdd(pos.SignedQty.Ticks(), delta)
	if err != nil {
		return err
	}
	nextMargin, err := fixed.CheckedAdd(pos.SettledMargin.Ticks(), margin)
	if err != nil {
		return err
	}
	pos.SignedQty, pos.EntryPrice, pos.SettledMargin = fixed.NewSignedQty(nextSigned), avgEntry, fixed.NewCash(nextMargin)
	return nil
}

func (l *Ledger) settleDerivClose(spec ContractSpec, pos *DerivPosition, ev DerivFillEvent, feeTicks int64) (int64, error) {
	oldAbs, err := pos.SignedQty.Abs()
	if err != nil {
		return 0, err
	}
	closeTicks := ev.Qty.Ticks()
	released, err := fixed.MulDivFloor(pos.SettledMargin.Ticks(), closeTicks, oldAbs.Ticks())
	if err != nil {
		return 0, err
	}
	pnlTicks, err := calcDerivRealizedPnL(pos, ev.Price, closeTicks, spec.Multiplier)
	if err != nil {
		return 0, err
	}
	grossCash, err := fixed.CheckedAdd(released, pnlTicks)
	if err != nil {
		return 0, err
	}
	netCash, err := fixed.CheckedSub(grossCash, feeTicks)
	if err != nil {
		return 0, err
	}
	nextCash, err := fixed.CheckedAdd(l.CashOf(spec.QuoteCurrency).Ticks(), netCash)
	if err != nil {
		return 0, err
	}
	if nextCash < 0 {
		return 0, ErrInsufficientCash
	}
	if err := l.applyDerivCloseAttribution(spec.QuoteCurrency, netCash, pnlTicks, feeTicks); err != nil {
		return 0, err
	}
	return released, nil
}

func (l *Ledger) reduceDerivLeg(spec ContractSpec, pos *DerivPosition, ev DerivFillEvent, feeTicks int64) error {
	released, err := l.settleDerivClose(spec, pos, ev, feeTicks)
	if err != nil {
		return err
	}
	remMargin, err := fixed.CheckedSub(pos.SettledMargin.Ticks(), released)
	if err != nil {
		return err
	}
	signedDelta := ev.Qty.Ticks()
	if pos.SignedQty.Ticks() > 0 {
		signedDelta = -ev.Qty.Ticks()
	}
	nextSigned, err := fixed.CheckedAdd(pos.SignedQty.Ticks(), signedDelta)
	if err != nil {
		return err
	}
	if nextSigned == 0 {
		delete(l.DerivPositions, ev.Symbol)
		return nil
	}
	pos.SignedQty = fixed.NewSignedQty(nextSigned)
	pos.SettledMargin = fixed.NewCash(remMargin)
	return nil
}

func (l *Ledger) flipDerivLeg(spec ContractSpec, pos *DerivPosition, ev DerivFillEvent, closeTicks int64) error {
	openTicks := ev.Qty.Ticks() - closeTicks
	closeFee, err := fixed.MulDivTrunc(ev.Fee.Ticks(), closeTicks, ev.Qty.Ticks())
	if err != nil {
		return err
	}
	closeQty, err := fixed.NewQty(closeTicks)
	if err != nil {
		return err
	}
	closeEv := ev
	closeEv.Qty = closeQty
	if err := l.reduceDerivLeg(spec, pos, closeEv, closeFee); err != nil {
		return err
	}
	return l.openDerivLeg(spec, ev, openTicks, ev.Fee.Ticks()-closeFee)
}

func (l *Ledger) ApplyFunding(symbol string, markPrice fixed.Price, fundingRateTicks int64, date timeline.Date) error {
	if markPrice.IsZero() {
		return ErrZeroPrice
	}
	spec, err := l.validateContractActive(symbol, date)
	if err != nil {
		return err
	}
	pos := l.DerivPositions[symbol]
	if pos == nil || pos.SignedQty.IsZero() || fundingRateTicks == 0 {
		return nil
	}
	fundingTicks, err := calcFundingTicks(pos, markPrice, spec.Multiplier, fundingRateTicks)
	if err != nil || fundingTicks == 0 {
		return err
	}
	snap := l.Clone()
	if err := l.applyFundingUnchecked(spec.QuoteCurrency, pos, fundingTicks); err != nil {
		l.restoreFrom(snap)
		return err
	}
	return nil
}

func (l *Ledger) applyFundingUnchecked(ccy Currency, pos *DerivPosition, fundingTicks int64) error {
	nextCum, err := fixed.CheckedAdd(pos.CumFunding.Ticks(), fundingTicks)
	if err != nil {
		return err
	}
	pos.CumFunding = fixed.NewCash(nextCum)
	if err := addCurrencyMap(&l.FundingByCurrency, ccy, fundingTicks); err != nil {
		return err
	}
	if fundingTicks > 0 {
		nextEarned, err := fixed.CheckedAdd(l.FundingEarned.Ticks(), fundingTicks)
		if err != nil {
			return err
		}
		l.FundingEarned = fixed.NewCash(nextEarned)
		return l.addCashCurrencyUnchecked(ccy, fundingTicks)
	}
	return l.debitFundingOutflow(ccy, pos, -fundingTicks)
}

func (l *Ledger) debitFundingOutflow(ccy Currency, pos *DerivPosition, debit int64) error {
	nextPaid, err := fixed.CheckedAdd(l.FundingPaid.Ticks(), debit)
	if err != nil {
		return err
	}
	l.FundingPaid = fixed.NewCash(nextPaid)
	cashAvail := max(l.CashOf(ccy).Ticks(), 0)
	fromCash := min(cashAvail, debit)
	if fromCash > 0 {
		if err := l.addCashCurrencyUnchecked(ccy, -fromCash); err != nil {
			return err
		}
	}
	rem := debit - fromCash
	if rem > 0 && pos.SettledMargin.Ticks() > 0 {
		fromMargin := min(pos.SettledMargin.Ticks(), rem)
		pos.SettledMargin = fixed.NewCash(pos.SettledMargin.Ticks() - fromMargin)
		rem -= fromMargin
	}
	if rem > 0 {
		return l.addCashCurrencyUnchecked(ccy, -rem)
	}
	return nil
}
