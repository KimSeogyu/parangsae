package sim

import (
	"errors"
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (o order) verify(idx int) error {
	if o.ClientOrderID == "" || o.BrokerOrderID != fmt.Sprintf(brokerIDTemplate, idx+1) {
		return fmt.Errorf("order %d has no usable identity", idx+1)
	}
	if call, open := callAtTimeOfDay(o.AcceptedAtUs); !open || call != o.Call || timeline.DateFromKSTMicros(o.AcceptedAtUs) != o.Session {
		return fmt.Errorf("order %s names the %q call of %s but was accepted at %s", o.BrokerOrderID, o.Call, o.Session.ISO(), formatKST(o.AcceptedAtUs))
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
	if o.QtyTicks <= 0 || o.QtyTicks%fixed.Scale != 0 || o.LowerLimitTicks <= 0 || o.UpperLimitTicks < o.LowerLimitTicks {
		return fmt.Errorf("order %s has an unusable quantity or price band", o.BrokerOrderID)
	}
	return o.verifyLimit()
}

func (o order) verifyLimit() error {
	if !o.isLimit() {
		return nil
	}
	if o.Side != ledger.SideBuy || o.Call != callClosing {
		return fmt.Errorf("order %s has a limit price, which only a buy in the closing call can have, but is a %s in the %q call", o.BrokerOrderID, sideName(o.Side), o.Call)
	}
	limit, err := fixed.NewPrice(o.LimitPriceTicks)
	if err != nil {
		return fmt.Errorf("order %s: %w", o.BrokerOrderID, err)
	}
	if limit.Ticks() < o.LowerLimitTicks || limit.Ticks() > o.UpperLimitTicks || !instrument.IsOnKRXTickGrid(limit, o.Market, o.Session) {
		return fmt.Errorf("order %s has a limit price of %s KRW outside its band %s..%s or off the KRX tick grid", o.BrokerOrderID,
			fixed.FormatDecimal(o.LimitPriceTicks), fixed.FormatDecimal(o.LowerLimitTicks), fixed.FormatDecimal(o.UpperLimitTicks))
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
	if o.isLimit() && f.PriceTicks >= o.LimitPriceTicks {
		return fmt.Errorf("order %s is filled at %s KRW, not below its limit price of %s KRW", o.BrokerOrderID, fixed.FormatDecimal(f.PriceTicks), fixed.FormatDecimal(o.LimitPriceTicks))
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
	if s.InitialCashTicks <= 0 || s.CashTicks < 0 || s.Holdings == nil || s.Orders == nil || s.ReleasedSales == nil || s.Distributions == nil {
		return errors.New("missing or negative cash, holdings, orders, released sales or distributions")
	}
	traded, err := s.replayOrders()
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
	return errors.Join(s.verifyHoldings(), s.verifyReleasedSales())
}

func (s accountState) replayOrders() (int64, error) {
	cash := s.InitialCashTicks
	seen := make(map[string]bool, len(s.Orders))
	markets := make(map[string]instrument.Market)
	for i, o := range s.Orders {
		if err := o.verify(i); err != nil {
			return 0, err
		}
		if seen[o.ClientOrderID] {
			return 0, fmt.Errorf("client order id %s appears twice", o.ClientOrderID)
		}
		seen[o.ClientOrderID] = true
		if market, traded := markets[o.Symbol]; traded && market != o.Market {
			return 0, fmt.Errorf("orders of %s name market %d and market %d", o.Symbol, market, o.Market)
		}
		markets[o.Symbol] = o.Market
		effect, err := cashEffectTicks(o.Side, o.Fill)
		if err != nil {
			return 0, err
		}
		if cash, err = fixed.CheckedAdd(cash, effect); err != nil {
			return 0, err
		}
	}
	return cash, nil
}

func (s accountState) verifyReleasedSales() error {
	spans := s.heldSpans()
	for i, sold := range s.ReleasedSales {
		if sold.isHeld() || !slices.Contains(spans, sold) || !s.isSettled(sold) || slices.Contains(s.ReleasedSales[:i], sold) {
			return fmt.Errorf("released sale of %q on %s is not a sale that its orders show", sold.Symbol, sold.Through.ISO())
		}
	}
	return nil
}

func (s accountState) lastEntry() (name string, at timeline.UtcMicros) {
	for _, o := range s.Orders {
		if booked := max(o.AcceptedAtUs, o.Fill.BookedAtUs); booked > at {
			name, at = "order "+o.BrokerOrderID, booked
		}
	}
	for _, d := range s.Distributions {
		if d.BookedAtUs > at {
			name, at = fmt.Sprintf("distribution of %s on %s", d.Symbol, d.ExDate.ISO()), d.BookedAtUs
		}
	}
	return name, at
}

func (s accountState) verifyAsOf(now timeline.UtcMicros) error {
	if name, at := s.lastEntry(); at > now {
		return fmt.Errorf("%s is booked at %s, after the current time %s; if the clock was set back, start again after %s; if it was not, the file was edited", name, formatKST(at), formatKST(now), formatKST(at))
	}
	today := timeline.DateFromKSTMicros(now)
	for _, sold := range s.ReleasedSales {
		if today.Before(sold.earliestRelease()) {
			return fmt.Errorf("sale of %s on %s is released, but its watch cannot end before %s", sold.Symbol, sold.Through.ISO(), sold.earliestRelease().ISO())
		}
	}
	return nil
}

func (s accountState) verifyHoldings() error {
	fromFills := make(map[string]holding)
	for _, c := range s.sessionCloses() {
		if c.heldTicks < 0 {
			return fmt.Errorf("fills of %s sell more by the close of %s than was bought", c.symbol, c.session.ISO())
		}
		fromFills[c.symbol] = holding{Market: c.market, QtyTicks: c.heldTicks}
	}
	for symbol, h := range s.Holdings {
		if h.QtyTicks <= 0 || h != fromFills[symbol] {
			return fmt.Errorf("holding %s is %+v but its fills add up to %+v", symbol, h, fromFills[symbol])
		}
		delete(fromFills, symbol)
	}
	for symbol, h := range fromFills {
		if h.QtyTicks != 0 {
			return fmt.Errorf("fills of %s add up to %d ticks but it is not held", symbol, h.QtyTicks)
		}
	}
	return nil
}
