package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const closingCallBuyLimitBps int64 = 100

func liveAdapterIntentID(strategy string, decision timeline.Date, o liveAdapterOrder) string {
	side := "buy"
	if o.side == ledger.SideSell {
		side = "sell"
	}
	return fmt.Sprintf("%s:%s:%s:%s", strategy, decision.Compact(), o.symbol, side)
}

func liveAdapterWindowOpen(tif execution.TimeInForce, windows liveSessionWindows) bool {
	switch tif {
	case execution.TIFMOC:
		return windows.closingAuction
	case execution.TIFDay:
		return windows.openingAuction
	default:
		return false
	}
}

func (r *liveRunner) intentProgress(intentID string) (int64, bool) {
	var filled int64
	active := false
	for _, e := range r.uniqueWALOrderEntries() {
		if e.IntentID != intentID {
			continue
		}
		filled += e.FilledQty.Ticks()
		if isLiveOrderActiveAtVenue(e) {
			active = true
		}
	}
	return filled, active
}

func (r *liveRunner) adapterRemainingTicks(intent string, o liveAdapterOrder) int64 {
	filled, active := r.intentProgress(intent)
	if active {
		return 0
	}
	limitTicks := o.qty.Ticks()
	if approved, hasPrior := r.approvedIntentQty(intent); hasPrior {
		limitTicks = min(limitTicks, approved.Ticks())
	}
	return limitTicks - filled
}

func (r *liveRunner) reportHaltBlockedIntent(intent string) {
	epoch := r.guard.CurrentHaltEpoch()
	if reported, ok := r.haltBlocked[intent]; ok && reported == epoch {
		return
	}
	if r.haltBlocked == nil {
		r.haltBlocked = make(map[string]uint64)
	}
	r.haltBlocked[intent] = epoch
	r.logger.Error("executor halted; live adapter order paused until an operator reset", "intent_id", intent, "halt_epoch", epoch)
}

func (r *liveRunner) newRiskBlocked(pc *pollCycle, intent string) bool {
	if r.hasUnbookedFill() {
		pc.pollFailed = true
		return true
	}
	if r.guard.IsHalted() {
		r.reportHaltBlockedIntent(intent)
		return true
	}
	return false
}

func (r *liveRunner) classifyAdapterDispatch(intent string, req execution.OrderRequest, rep execution.OrderReport, err error) error {
	switch {
	case err == nil:
		r.logger.Info("live adapter order dispatched", "client_order_id", req.ClientOrderID, "intent_id", intent, "state", rep.State.String(), "qty_whole", req.Qty.WholeInt(), "limit_price_ticks", req.LimitPrice.Ticks())
		return nil
	case errors.Is(err, execution.ErrIntentConflict):
		if r.adapterSpent == nil {
			r.adapterSpent = make(map[string]bool)
		}
		r.adapterSpent[intent] = true
		r.logger.Warn("live adapter intent closed by the executor", "intent_id", intent, "err", err)
		return nil
	case errors.Is(err, execution.ErrOrderRejected):
		r.logger.Warn("live adapter order rejected by the broker; retrying within the auction window", "intent_id", intent, "limit_price_ticks", req.LimitPrice.Ticks(), "err", err)
		return nil
	default:
		r.logger.Error("dispatch live adapter order failed", "intent_id", intent, "err", err)
		return err
	}
}

type adapterDispatchPrice struct {
	orderType execution.OrderType
	limit     fixed.Price
	expected  fixed.Price
}

func closingCallBuyLimit(price fixed.Price, market instrument.Market, date timeline.Date) (fixed.Price, error) {
	won, err := fixed.MulDivFloor(price.Ticks(), fixed.BpsDenom+closingCallBuyLimitBps, fixed.BpsDenom*fixed.Scale)
	if err != nil {
		return fixed.Price{}, err
	}
	return fixed.PriceFromInt(won - won%instrument.KRXTickSizeWon(won, market, date))
}

func (r *liveRunner) priceClosingCallBuy(ctx context.Context, pc *pollCycle, o liveAdapterOrder) (adapterDispatchPrice, bool) {
	quote, err := r.quotes.FetchSessionQuote(ctx, o.symbol)
	if err != nil {
		r.logger.Error("live adapter buy held: fetch session quote failed", "symbol", o.symbol, "err", err)
		pc.pollFailed = true
		return adapterDispatchPrice{}, false
	}
	limit, err := closingCallBuyLimit(quote.Price, o.market, pc.todayDate)
	if err != nil {
		r.logger.Error("live adapter buy held: no usable limit price", "symbol", o.symbol, "price_ticks", quote.Price.Ticks(), "err", err)
		pc.pollFailed = true
		return adapterDispatchPrice{}, false
	}
	if limit.Ticks() > quote.UpperLimit.Ticks() {
		r.logger.Warn("live adapter buy held: its limit would be above the day's upper price limit", "symbol", o.symbol,
			"price_ticks", quote.Price.Ticks(), "limit_price_ticks", limit.Ticks(), "upper_limit_ticks", quote.UpperLimit.Ticks())
		return adapterDispatchPrice{}, false
	}
	return adapterDispatchPrice{orderType: execution.OrderLimit, limit: limit, expected: quote.Price}, true
}

func (r *liveRunner) priceAdapterDispatch(pc *pollCycle, o liveAdapterOrder) (adapterDispatchPrice, bool) {
	ctx, cancel := pc.orderContext()
	defer cancel()
	if o.side == ledger.SideBuy && o.tif == execution.TIFMOC {
		return r.priceClosingCallBuy(ctx, pc, o)
	}
	market := adapterDispatchPrice{orderType: execution.OrderMarket, expected: o.expected}
	if o.side != ledger.SideBuy || r.maxOrderKRW.Ticks() <= 0 {
		return market, true
	}
	spot, ok := r.resolveLiveSpot(ctx, pc, o.symbol)
	if spot.Ticks() > market.expected.Ticks() {
		market.expected = spot
	}
	return market, ok
}

func (r *liveRunner) capAdapterDispatch(o liveAdapterOrder, price adapterDispatchPrice, remTicks int64) (int64, bool) {
	if o.side != ledger.SideBuy || r.maxOrderKRW.Ticks() <= 0 {
		return remTicks, true
	}
	unitTicks := max(price.limit.Ticks(), price.expected.Ticks())
	capTicks := r.maxOrderKRW.Ticks() / unitTicks * fixed.Scale
	if capTicks <= 0 {
		r.logger.Warn("live adapter buy held: one share exceeds --max-order-krw at the dispatch price", "symbol", o.symbol, "price_ticks", unitTicks, "max_order_ticks", r.maxOrderKRW.Ticks())
		return 0, false
	}
	if capTicks < remTicks {
		r.logger.Warn("live adapter buy shrunk to --max-order-krw at the dispatch price", "symbol", o.symbol, "price_ticks", unitTicks, "decided_qty_ticks", remTicks, "capped_qty_ticks", capTicks)
	}
	return min(remTicks, capTicks), true
}

func (r *liveRunner) dispatchAdapterOrder(pc *pollCycle, st *liveAdapterState, o liveAdapterOrder) error {
	if !liveAdapterWindowOpen(o.tif, pc.windows) {
		return nil
	}
	intent := liveAdapterIntentID(st.strategy, st.decidedThrough, o)
	if r.adapterSpent[intent] {
		return nil
	}
	remTicks := r.adapterRemainingTicks(intent, o)
	if remTicks <= 0 {
		return nil
	}
	if !o.reduceOnly && r.newRiskBlocked(pc, intent) {
		return nil
	}
	price, ok := r.priceAdapterDispatch(pc, o)
	if !ok {
		return nil
	}
	if remTicks, ok = r.capAdapterDispatch(o, price, remTicks); !ok {
		return nil
	}
	remQty, err := fixed.NewQty(remTicks)
	if err != nil {
		return err
	}
	req, err := prepareLiveOrder(execution.OrderRequest{
		IntentID: intent, Symbol: o.symbol, Market: o.market, Side: o.side, Type: price.orderType, TIF: execution.TIFDay,
		Qty: remQty, LimitPrice: price.limit, ExpectedPrice: price.expected, Date: pc.todayDate, ReduceOnly: o.reduceOnly,
	}, liveOrderParams{approvalEpoch: r.guard.CurrentHaltEpoch(), latestBar: pit.MarketBar{}, nowUs: pc.nowUs, seq: uint64(r.nextOrderSeq(int64(pc.nowUs)))})
	if err != nil {
		r.logger.Error("live adapter order rejected before PRE_SUBMIT", "intent_id", intent, "err", err)
		return err
	}
	ctx, cancel := pc.orderContext()
	defer cancel()
	rep, err := r.guard.Dispatch(ctx, r.led, req)
	var fillErr error
	if !rep.FilledQty.IsZero() {
		fillErr = r.applyDispatchedFill(pc.todayDate, req, rep)
	}
	dispatchErr := r.classifyAdapterDispatch(intent, req, rep, err)
	if fillErr != nil {
		return fillErr
	}
	return dispatchErr
}

func (r *liveRunner) dispatchAdapterBook(pc *pollCycle) error {
	st := r.state.adapter
	if st == nil || len(st.book) == 0 || pc.todayDate != instrument.AddKRXTradingDays(st.decidedThrough, 1) {
		return nil
	}
	var firstErr error
	for _, o := range st.book {
		if err := r.dispatchAdapterOrder(pc, st, o); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (r *liveRunner) decideAdapterIfDue(pc *pollCycle, now time.Time) (bool, error) {
	session := liveLatestCompletedSession(now)
	if st := r.state.adapter; st != nil && !st.decidedThrough.Before(session) {
		return true, nil
	}
	if working := r.pendingOrdersBySymbol(); len(working) > 0 {
		r.logger.Info("live adapter decision waits for working orders to resolve", "session", session.ISO(), "working_symbols", len(working))
		return false, nil
	}
	if r.hasUnbookedFill() {
		r.logger.Error("live adapter decision held", "session", session.ISO(), "err", errFillNotBooked)
		pc.pollFailed = true
		return false, nil
	}
	prev := r.state.adapter
	if err := r.decideAdapterSession(pc.ctx, session); err != nil {
		r.logger.Error("live adapter decision failed", "session", session.ISO(), "err", err)
		pc.pollFailed = true
		return false, nil
	}
	if err := saveLiveSnapshot(r.ledgerStatePath, r.led, r.state); err != nil {
		r.state.adapter = prev
		r.logger.Error("persist live adapter decision failed; holding its orders", "session", session.ISO(), "err", err)
		return false, errLiveAdapterPollFailed
	}
	r.adapterFetch = nil
	r.logger.Info("live adapter decision recorded", "session", session.ISO(), "orders", len(r.state.adapter.book))
	return true, nil
}

var errLiveAdapterPollFailed = errors.New("live: adapter poll cycle failed")

func (r *liveRunner) pollAdapter(pc *pollCycle, now time.Time) error {
	decided, err := r.decideAdapterIfDue(pc, now)
	if err != nil {
		return err
	}
	if decided {
		if err := r.settlePendingCash(pc); err != nil {
			return err
		}
	}
	if err := r.dispatchAdapterBook(pc); err != nil {
		pc.pollFailed = true
	}
	return r.finishPollCycle(pc, errLiveAdapterPollFailed)
}
