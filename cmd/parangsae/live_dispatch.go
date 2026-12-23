package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type entryDispatchOutcome struct {
	cand evaluatedDisclosure
	ord  execution.OrderRequest
	rep  execution.OrderReport
}

func (r *liveRunner) dispatchDueExits(pc *pollCycle) {
	if !pc.windows.marketOrders {
		return
	}
	for _, sym := range liveHeldSymbols(r.led) {
		if exitDate, hasExit := r.state.targetExit[sym]; hasExit && !pc.todayDate.Before(exitDate) && !r.hasActiveSymbolOrder(sym) {
			r.dispatchDueExit(pc, sym)
		}
	}
}

func (r *liveRunner) dispatchDueExit(pc *pollCycle, sym string) {
	if r.state.markAllSymbolOffersFilled(sym) {
		pc.stateDirty = true
	}
	ctx, cancel := pc.orderContext()
	defer cancel()
	mkt, ok := r.resolveLiveSymbolMarket(ctx, pc, sym, nil)
	if !ok {
		return
	}
	pc.mktCache[sym] = mkt
	px, ok := r.resolveLiveSpot(ctx, pc, sym)
	if !ok {
		return
	}
	r.dispatchSingleExit(ctx, pc, sym, exitOrderQuote{mkt: mkt, qty: livePosQty(r.led, sym), px: px})
}

type exitOrderQuote struct {
	mkt instrument.Market
	qty fixed.Qty
	px  fixed.Price
}

func (r *liveRunner) dispatchSingleExit(ctx context.Context, pc *pollCycle, sym string, q exitOrderQuote) {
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
	rep, err := r.guard.Dispatch(ctx, r.led, ord)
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

func (r *liveRunner) persistEntryTarget(cand evaluatedDisclosure) error {
	sym := cand.item.StockCode
	r.state.targetExit[sym] = cand.plan.exitDt
	r.state.pendingRcept[sym] = cand.item.RceptNo
	r.state.entryAvail[sym] = cand.seenUs
	r.state.entryEndDate[sym] = cand.plan.endDt
	r.state.symbolMarket[sym] = cand.market
	if err := saveLiveSnapshot(r.ledgerStatePath, r.led, r.state); err != nil {
		r.clearSymbolTarget(sym)
		return err
	}
	return nil
}

func (r *liveRunner) handleEntryDispatchError(pc *pollCycle, out entryDispatchOutcome, err error) int64 {
	rceptNo := out.cand.item.RceptNo
	r.logger.Error("dispatch entry order failed", "symbol", out.ord.Symbol, "rcept_no", rceptNo, "client_order_id", out.ord.ClientOrderID, "err", err)
	pc.pollFailed = true
	if !out.rep.FilledQty.IsZero() {
		r.state.seenRcept[rceptNo] = true
		r.state.markFilled(rceptNo)
		r.state.settleFiling(rceptNo)
		if fErr := r.applyDispatchedFill(pc.todayDate, out.ord, out.rep); fErr != nil {
			r.logger.Error("apply fill after dispatch error failed", "err", fErr)
		} else {
			pc.stateDirty = false
		}
		return r.availableEntryCashTicks()
	}
	if !r.hasActiveSymbolOrder(out.ord.Symbol) {
		r.clearSymbolTarget(out.ord.Symbol)
		pc.stateDirty = true
	}
	if errors.Is(err, execution.ErrIntentConflict) {
		r.state.seenRcept[rceptNo] = true
		r.state.settleFiling(rceptNo)
		pc.stateDirty = true
		return r.availableEntryCashTicks()
	}
	if errors.Is(err, execution.ErrOrderRejected) {
		r.state.seenRcept[rceptNo] = true
		pc.stateDirty = true
		return r.availableEntryCashTicks()
	}
	if out.rep.State == execution.StateUnknown || out.rep.State == execution.StateAcked || out.rep.State == execution.StatePartiallyFilled {
		r.state.seenRcept[rceptNo] = true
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
	remCashTicks := r.availableEntryCashTicks()
	for _, cand := range candidates {
		nextCash, stop := r.dispatchSingleEntry(pc, cand, remCashTicks)
		remCashTicks = nextCash
		if stop {
			return
		}
	}
}

func (r *liveRunner) reportHaltBlockedEntry(pc *pollCycle, cand evaluatedDisclosure) {
	sym, rceptNo := cand.item.StockCode, cand.item.RceptNo
	epoch := r.guard.CurrentHaltEpoch()
	if reported, ok := r.haltBlocked[rceptNo]; ok && reported == epoch {
		r.logger.Warn("executor halted; eligible entry still paused until an operator reset", "rcept_no", rceptNo, "symbol", sym, "halt_epoch", epoch)
		return
	}
	if r.haltBlocked == nil {
		r.haltBlocked = make(map[string]uint64)
	}
	r.haltBlocked[rceptNo] = epoch
	r.logger.Error("executor halted; stopping non-reduce-only dispatch", "rcept_no", rceptNo, "symbol", sym, "halt_epoch", epoch)
	pc.pollFailed = true
}

func (r *liveRunner) entryCandidateDispatchable(pc *pollCycle, cand evaluatedDisclosure) bool {
	sym, rceptNo := cand.item.StockCode, cand.item.RceptNo
	if r.state.isConsumed(rceptNo) {
		if r.state.settleFiling(rceptNo) {
			pc.stateDirty = true
		}
		return false
	}
	if _, hasTarget := r.state.targetExit[sym]; hasTarget || !r.isAfterTenderCancel(r.state.filings[rceptNo]) {
		return false
	}
	if !livePosQty(r.led, sym).IsZero() || r.hasActiveSymbolOrder(sym) {
		return false
	}
	if unread := r.state.unreadRevisionOf(cand.item); unread != "" {
		r.logger.Info("eligible entry waits for the document of a later amendment or withdrawal", "rcept_no", rceptNo, "symbol", sym, "unread_rcept_no", unread)
		return false
	}
	if r.guard.IsHalted() {
		r.reportHaltBlockedEntry(pc, cand)
		return false
	}
	if r.hasUnbookedFill() {
		r.logger.Error("eligible entry held", "rcept_no", rceptNo, "symbol", sym, "err", errFillNotBooked)
		pc.pollFailed = true
		return false
	}
	return true
}

func (r *liveRunner) dispatchSingleEntry(pc *pollCycle, cand evaluatedDisclosure, remCashTicks int64) (int64, bool) {
	if !r.entryCandidateDispatchable(pc, cand) {
		return remCashTicks, false
	}
	sym, rceptNo, prefix := cand.item.StockCode, cand.item.RceptNo, cand.plan.prefix
	qty, reservedTicks, ok := sizeLiveEntry(remCashTicks, cand.spot, r.maxOrderKRW)
	if !ok {
		return remCashTicks, false
	}
	intentID := fmt.Sprintf("%s:%s:%s", prefix, sym, rceptNo)
	if approved, hasPrior := r.approvedIntentQty(intentID); hasPrior && qty.Ticks() > approved.Ticks() {
		qty = approved
	}
	uid := r.nextOrderSeq(int64(pc.nowUs))
	ord := execution.OrderRequest{
		ClientOrderID: fmt.Sprintf("%s:%s:%s:%d", prefix, sym, rceptNo, uid),
		IntentID:      intentID,
		ApprovalEpoch: r.guard.CurrentHaltEpoch(),
		Symbol:        sym, Market: cand.market, Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: execution.TIFDay,
		Qty: qty, ExpectedPrice: cand.spot, DecisionTime: timeline.NewDecisionTime(pc.nowUs), Date: pc.todayDate,
	}
	if err := r.persistEntryTarget(cand); err != nil {
		r.logger.Error("persist entry target failed; holding its order", "symbol", sym, "rcept_no", rceptNo, "err", err)
		pc.pollFailed = true
		return remCashTicks, false
	}
	ctx, cancel := pc.orderContext()
	defer cancel()
	rep, err := r.guard.Dispatch(ctx, r.led, ord)
	if err != nil {
		nextCash := r.handleEntryDispatchError(pc, entryDispatchOutcome{cand: cand, ord: ord, rep: rep}, err)
		return nextCash, r.guard.IsHalted()
	}
	return r.finalizeEntryDispatch(pc, entryDispatchOutcome{cand: cand, ord: ord, rep: rep}, remCashTicks, reservedTicks)
}

func (r *liveRunner) finalizeEntryDispatch(pc *pollCycle, out entryDispatchOutcome, remCashTicks, reservedTicks int64) (int64, bool) {
	r.logger.Info("intraday entry order dispatched", "client_order_id", out.ord.ClientOrderID, "broker_order_id", out.rep.BrokerOrderID, "state", out.rep.State.String(), "symbol", out.ord.Symbol, "qty_whole", out.ord.Qty.WholeInt())
	r.state.seenRcept[out.cand.item.RceptNo] = true
	pc.stateDirty = true
	if !out.rep.FilledQty.IsZero() {
		r.state.markFilled(out.cand.item.RceptNo)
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
