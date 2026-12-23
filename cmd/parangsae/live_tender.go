package main

import (
	"github.com/KimSeogyu/parangsae/internal/event/tender"
)

func (r *liveRunner) cancelOpenBuysOnWithdrawal(pc *pollCycle, sym string) {
	if !pc.windows.cancels || pc.runCtx.Err() != nil {
		return
	}
	for _, buyCID := range r.openWorkingBuyOrderIDs(sym) {
		ctx, cancel := pc.orderContext()
		cErr := r.cancelWorkingOrder(ctx, pc.todayDate, buyCID)
		cancel()
		if cErr != nil {
			r.logger.Error("cancel working buy on withdrawn tender failed", "symbol", sym, "client_order_id", buyCID, "err", cErr)
			pc.pollFailed = true
		}
	}
}

func (r *liveRunner) settleWithdrawal(pc *pollCycle, rceptNo string) {
	r.state.seenRcept[rceptNo] = true
	r.state.settleFiling(rceptNo)
	pc.stateDirty = true
}

func (r *liveRunner) handleTenderCancellation(pc *pollCycle, pf parsedFiling, sym string) {
	seenUs, rceptNo := pf.filing.seenUs, pf.item.RceptNo
	if seenUs > r.state.cancelledAvail[sym] {
		r.state.cancelledAvail[sym] = seenUs
		pc.stateDirty = true
	}
	if rceptNo > r.state.cancelledRcept[sym] {
		r.state.cancelledRcept[sym] = rceptNo
		pc.stateDirty = true
	}
	if !r.state.withdrawalMatchesEntry(sym, pf.filing, pf.parsed.Supersedes) {
		r.state.consumeWithdrawnRival(sym, pf.filing.parent)
		r.settleWithdrawal(pc, rceptNo)
		return
	}
	if r.state.markAllSymbolOffersFilled(sym) {
		pc.stateDirty = true
	}
	delete(r.state.activeOffers, sym)
	r.cancelOpenBuysOnWithdrawal(pc, sym)
	stillActive := r.hasActiveSymbolOrder(sym)
	if livePosQty(r.led, sym).IsZero() && !stillActive {
		r.clearSymbolTarget(sym)
		r.settleWithdrawal(pc, rceptNo)
		return
	}
	r.state.targetExit[sym] = pc.todayDate
	r.state.symbolMarket[sym] = pf.market
	delete(r.state.entryEndDate, sym)
	pc.stateDirty = true
	if !stillActive {
		r.settleWithdrawal(pc, rceptNo)
	}
}

func (r *liveRunner) recordTenderOffer(pc *pollCycle, sym, rceptNo string) {
	if r.state.recordActiveOffer(sym, rceptNo) {
		pc.stateDirty = true
	}
	if !r.state.isPostCancelRivalOffer(sym, rceptNo) && !livePosQty(r.led, sym).IsZero() && r.state.markAllSymbolOffersFilled(sym) {
		pc.stateDirty = true
	}
}

func (r *liveRunner) handleTenderDisclosure(pc *pollCycle, pf parsedFiling) bool {
	if r.strategyName != "kr_tender_exchange_v1" {
		return false
	}
	if od, isOffer := pf.parsed.Detail.(tender.OfferDoc); isOffer && od.StockCode != "" {
		r.recordTenderOffer(pc, od.StockCode, pf.item.RceptNo)
		return false
	}
	resDoc, isRes := pf.parsed.Detail.(tender.ResultDoc)
	if !isRes {
		return false
	}
	if resDoc.WasCancelled && resDoc.StockCode != "" {
		r.handleTenderCancellation(pc, pf, resDoc.StockCode)
		return true
	}
	r.settleWithdrawal(pc, pf.item.RceptNo)
	return true
}
