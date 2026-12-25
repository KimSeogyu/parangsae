package runtime

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func collectGroupMarket(matcher *BookMatcher, st *RuntimeState, availUs int64, group []timeline.Fact) (map[spec.InstrumentID]timeline.BarPayload, map[uint32]bool) {
	bars, quoteKeys := make(map[spec.InstrumentID]timeline.BarPayload), make(map[uint32]bool)
	for _, f := range group {
		switch f.Kind {
		case timeline.FactBar:
			if b, ok := f.Bar(); ok {
				if id, okID := st.cfg.Interner.InstrumentByKey(f.InstrumentKey); okID {
					b.Date = st.tradingDate(id, availUs)
					bars[id] = b
				}
			}
		case timeline.FactQuoteL1, timeline.FactBookL2Snapshot, timeline.FactBookL2Delta:
			if matcher != nil {
				matcher.OnFact(f)
			}
			quoteKeys[f.InstrumentKey] = true
		}
	}
	return bars, quoteKeys
}

func isBookOrderResting(wo WorkingOrderView, ps *simOrderState) bool {
	if wo.OrderType == spec.OrderMarket || wo.TIF == spec.TIFIOC || wo.TIF == spec.TIFFOK {
		return false
	}
	return ps.hasRested
}

func effectiveBookFeeBps(listing spec.ListingSpec, isMaker bool, stress int) fixed.Bps {
	bps := listing.TakerFeeBps.Int64()
	if isMaker {
		bps = listing.MakerFeeBps.Int64()
	}
	return fixed.MustBps(min(fixed.BpsDenom, bps*int64(max(1, stress))))
}

func resolveFillFeeAsset(st *RuntimeState, wo WorkingOrderView, listing spec.ListingSpec) spec.AssetID {
	feeAsset := listing.QuoteAsset
	if wo.InstrumentID.MarketType == spec.MarketPerp {
		feeAsset = listing.MarginAsset
	}
	if v, err := st.cfg.Registry.Venue(wo.Realm.VenueID); err == nil && v.DefaultFeeAsset != "" {
		feeAsset = v.DefaultFeeAsset
	}
	return feeAsset
}

func (vm *VenueMechanics) Step2bMOCAndAutoCover(st *RuntimeState, availUs int64, group []timeline.Fact) ([]StepOutput, error) {
	bars, _ := collectGroupMarket(nil, st, availUs, group)
	var outs []StepOutput
	for _, wo := range st.WorkingOrders() {
		if wo.TIF == spec.TIFMOC {
			if err := vm.settleMOCOrder(orderMatchCtx{st: st, availUs: availUs, wo: wo, bars: bars, outs: &outs}); err != nil {
				return outs, err
			}
		}
	}
	err := vm.autoCoverMaturedShorts(orderMatchCtx{st: st, availUs: availUs, bars: bars, outs: &outs})
	return outs, err
}

func (vm *VenueMechanics) settleMOCOrder(mc orderMatchCtx) error {
	ps := vm.pending[mc.wo.ClientOrderID]
	if ps == nil {
		ps = &simOrderState{}
		vm.pending[mc.wo.ClientOrderID] = ps
	}
	if ps.delayRemaining > 0 {
		ps.delayRemaining--
		if ps.delayRemaining > 0 {
			return nil
		}
	}
	bar, ok := mc.bars[mc.wo.InstrumentID]
	listing, lErr := mc.st.listingAt(mc.wo.InstrumentID, mc.availUs)
	if !ok || lErr != nil || spec.CheckKRXClosingAuctionLock(bar, listing.Board, mc.wo.Side == spec.SideBuy) {
		return vm.cancelImmediate(cancelReq{st: mc.st, availUs: mc.availUs, cid: mc.wo.ClientOrderID, reason: CancelReasonExpired, outs: mc.outs})
	}
	mc.ps, mc.listing = &simOrderState{}, listing
	if err := vm.matchByBar(mc, bar); err != nil {
		return err
	}
	if _, stillOpen := mc.st.Order(mc.wo.ClientOrderID); stillOpen {
		return vm.cancelImmediate(cancelReq{st: mc.st, availUs: mc.availUs, cid: mc.wo.ClientOrderID, reason: CancelReasonExpired, outs: mc.outs})
	}
	return nil
}

func (vm *VenueMechanics) autoCoverMaturedShorts(mc orderMatchCtx) error {
	for _, r := range mc.st.realms {
		if err := vm.coverDueRealmShorts(mc, r); err != nil {
			return err
		}
	}
	return nil
}

func (vm *VenueMechanics) coverDueRealmShorts(mc orderMatchCtx, r spec.Realm) error {
	snap, err := mc.st.accounts[r].Snapshot()
	if err != nil {
		return err
	}
	due := make(map[spec.InstrumentID]fixed.Int128)
	for _, lot := range snap.ShortLots {
		if lot.MaturityAvailUs > 0 && mc.availUs >= lot.MaturityAvailUs {
			due[lot.InstrumentID], _ = due[lot.InstrumentID].Add(lot.Qty)
		}
	}
	for _, id := range sortedInstrumentKeys(due) {
		qty := due[id]
		bar, ok := mc.bars[id]
		listing, lErr := mc.st.listingAt(id, mc.availUs)
		if !ok || lErr != nil || bar.Close.Sign() <= 0 {
			continue
		}
		mc.listing = listing
		if err := vm.emitShortCoverOrder(mc, r, id, qty); err != nil {
			return err
		}
	}
	return nil
}

func (vm *VenueMechanics) emitShortCoverOrder(mc orderMatchCtx, r spec.Realm, id spec.InstrumentID, qty fixed.Int128) error {
	bar := mc.bars[id]
	mc.st.externalOrderSeq++
	cid := DeriveExternalClientOrderID(r, mc.st.cfg.DefaultSleeveID, mc.st.externalOrderSeq)
	key, _ := mc.st.cfg.Interner.KeyFor(id)
	meta := timeline.ControlMeta{
		OrderAction: timeline.OrderActionSubmit, RealmKey: r.String(), SleeveID: mc.st.cfg.DefaultSleeveID,
		ClientOrderID: cid, SubmittedAtUs: mc.availUs, Side: encodeSide(spec.SideBuy),
		OrderType: encodeOrderType(spec.OrderMarket), TIF: encodeTIF(spec.TIFMOC), Qty: qty, ReduceOnly: true,
	}
	for _, kind := range []timeline.FactKind{timeline.FactExternalOrderSubmitted, timeline.FactOrderAck} {
		if err := emitStepFact(mc.st, mc.outs, timeline.NewControlFact(vm.nextTS(mc.availUs), kind, key, meta)); err != nil {
			return err
		}
	}
	if wo, ok := mc.st.Order(cid); ok {
		slipBps := mc.listing.SlippageBps.Int64()
		if bar.Flags&(timeline.FactFlagBarSessionNXTPre|timeline.FactFlagBarSessionNXTAfter) != 0 {
			slipBps += mc.listing.NXTSlippageExtraBps.Int64()
		}
		px, _ := bar.Close.ApplySlippage(fixed.MustBps(min(fixed.BpsDenom-1, slipBps*int64(max(1, mc.st.cfg.CostStressMultiplier)))), true)
		mc.wo = wo
		return vm.emitFill(mc, px, qty, false)
	}
	return nil
}

func (vm *VenueMechanics) HandleCorpActionLocksAndMarks(st *RuntimeState, availUs int64, group []timeline.Fact) ([]StepOutput, error) {
	var outs []StepOutput
	for _, f := range group {
		if f.Kind != timeline.FactCorpAction {
			continue
		}
		p, ok := f.CorpActionData()
		id, okID := st.cfg.Interner.InstrumentByKey(f.InstrumentKey)
		if !ok || !okID {
			continue
		}
		if (p.Kind >= timeline.CorpActionStockDividend && p.Kind <= timeline.CorpActionCapitalReduction) || p.Kind == timeline.CorpActionDelist {
			if err := vm.cancelCAOrders(st, availUs, id, &outs); err != nil {
				return outs, err
			}
		}
		rescaleCAMarks(st, id, p)
	}
	return outs, nil
}

func (vm *VenueMechanics) cancelCAOrders(st *RuntimeState, availUs int64, id spec.InstrumentID, outs *[]StepOutput) error {
	for _, wo := range st.WorkingOrders() {
		if wo.InstrumentID == id {
			if err := vm.cancelImmediate(cancelReq{st: st, availUs: availUs, cid: wo.ClientOrderID, reason: CancelReasonCorpAction, outs: outs}); err != nil {
				return err
			}
		}
	}
	return nil
}

func rescaleCAMarks(st *RuntimeState, id spec.InstrumentID, p timeline.CorpActionPayload) {
	mq, ok := st.lastMarks[id]
	if !ok {
		return
	}
	if (p.Kind >= timeline.CorpActionStockDividend && p.Kind <= timeline.CorpActionReverseSplit || p.Kind == timeline.CorpActionCapitalReduction) && p.Num > 0 && p.Den > 0 {
		scaled := scaleQuoteRatio(mq, p.Den, p.Num)
		st.setMark(id, 0, scaled)
		return
	}
	if p.Kind == timeline.CorpActionSpinoff && p.Num > 0 && p.Den > p.Num {
		seedSpinoffChildMark(st, mq, p)
		scaled := scaleQuoteRatio(mq, p.Den-p.Num, p.Den)
		st.setMark(id, 0, scaled)
	}
}

func seedSpinoffChildMark(st *RuntimeState, mq MarkSnapshot, p timeline.CorpActionPayload) {
	childID, err := spec.ParseInstrumentID(p.EntitlementInstrumentID)
	if err != nil {
		return
	}
	if _, hasChild := st.lastMarks[childID]; !hasChild {
		scaled := scaleQuoteRatio(mq, p.Num, p.Den)
		st.setMark(childID, 0, scaled)
	}
}

func scaleQuoteRatio(mq MarkSnapshot, mul, div int64) MarkSnapshot {
	num, den := fixed.Int128FromRaw(mul), fixed.Int128FromRaw(div)
	mq.Price, _ = mq.Price.MulDivFloor(num, den)
	mq.BidPrice, _ = mq.BidPrice.MulDivFloor(num, den)
	mq.AskPrice, _ = mq.AskPrice.MulDivFloor(num, den)
	return mq
}

func barFillPrice(wo WorkingOrderView, bar timeline.BarPayload, listing spec.ListingSpec, stress int) (fixed.Int128, bool, CancelReason) {
	if wo.OrderType == spec.OrderLimit || wo.OrderType == spec.OrderStopLimit {
		return limitBarFillPrice(wo, bar)
	}
	basePx := bar.Open
	if wo.TIF == spec.TIFMOC {
		basePx = bar.Close
	}
	slipBps := listing.SlippageBps.Int64()
	if bar.Flags&(timeline.FactFlagBarSessionNXTPre|timeline.FactFlagBarSessionNXTAfter) != 0 {
		slipBps += listing.NXTSlippageExtraBps.Int64()
	}
	px, _ := basePx.ApplySlippage(fixed.MustBps(min(fixed.BpsDenom-1, slipBps*int64(max(1, stress)))), wo.Side == spec.SideBuy)
	return px, false, ""
}

func limitBarFillPrice(wo WorkingOrderView, bar timeline.BarPayload) (fixed.Int128, bool, CancelReason) {
	isBuy := wo.Side == spec.SideBuy
	if wo.TIF == spec.TIFPostOnly && ((isBuy && bar.Open.Cmp(wo.LimitPrice) <= 0) || (!isBuy && bar.Open.Cmp(wo.LimitPrice) >= 0)) {
		return fixed.Int128{}, false, CancelReasonPostOnlyCross
	}
	if (isBuy && bar.Low.Cmp(wo.LimitPrice) > 0) || (!isBuy && bar.High.Cmp(wo.LimitPrice) < 0) {
		return fixed.Int128{}, false, ""
	}
	px := wo.LimitPrice
	isMaker := true
	if wo.TIF != spec.TIFPostOnly && ((isBuy && bar.Open.Cmp(px) <= 0) || (!isBuy && bar.Open.Cmp(px) >= 0)) {
		px = bar.Open
		isMaker = false
	}
	return px, isMaker, ""
}

func (vm *VenueMechanics) maybeExpireTIF(mc orderMatchCtx) error {
	expire := mc.wo.TIF == spec.TIFIOC || mc.wo.TIF == spec.TIFFOK || mc.wo.TIF == spec.TIFMOO || mc.wo.TIF == spec.TIFMOC
	if mc.wo.TIF == spec.TIFDay {
		cal := mc.st.calendarFor(mc.wo.Realm, mc.listing)
		expire = mc.availUs >= cal.SessionCloseMicros(cal.TradingDateAt(mc.availUs))
	}
	if !expire {
		return nil
	}
	return vm.cancelImmediate(cancelReq{st: mc.st, availUs: mc.availUs, cid: mc.wo.ClientOrderID, reason: CancelReasonExpired, outs: mc.outs})
}

func (acc *runAcc) updateVerifiedFromGroup(group []timeline.Fact) {
	for _, f := range group {
		acc.updateVerifiedFromFact(f)
	}
}

func (acc *runAcc) updateVerifiedFromFact(f timeline.Fact) {
	id, ok := acc.st.cfg.Interner.InstrumentByKey(f.InstrumentKey)
	if !ok {
		return
	}
	switch f.Kind {
	case timeline.FactBar:
		acc.verifiedBar[id] = f.Flags&timeline.FactFlagBarVerifiedRaw != 0
	case timeline.FactQuoteL1, timeline.FactBookL2Snapshot, timeline.FactBookL2Delta, timeline.FactTradeTick:
		acc.verifiedBar[id] = true
	}
}

func selectDirectionalMarkTs(mq MarkSnapshot, mkt spec.MarketType, posSign int) int64 {
	if mkt != spec.MarketPerp && posSign > 0 && mq.BidPrice.Sign() > 0 && mq.BidTsUtcUs != 0 {
		return mq.BidTsUtcUs
	}
	if mkt != spec.MarketPerp && posSign < 0 && mq.AskPrice.Sign() > 0 && mq.AskTsUtcUs != 0 {
		return mq.AskTsUtcUs
	}
	return mq.TsUtcUs
}
