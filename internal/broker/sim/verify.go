package sim

import (
	"errors"
	"fmt"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
)

func (o order) verify(idx int) error {
	if o.ClientOrderID == "" || o.BrokerOrderID != fmt.Sprintf(brokerIDTemplate, idx+1) || o.Session.IsZero() || o.AcceptedAtUs <= 0 {
		return fmt.Errorf("order %d has no usable identity", idx+1)
	}
	if err := o.verifyTerms(); err != nil {
		return err
	}
	return o.verifyFill()
}

func (o order) verifyTerms() error {
	if o.Symbol == "" || !instrument.IsKRXExchangeMarket(o.Market) || (o.Side != ledger.SideBuy && o.Side != ledger.SideSell) {
		return fmt.Errorf("order %s has symbol %q, market %d and side %d", o.BrokerOrderID, o.Symbol, o.Market, o.Side)
	}
	if o.Call != callOpening && o.Call != callRegular && o.Call != callClosing {
		return fmt.Errorf("order %s has call %q", o.BrokerOrderID, o.Call)
	}
	if o.QtyTicks <= 0 || o.QtyTicks%fixed.Scale != 0 || o.LowerLimitTicks <= 0 || o.UpperLimitTicks < o.LowerLimitTicks {
		return fmt.Errorf("order %s has an unusable quantity or price band", o.BrokerOrderID)
	}
	return nil
}

func (o order) verifyFill() error {
	f := o.Fill
	if f == (fill{}) {
		if o.State == execution.StateAcked || o.State == execution.StateExpired || o.State == execution.StateCanceled {
			return nil
		}
		return fmt.Errorf("order %s is %s without a fill", o.BrokerOrderID, o.State)
	}
	if f.QtyTicks <= 0 || f.QtyTicks%fixed.Scale != 0 || f.PriceTicks <= 0 || f.FeeTicks < 0 || f.TaxTicks < 0 || f.BookedAtUs < o.AcceptedAtUs {
		return fmt.Errorf("order %s has an unusable fill", o.BrokerOrderID)
	}
	if want, err := fixed.CheckedMul(f.PriceTicks, f.QtyTicks/fixed.Scale); err != nil || want != f.NotionalTicks {
		return fmt.Errorf("order %s fill notional does not equal price times quantity", o.BrokerOrderID)
	}
	return o.verifyFilledState()
}

func (o order) verifyFilledState() error {
	switch o.State {
	case execution.StateFilled:
		if o.remainingTicks() == 0 {
			return nil
		}
	case execution.StatePartiallyFilled, execution.StateExpired, execution.StateCanceled:
		if o.remainingTicks() > 0 {
			return nil
		}
	}
	return fmt.Errorf("order %s is %s with %d of %d ticks filled", o.BrokerOrderID, o.State, o.Fill.QtyTicks, o.QtyTicks)
}

func (s accountState) verify() error {
	if s.InitialCashTicks <= 0 || s.CashTicks < 0 || s.Holdings == nil || s.UnverifiedSales == nil || s.Orders == nil || s.Distributions == nil {
		return errors.New("missing or negative cash, holdings, unverified sales, orders or distributions")
	}
	traded, held, err := s.replayOrders()
	if err != nil {
		return err
	}
	distributed, err := s.verifyDistributions()
	if err != nil {
		return err
	}
	cash, err := fixed.CheckedAdd(traded, distributed)
	if err != nil {
		return err
	}
	if cash != s.CashTicks {
		return fmt.Errorf("cash is %d ticks but its fills and distributions add up to %d", s.CashTicks, cash)
	}
	return errors.Join(s.verifyHoldings(held), verifySpans(s.UnverifiedSales))
}

func (s accountState) replayOrders() (int64, map[string]int64, error) {
	cash := s.InitialCashTicks
	held := make(map[string]int64)
	seen := make(map[string]bool, len(s.Orders))
	for i, o := range s.Orders {
		if err := o.verify(i); err != nil {
			return 0, nil, err
		}
		if seen[o.ClientOrderID] {
			return 0, nil, fmt.Errorf("client order id %s appears twice", o.ClientOrderID)
		}
		seen[o.ClientOrderID] = true
		effect, err := cashEffectTicks(o.Side, o.Fill)
		if err != nil {
			return 0, nil, err
		}
		if cash, err = fixed.CheckedAdd(cash, effect); err != nil {
			return 0, nil, err
		}
		if o.Side == ledger.SideBuy {
			held[o.Symbol] += o.Fill.QtyTicks
		} else {
			held[o.Symbol] -= o.Fill.QtyTicks
		}
	}
	return cash, held, nil
}

func verifySpans(sales []heldSpan) error {
	for _, sold := range sales {
		if sold.Symbol == "" || !instrument.IsKRXExchangeMarket(sold.Market) || sold.Since.IsZero() || sold.Through.Before(sold.Since) {
			return fmt.Errorf("unverified sale of %q is unusable", sold.Symbol)
		}
	}
	return nil
}

func (s accountState) verifyHoldings(fromFills map[string]int64) error {
	for symbol, h := range s.Holdings {
		if h.QtyTicks <= 0 || h.HeldSince.IsZero() || !instrument.IsKRXExchangeMarket(h.Market) {
			return fmt.Errorf("holding %s is unusable", symbol)
		}
		if h.QtyTicks != fromFills[symbol] {
			return fmt.Errorf("holding %s is %d ticks but its fills add up to %d", symbol, h.QtyTicks, fromFills[symbol])
		}
		delete(fromFills, symbol)
	}
	for symbol, qty := range fromFills {
		if qty != 0 {
			return fmt.Errorf("fills of %s add up to %d ticks but it is not held", symbol, qty)
		}
	}
	return nil
}
