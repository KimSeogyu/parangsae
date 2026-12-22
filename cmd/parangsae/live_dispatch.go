package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/timeline"
)

type entryDispatchOutcome struct {
	cand   evaluatedDisclosure
	exitDt timeline.Date
	ord    execution.OrderRequest
	rep    execution.OrderReport
}

func (r *liveRunner) dispatchDueExits(pc *pollCycle) {
	for _, sym := range liveHeldSymbols(r.led) {
		exitDate, hasExit := r.state.targetExit[sym]
		qty := livePosQty(r.led, sym)
		if !hasExit || pc.todayDate.Before(exitDate) || r.hasActiveSymbolOrder(sym) || qty.IsZero() {
			continue
		}
		if r.state.markAllSymbolOffersFilled(sym) {
			pc.stateDirty = true
		}
		mkt, ok := r.resolveLiveSymbolMarket(pc, sym, nil)
		if !ok {
			continue
		}
		pc.mktCache[sym] = mkt
		px, ok := r.resolveLiveSpot(pc, sym)
		if !ok {
			continue
		}
		r.dispatchSingleExit(pc, sym, exitOrderQuote{mkt: mkt, qty: qty, px: px})
	}
}

type exitOrderQuote struct {
	mkt instrument.Market
	qty fixed.Qty
	px  fixed.Price
}

func (r *liveRunner) dispatchSingleExit(pc *pollCycle, sym string, q exitOrderQuote) {
	prefix := "exit"
	if r.strategyName == "kr_rights_exrights_v1" {
		prefix = "rights-exit"
	}
	epoch := r.state.exitEpoch[sym]
	intentID := fmt.Sprintf("%s:%s:%s:%d", prefix, sym, pc.todayCompact, epoch)
	for r.hasClosedExitIntent(intentID) {
		epoch++
		r.state.exitEpoch[sym] = epoch
		intentID = fmt.Sprintf("%s:%s:%s:%d", prefix, sym, pc.todayCompact, epoch)
		pc.stateDirty = true
	}
	uid := r.nextOrderSeq(int64(pc.nowUs))
	ord := execution.OrderRequest{
		ClientOrderID: fmt.Sprintf("%s:%s:%s:%d", prefix, sym, pc.todayCompact, uid),
		IntentID:      intentID, ApprovalEpoch: r.guard.CurrentHaltEpoch(),
		Symbol: sym, Market: q.mkt, Side: ledger.SideSell, Type: execution.OrderMarket, TIF: execution.TIFDay,
		Qty: q.qty, ExpectedPrice: q.px, DecisionTime: timeline.NewDecisionTime(pc.nowUs), Date: pc.todayDate, ReduceOnly: true,
	}
	rep, err := r.guard.Dispatch(pc.ctx, r.led, ord)
	if !rep.FilledQty.IsZero() {
		if fErr := r.applyDispatchedFill(pc.todayDate, ord, rep); fErr != nil {
			pc.pollFailed = true
		} else {
			pc.stateDirty = false
		}
	}
	if (rep.State.IsTerminal() || errors.Is(err, execution.ErrOrderRejected)) && !r.hasActiveSymbolOrder(sym) && !livePosQty(r.led, sym).IsZero() {
		r.state.bumpExitEpoch(sym)
		pc.stateDirty = true
	}
	if err != nil {
		r.logger.Error("dispatch exit order failed", "symbol", sym, "client_order_id", ord.ClientOrderID, "err", err)
		pc.pollFailed = true
	}
}

func (r *liveRunner) recordEntryTarget(cand evaluatedDisclosure, exitDt timeline.Date, nowUs timeline.UtcMicros) {
	sym, rceptNo := cand.item.StockCode, cand.item.RceptNo
	r.state.seenRcept[rceptNo] = true
	r.state.targetExit[sym] = exitDt
	r.state.pendingRcept[sym] = rceptNo
	r.state.entryAvail[sym] = int64(nowUs)
	r.state.symbolMarket[sym] = cand.market
}

func (r *liveRunner) handleEntryDispatchError(pc *pollCycle, out entryDispatchOutcome, err error) int64 {
	r.logger.Error("dispatch entry order failed", "symbol", out.ord.Symbol, "rcept_no", out.cand.item.RceptNo, "client_order_id", out.ord.ClientOrderID, "err", err)
	pc.pollFailed = true
	if !out.rep.FilledQty.IsZero() {
		r.recordEntryTarget(out.cand, out.exitDt, pc.nowUs)
		r.state.filledRcepts[out.cand.item.RceptNo] = true
		if fErr := r.applyDispatchedFill(pc.todayDate, out.ord, out.rep); fErr != nil {
			r.logger.Error("apply fill after dispatch error failed", "err", fErr)
		} else {
			pc.stateDirty = false
		}
		return r.availableEntryCashTicks()
	}
	if errors.Is(err, execution.ErrOrderRejected) {
		r.state.seenRcept[out.cand.item.RceptNo] = true
		pc.stateDirty = true
		return r.availableEntryCashTicks()
	}
	if out.rep.State == execution.StateUnknown || out.rep.State == execution.StateAcked || out.rep.State == execution.StatePartiallyFilled {
		r.recordEntryTarget(out.cand, out.exitDt, pc.nowUs)
		if sErr := saveLiveSnapshot(r.ledgerStatePath, r.led, r.state); sErr != nil {
			r.logger.Error("persist ledger snapshot after unknown order failed", "err", sErr)
		} else {
			pc.stateDirty = false
		}
	}
	return r.availableEntryCashTicks()
}

func (r *liveRunner) dispatchEntryCandidates(pc *pollCycle, candidates []evaluatedDisclosure) {
	if len(candidates) == 0 {
		return
	}
	if r.guard.IsHalted() {
		r.logger.Error("executor halted; stopping non-reduce-only dispatch", "halt_epoch", r.guard.CurrentHaltEpoch())
		pc.pollFailed = true
		return
	}
	remCashTicks := r.availableEntryCashTicks()
	for _, cand := range candidates {
		if r.guard.IsHalted() {
			r.logger.Error("executor halted mid-cycle; stopping non-reduce-only dispatch", "halt_epoch", r.guard.CurrentHaltEpoch())
			pc.pollFailed = true
			return
		}
		nextCash, stop := r.dispatchSingleEntry(pc, cand, remCashTicks)
		remCashTicks = nextCash
		if stop {
			return
		}
	}
}

func (r *liveRunner) dispatchSingleEntry(pc *pollCycle, cand evaluatedDisclosure, remCashTicks int64) (int64, bool) {
	sym, rceptNo := cand.item.StockCode, cand.item.RceptNo
	exitDt, prefix, eligible := r.evaluateEntryEligibility(cand, pc.todayDate, pc.nowUs)
	_, hasTarget := r.state.targetExit[sym]
	if !eligible || r.state.filledRcepts[rceptNo] || hasTarget || !livePosQty(r.led, sym).IsZero() || r.hasActiveSymbolOrder(sym) {
		r.state.seenRcept[rceptNo] = true
		pc.stateDirty = true
		return remCashTicks, false
	}
	qty, reservedTicks, ok := sizeLiveEntry(remCashTicks, cand.spot, r.maxOrderKRW)
	if !ok {
		return remCashTicks, false
	}
	uid := r.nextOrderSeq(int64(pc.nowUs))
	ord := execution.OrderRequest{
		ClientOrderID: fmt.Sprintf("%s:%s:%s:%d", prefix, sym, rceptNo, uid),
		IntentID:      fmt.Sprintf("%s:%s:%s", prefix, sym, rceptNo),
		ApprovalEpoch: r.guard.CurrentHaltEpoch(),
		Symbol:        sym, Market: cand.market, Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: execution.TIFDay,
		Qty: qty, ExpectedPrice: cand.spot, DecisionTime: timeline.NewDecisionTime(pc.nowUs), Date: pc.todayDate,
	}
	rep, err := r.guard.Dispatch(pc.ctx, r.led, ord)
	if err != nil {
		nextCash := r.handleEntryDispatchError(pc, entryDispatchOutcome{cand: cand, exitDt: exitDt, ord: ord, rep: rep}, err)
		return nextCash, r.guard.IsHalted()
	}
	return r.finalizeEntryDispatch(pc, entryDispatchOutcome{cand: cand, exitDt: exitDt, ord: ord, rep: rep}, remCashTicks, reservedTicks)
}

func (r *liveRunner) finalizeEntryDispatch(pc *pollCycle, out entryDispatchOutcome, remCashTicks, reservedTicks int64) (int64, bool) {
	r.logger.Info("intraday entry order dispatched", "client_order_id", out.ord.ClientOrderID, "broker_order_id", out.rep.BrokerOrderID, "state", out.rep.State.String(), "symbol", out.ord.Symbol, "qty_whole", out.ord.Qty.WholeInt())
	r.recordEntryTarget(out.cand, out.exitDt, pc.nowUs)
	pc.stateDirty = true
	if !out.rep.FilledQty.IsZero() {
		r.state.filledRcepts[out.cand.item.RceptNo] = true
		if fErr := r.applyDispatchedFill(pc.todayDate, out.ord, out.rep); fErr != nil {
			pc.pollFailed = true
		} else {
			pc.stateDirty = false
		}
		nextCash := r.availableEntryCashTicks()
		if r.guard.IsHalted() {
			pc.pollFailed = true
			return nextCash, true
		}
		return nextCash, false
	}
	nextCash := max(remCashTicks-reservedTicks, 0)
	if sErr := saveLiveSnapshot(r.ledgerStatePath, r.led, r.state); sErr != nil {
		r.logger.Error("persist ledger snapshot failed", "err", sErr)
		pc.pollFailed = true
	} else {
		pc.stateDirty = false
	}
	return nextCash, false
}

func (r *liveRunner) pollOnce(pollCtx context.Context, now time.Time) error {
	nowUs := max(timeline.UtcMicros(now.UTC().UnixMicro()), 1)
	todayDate := timeline.DateFromKSTMicros(nowUs)
	pc := &pollCycle{
		ctx: pollCtx, nowUs: nowUs, todayDate: todayDate, todayCompact: todayDate.Compact(),
		spotCache: make(map[string]fixed.Price), mktCache: make(map[string]instrument.Market),
	}
	if err := r.syncWorkingOrders(pollCtx, todayDate); err != nil {
		r.logger.Error("sync working orders failed", "date", todayDate.ISO(), "err", err)
		pc.pollFailed = true
	}
	if r.rotateKSTDayAndPrune(todayDate, pc.todayCompact) {
		pc.stateDirty = true
	}
	prevPending := len(r.led.Pending)
	if err := r.led.SettlePending(todayDate); err != nil {
		r.logger.Error("settle pending cash failed", "date", todayDate.ISO(), "err", err)
		return err
	}
	if len(r.led.Pending) != prevPending || r.cleanupInactiveTargets() {
		pc.stateDirty = true
	}
	var candidates []evaluatedDisclosure
	for _, item := range r.pollIntradayFilings(pc) {
		cand, ok := r.evaluateSingleDisclosure(pc, item)
		if !ok || r.handleTenderDisclosure(pc, cand) {
			continue
		}
		candidates = append(candidates, cand)
	}
	r.dispatchDueExits(pc)
	r.dispatchEntryCandidates(pc, candidates)
	if pc.stateDirty {
		if sErr := saveLiveSnapshot(r.ledgerStatePath, r.led, r.state); sErr != nil {
			r.logger.Error("persist ledger snapshot failed", "err", sErr)
			pc.pollFailed = true
		}
	}
	if pc.pollFailed {
		return errors.New("live: intraday poll cycle failed")
	}
	return nil
}
