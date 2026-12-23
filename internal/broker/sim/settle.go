package sim

import (
	"context"
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (b *Broker) QueryOrder(ctx context.Context, req execution.QueryOrderRequest) (execution.OrderReport, error) {
	return b.query(ctx, req.ClientOrderID, req.BrokerOrderID)
}

func (b *Broker) QueryUnattributedOrder(ctx context.Context, q execution.UnattributedOrderQuery) (execution.OrderReport, error) {
	return b.query(ctx, q.ClientOrderID, "")
}

func (b *Broker) query(ctx context.Context, clientOrderID, brokerOrderID string) (execution.OrderReport, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.reloadIfStale(); err != nil {
		return execution.OrderReport{}, err
	}
	idx, ok := b.state.indexOf(clientOrderID, brokerOrderID)
	if !ok {
		return execution.OrderReport{}, fmt.Errorf("%w: simulated account has no order %s%s", execution.ErrOrderNotFound, clientOrderID, brokerOrderID)
	}
	if err := b.settle(ctx, idx); err != nil {
		return execution.OrderReport{}, err
	}
	return b.state.Orders[idx].report()
}

func (b *Broker) SettleOrphanOrders(ctx context.Context, known func(clientOrderID string) bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.reloadIfStale(); err != nil {
		return err
	}
	for idx := range b.state.Orders {
		if known(b.state.Orders[idx].ClientOrderID) {
			continue
		}
		if err := b.settle(ctx, idx); err != nil {
			return err
		}
		if o := b.state.Orders[idx]; o.isOpen() {
			return fmt.Errorf("simulated order %s of %s is still open but its WAL record is gone; it ends by itself, so try again after %s", o.BrokerOrderID, o.Session.ISO(), formatKST(o.endsAt()))
		}
	}
	return nil
}

func (b *Broker) CancelOrder(_ context.Context, req execution.CancelRequest) (execution.OrderReport, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.reloadIfStale(); err != nil {
		return execution.OrderReport{}, err
	}
	idx, ok := b.state.indexOf(req.ClientOrderID, req.BrokerOrderID)
	if !ok {
		return execution.OrderReport{}, fmt.Errorf("%w: simulated account has no order %s", execution.ErrOrderNotFound, req.ClientOrderID)
	}
	if o := b.state.Orders[idx]; !o.isOpen() || !o.cancelableAt(b.nowMicros()) {
		return execution.OrderReport{}, fmt.Errorf("%w: simulated order %s is %s in the %s call of %s", execution.ErrCancelDenied, o.BrokerOrderID, o.State, o.Call, o.Session.ISO())
	}
	if err := b.end(b.state.clone(), idx, orderEnd{state: execution.StateCanceled, reason: "canceled on request"}); err != nil {
		return execution.OrderReport{}, err
	}
	return b.state.Orders[idx].report()
}

func (o order) cancelableAt(now timeline.UtcMicros) bool {
	call, open := callAt(now)
	if !open || timeline.DateFromKSTMicros(now) != o.Session {
		return false
	}
	return call == o.Call || (o.Call == callRegular && call == callClosing)
}

type orderEnd struct {
	state  execution.OrderState
	reason string
}

func (b *Broker) end(next accountState, idx int, end orderEnd) error {
	if next.Orders[idx].isOpen() {
		next.Orders[idx].State, next.Orders[idx].EndReason = end.state, end.reason
	}
	if err := b.commit(next); err != nil {
		return err
	}
	b.verifiedThrough = timeline.Date{}
	msg := "simulated order ended without a fill"
	if next.Orders[idx].Fill.QtyTicks > 0 {
		msg = "simulated order ended with a fill"
	}
	b.logOrder(msg, next.Orders[idx])
	return nil
}

func (o order) endsAt() timeline.UtcMicros {
	if o.Call == callRegular {
		return o.Session.KSTMarketCloseMicros()
	}
	return rowFinalAt(o.Session)
}

func (b *Broker) settle(ctx context.Context, idx int) error {
	o, now := b.state.Orders[idx], b.nowMicros()
	if !o.isOpen() || now < o.endsAt() {
		return nil
	}
	if o.Call == callRegular {
		return b.end(b.state.clone(), idx, orderEnd{state: execution.StateExpired, reason: "session ended"})
	}
	row, err := b.auctionRow(ctx, o)
	if err == nil {
		return b.settleAuction(idx, row)
	}
	if errors.Is(err, ErrCorporateAction) {
		return err
	}
	if errors.Is(err, errNoSessionRow) && now >= nextOpeningCall(o.Session) {
		return b.end(b.state.clone(), idx, orderEnd{state: execution.StateExpired, reason: "no verified session row"})
	}
	b.cfg.Logger.Warn("simulated order stays open until its daily rows can be read", "client_order_id", o.ClientOrderID, "symbol", o.Symbol, "session", o.Session.ISO(), "err", err)
	return nil
}

func (b *Broker) auctionRow(ctx context.Context, o order) (kis.DualDailyBar, error) {
	span := heldSpan{Symbol: o.Symbol, Market: o.Market, Since: o.Session, Through: o.Session}
	for _, held := range b.state.heldSpans() {
		if held.Symbol == o.Symbol && held.isHeld() && held.Since.Before(o.Session) {
			span.Since = held.Since
		}
	}
	reading, err := b.readSpan(ctx, span)
	if err != nil {
		return kis.DualDailyBar{}, err
	}
	return reading.sessionRow()
}

func (o order) auctionPrice(bar pit.MarketBar) fixed.Price {
	if o.Call == callOpening {
		return bar.RawOpen
	}
	return bar.RawClose
}

func (o order) auctionRefusal(bar pit.MarketBar) (pit.BarHygiene, bool) {
	isBuy := o.Side == ledger.SideBuy
	if h := pit.CheckKRXBarHygiene(bar, isBuy); h != pit.HygieneOK {
		return h, true
	}
	if o.Call == callClosing {
		if h := pit.CheckKRXClosingAuctionLock(bar, isBuy); h != pit.HygieneOK {
			return h, true
		}
	}
	if !o.lockedAt(o.auctionPrice(bar)) {
		return pit.HygieneOK, false
	}
	if isBuy {
		return pit.HygieneLimitUpLock, true
	}
	return pit.HygieneLimitDownLock, true
}

func (b *Broker) settleAuction(idx int, row kis.DualDailyBar) error {
	next := b.state.clone()
	o := next.Orders[idx]
	if refusal, refused := o.auctionRefusal(row.Bar); refused {
		return b.end(next, idx, orderEnd{state: execution.StateExpired, reason: refusal.String()})
	}
	price := o.auctionPrice(row.Bar)
	if price.Ticks() > o.UpperLimitTicks || price.Ticks() < o.LowerLimitTicks {
		return fmt.Errorf("%w: %s %s auction price %s is outside the %s..%s band quoted at submission", ErrMarketData, o.Symbol, o.Session.ISO(),
			fixed.FormatDecimal(price.Ticks()), fixed.FormatDecimal(o.LowerLimitTicks), fixed.FormatDecimal(o.UpperLimitTicks))
	}
	if o.isLimit() && price.Ticks() >= o.LimitPriceTicks {
		return b.end(next, idx, orderEnd{state: execution.StateExpired, reason: "close not below the limit price"})
	}
	left, err := next.sessionCapLeftTicks(o, row.Bar.Volume)
	if err != nil {
		return err
	}
	if qtyTicks := min(o.QtyTicks, left); qtyTicks > 0 {
		f, err := newFill(o, price, qtyTicks, b.nowMicros())
		if err != nil {
			return err
		}
		if err := next.book(idx, f); err != nil {
			return err
		}
	}
	return b.end(next, idx, orderEnd{state: execution.StateExpired, reason: "participation cap of the session volume"})
}
