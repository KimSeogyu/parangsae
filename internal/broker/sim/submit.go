package sim

import (
	"context"
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (*Broker) ValidateOrder(req execution.OrderRequest) error {
	if req.ClientOrderID == "" {
		return execution.ErrEmptyClientOrderID
	}
	if err := kis.ValidateOrderConstraints(req); err != nil {
		return err
	}
	if !instrument.IsKRXExchangeMarket(req.Market) || (req.Side != ledger.SideBuy && req.Side != ledger.SideSell) {
		return fmt.Errorf("%w: a simulated order needs its KRX market and a side", execution.ErrInvalidOrder)
	}
	if req.Type == execution.OrderMarket && req.LimitPrice.IsZero() {
		return nil
	}
	if req.Type != execution.OrderLimit || req.Side != ledger.SideBuy || req.LimitPrice.Ticks() <= 0 {
		return fmt.Errorf("%w: the simulated account takes market orders and limit buys only", execution.ErrInvalidOrder)
	}
	return nil
}

func (b *Broker) SubmitOrder(ctx context.Context, req execution.OrderRequest) (execution.OrderReport, error) {
	if err := b.ValidateOrder(req); err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrOrderNotSent, err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.reloadIfStale(); err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrOrderNotSent, err)
	}
	if idx, ok := b.state.indexOf(req.ClientOrderID, ""); ok {
		return b.state.Orders[idx].repeatAck(req)
	}
	now := b.nowMicros()
	call, open := callAt(now)
	session := timeline.DateFromKSTMicros(now)
	if !open {
		return execution.OrderReport{}, fmt.Errorf("%w: simulated KRX takes no order at %s", execution.ErrOrderRejected, formatKST(now))
	}
	if !req.Date.IsZero() && req.Date != session {
		return execution.OrderReport{}, fmt.Errorf("%w: order is dated %s but the simulated session is %s", execution.ErrOrderRejected, req.Date.ISO(), session.ISO())
	}
	quote, err := b.marketDataForSubmit(ctx, req.Symbol, now)
	if err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrOrderNotSent, err)
	}
	next := b.state.clone()
	next.Orders = append(next.Orders, order{
		ClientOrderID: req.ClientOrderID, BrokerOrderID: fmt.Sprintf(brokerIDTemplate, len(next.Orders)+1),
		Symbol: req.Symbol, Market: req.Market, Side: req.Side, Call: call, Session: session, AcceptedAtUs: now,
		QtyTicks: req.Qty.Ticks(), LimitPriceTicks: req.LimitPrice.Ticks(), UpperLimitTicks: quote.UpperLimit.Ticks(), LowerLimitTicks: quote.LowerLimit.Ticks(),
		State: execution.StateAcked,
	})
	return b.accept(next, quote)
}

func (b *Broker) accept(next accountState, quote kis.SessionQuote) (execution.OrderReport, error) {
	idx := len(next.Orders) - 1
	if err := next.requireKnownMarket(idx); err != nil {
		return execution.OrderReport{}, err
	}
	if err := next.Orders[idx].verifyLimit(); err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrOrderRejected, err)
	}
	if err := next.requireCovered(idx); err != nil {
		return execution.OrderReport{}, err
	}
	accepted := next.Orders[idx]
	if accepted.Call == callRegular {
		if err := next.fillAtQuote(idx, quote); err != nil {
			return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrOrderNotSent, err)
		}
	}
	if err := b.commit(next); err != nil {
		return execution.OrderReport{}, err
	}
	b.logOrder("simulated order accepted", accepted)
	if next.Orders[idx].Fill.QtyTicks > 0 {
		b.logOrder("simulated fill booked", next.Orders[idx])
	}
	return accepted.report()
}

func (o order) repeatAck(req execution.OrderRequest) (execution.OrderReport, error) {
	if o.Symbol != req.Symbol || o.Side != req.Side || o.QtyTicks != req.Qty.Ticks() || o.LimitPriceTicks != req.LimitPrice.Ticks() {
		return execution.OrderReport{}, fmt.Errorf("%w: client order id %s already names another simulated order", execution.ErrOrderRejected, req.ClientOrderID)
	}
	o.State, o.Fill, o.EndReason = execution.StateAcked, fill{}, ""
	return o.report()
}

func (b *Broker) marketDataForSubmit(ctx context.Context, symbol string, now timeline.UtcMicros) (kis.SessionQuote, error) {
	if err := b.requireVerifiedHoldings(ctx, now); err != nil {
		return kis.SessionQuote{}, err
	}
	return b.cfg.Quotes.FetchSessionQuote(ctx, symbol)
}

func (s accountState) indexOf(clientOrderID, brokerOrderID string) (int, bool) {
	for i, o := range s.Orders {
		if (clientOrderID != "" && o.ClientOrderID == clientOrderID) || (clientOrderID == "" && brokerOrderID != "" && o.BrokerOrderID == brokerOrderID) {
			return i, true
		}
	}
	return 0, false
}

func (s accountState) requireKnownMarket(idx int) error {
	o := s.Orders[idx]
	if slices.ContainsFunc(s.Orders, func(other order) bool { return other.Symbol == o.Symbol && other.Market != o.Market }) {
		return fmt.Errorf("%w: earlier simulated orders of %s name another market than %d", execution.ErrOrderRejected, o.Symbol, o.Market)
	}
	return nil
}

func (s accountState) requireCovered(idx int) error {
	o := s.Orders[idx]
	free := s.CashTicks
	if o.Side == ledger.SideSell {
		free = s.Holdings[o.Symbol].QtyTicks
	}
	for _, other := range s.Orders {
		if !other.isOpen() || other.Side != o.Side || (o.Side == ledger.SideSell && other.Symbol != o.Symbol) {
			continue
		}
		claim, err := other.claimTicks()
		if err != nil {
			return fmt.Errorf("%w: %w", execution.ErrOrderRejected, err)
		}
		if free, err = fixed.CheckedSub(free, claim); err != nil {
			return fmt.Errorf("%w: %w", execution.ErrOrderRejected, err)
		}
	}
	if free >= 0 {
		return nil
	}
	if o.Side == ledger.SideSell {
		return fmt.Errorf("%w: simulated account is short %d shares of %s after its open sells", execution.ErrOrderRejected, -free/fixed.Scale, o.Symbol)
	}
	kind, ceiling := "market", "upper limit price"
	if o.isLimit() {
		kind, ceiling = "limit", "limit price"
	}
	return fmt.Errorf("%w: insufficient simulated cash: a %s buy of %s reserves its %s plus the fee and is %s KRW short", execution.ErrOrderRejected, kind, o.Symbol, ceiling, fixed.FormatDecimal(-free))
}

func (o order) claimTicks() (int64, error) {
	if o.Side == ledger.SideSell {
		return o.remainingTicks(), nil
	}
	return buyReserveTicks(o, o.remainingTicks())
}

func (s accountState) sessionCapLeftTicks(o order, volume fixed.Qty) (int64, error) {
	left, err := participationCapTicks(volume)
	if err != nil {
		return 0, err
	}
	for _, other := range s.Orders {
		if other.Symbol == o.Symbol && other.Session == o.Session {
			left -= other.Fill.QtyTicks
		}
	}
	return max(left, 0), nil
}

func (s *accountState) fillAtQuote(idx int, quote kis.SessionQuote) error {
	o := s.Orders[idx]
	halted, err := quote.IsHalted()
	if err != nil {
		return err
	}
	if halted || o.lockedAt(quote.Price) {
		return nil
	}
	left, err := s.sessionCapLeftTicks(o, quote.Volume)
	if err != nil {
		return err
	}
	qtyTicks := min(o.QtyTicks, left)
	if qtyTicks == 0 {
		return nil
	}
	slipped, err := fixed.ApplySlippage(quote.Price, instrument.DefaultKRXSchedule(o.Market).SlippageBps, o.Side == ledger.SideBuy)
	if err != nil {
		return err
	}
	price, err := fixed.NewPrice(max(min(slipped.Ticks(), o.UpperLimitTicks), o.LowerLimitTicks))
	if err != nil {
		return err
	}
	f, err := newFill(o, price, qtyTicks, o.AcceptedAtUs)
	if err != nil {
		return err
	}
	return s.book(idx, f)
}

func (o order) lockedAt(price fixed.Price) bool {
	if o.Side == ledger.SideBuy {
		return price.Ticks() >= o.UpperLimitTicks
	}
	return price.Ticks() <= o.LowerLimitTicks
}

func sideName(side ledger.Side) string {
	if side == ledger.SideBuy {
		return "buy"
	}
	return "sell"
}

func (b *Broker) logOrder(msg string, o order) {
	b.cfg.Logger.Info(msg, "client_order_id", o.ClientOrderID, "broker_order_id", o.BrokerOrderID, "symbol", o.Symbol,
		"side", sideName(o.Side), "call", string(o.Call), "session", o.Session.ISO(), "state", o.State.String(), "qty_whole", o.QtyTicks/fixed.Scale,
		"limit_price", fixed.FormatDecimal(o.LimitPriceTicks), "filled_whole", o.Fill.QtyTicks/fixed.Scale, "price", fixed.FormatDecimal(o.Fill.PriceTicks), "end_reason", o.EndReason)
}
