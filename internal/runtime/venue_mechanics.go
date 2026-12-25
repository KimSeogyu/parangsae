package runtime

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type simOrderState struct {
	delayRemaining int
	stopTriggered  bool
	hasRested      bool
}

type VenueMechanics struct {
	matcher *BookMatcher
	pending map[string]*simOrderState
	seq     uint64
}

func NewVenueMechanics() *VenueMechanics {
	return &VenueMechanics{matcher: NewBookMatcher(), pending: make(map[string]*simOrderState)}
}

func (vm *VenueMechanics) nextTS(availUs int64) timeline.Timestamps {
	vm.seq++
	return timeline.Timestamps{SourceEvent: availUs, SourceAvailable: availUs, LocalReceived: availUs, IngestSeq: vm.seq}
}

func emitStepFact(st *RuntimeState, outs *[]StepOutput, f timeline.Fact) error {
	o, err := Step(st, f)
	if err != nil {
		return err
	}
	*outs = append(*outs, o)
	return nil
}

func (vm *VenueMechanics) AcceptIntents(st *RuntimeState, availUs int64, intents []BoundIntent) ([]StepOutput, error) {
	var outs []StepOutput
	for _, bi := range intents {
		if bi.Intent.Action == IntentCancel {
			if err := vm.cancelImmediate(cancelReq{st: st, availUs: availUs, cid: bi.ClientOrderID, reason: CancelReasonExpired, outs: &outs}); err != nil {
				return outs, err
			}
			continue
		}
		if err := vm.submitIntent(st, availUs, bi, &outs); err != nil {
			return outs, err
		}
	}
	return outs, nil
}

type cancelReq struct {
	st      *RuntimeState
	availUs int64
	cid     string
	reason  CancelReason
	outs    *[]StepOutput
}

func (vm *VenueMechanics) cancelImmediate(c cancelReq) error {
	wo, ok := c.st.Order(c.cid)
	if !ok {
		return nil
	}
	key, _ := c.st.cfg.Interner.KeyFor(wo.InstrumentID)
	stage := timeline.CancelStageDispatched
	if wo.State == spec.StateDispatching || wo.State == spec.StateSigned || wo.State == spec.StateSubmitted || wo.State == spec.StateUnknownSubmit {
		stage = timeline.CancelStageLatched
	}
	disp := timeline.NewControlFact(vm.nextTS(c.availUs), timeline.FactOrderDispatched, key, timeline.ControlMeta{
		OrderAction: timeline.OrderActionCancel, CancelStage: stage, RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: c.cid,
	})
	canc := timeline.NewControlFact(vm.nextTS(c.availUs), timeline.FactOrderCancel, key, timeline.ControlMeta{
		RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: c.cid, ReasonCode: string(c.reason),
	})
	if err := emitStepFact(c.st, c.outs, disp); err != nil {
		return err
	}
	delete(vm.pending, c.cid)
	return emitStepFact(c.st, c.outs, canc)
}

func (vm *VenueMechanics) submitIntent(st *RuntimeState, availUs int64, bi BoundIntent, outs *[]StepOutput) error {
	in := bi.Intent
	key, _ := st.cfg.Interner.KeyFor(in.InstrumentID)
	meta := timeline.ControlMeta{
		OrderAction: timeline.OrderActionSubmit, RealmKey: in.Realm.String(), SleeveID: in.SleeveID,
		IntentID: in.IntentID, ClientOrderID: bi.ClientOrderID, DecisionTimeUs: availUs, SubmittedAtUs: availUs,
		Side: encodeSide(in.Side), OrderType: encodeOrderType(in.OrderType), TIF: encodeTIF(in.TIF),
		Qty: in.Qty, LimitPrice: in.LimitPrice, StopPrice: in.StopPrice, ReduceOnly: in.ReduceOnly, LocateID: in.LocateID,
	}
	if err := emitStepFact(st, outs, timeline.NewControlFact(vm.nextTS(availUs), timeline.FactOrderDispatched, key, meta)); err != nil {
		return err
	}
	if v, err := st.cfg.Registry.Venue(in.Realm.VenueID); err == nil && v.ProtocolClass == spec.OnChainCLOBProtocol {
		if err := emitStepFact(st, outs, timeline.NewControlFact(vm.nextTS(availUs), timeline.FactOrderBroadcastAccepted, key, meta)); err != nil {
			return err
		}
	}
	if rej := vm.validateDispatch(st, availUs, key, in); rej != "" {
		meta.ReasonCode = rej
		return emitStepFact(st, outs, timeline.NewControlFact(vm.nextTS(availUs), timeline.FactOrderReject, key, meta))
	}
	vm.pending[bi.ClientOrderID] = &simOrderState{delayRemaining: max(0, st.cfg.FillDelayBars)}
	return emitStepFact(st, outs, timeline.NewControlFact(vm.nextTS(availUs), timeline.FactOrderAck, key, meta))
}

func (vm *VenueMechanics) validateDispatch(st *RuntimeState, availUs int64, key uint32, in Intent) string {
	listing, err := st.listingAt(in.InstrumentID, availUs)
	if err != nil {
		return "unknown_listing"
	}
	if in.Qty.Cmp(listing.LotStep) < 0 {
		return "below_lot_step"
	}
	if in.TIF == spec.TIFPostOnly && in.OrderType == spec.OrderLimit {
		if q, ok := vm.matcher.BestQuote(key); ok {
			if (in.Side == spec.SideBuy && q.AskPrice.Sign() > 0 && q.AskPrice.Cmp(in.LimitPrice) <= 0) ||
				(in.Side == spec.SideSell && q.BidPrice.Sign() > 0 && q.BidPrice.Cmp(in.LimitPrice) >= 0) {
				return string(CancelReasonPostOnlyCross)
			}
		}
	}
	return ""
}

type orderMatchCtx struct {
	st        *RuntimeState
	availUs   int64
	wo        WorkingOrderView
	ps        *simOrderState
	listing   spec.ListingSpec
	key       uint32
	bars      map[spec.InstrumentID]timeline.BarPayload
	quoteKeys map[uint32]bool
	outs      *[]StepOutput
}

func (vm *VenueMechanics) Step2aMatch(st *RuntimeState, availUs int64, group []timeline.Fact) ([]StepOutput, error) {
	bars, quoteKeys := collectGroupMarket(vm.matcher, st, availUs, group)
	var outs []StepOutput
	for _, wo := range st.WorkingOrders() {
		if wo.TIF == spec.TIFMOC {
			continue
		}
		if err := vm.step2aOrder(orderMatchCtx{st: st, availUs: availUs, wo: wo, bars: bars, quoteKeys: quoteKeys, outs: &outs}); err != nil {
			return outs, err
		}
	}
	return outs, nil
}

func (vm *VenueMechanics) step2aOrder(mc orderMatchCtx) error {
	ps := vm.pending[mc.wo.ClientOrderID]
	if ps == nil {
		ps = &simOrderState{}
		vm.pending[mc.wo.ClientOrderID] = ps
	}
	mc.ps = ps
	if ps.delayRemaining > 0 {
		ps.delayRemaining--
		if ps.delayRemaining > 0 {
			return nil
		}
	}
	return vm.matchSingleOrder(mc)
}

func (vm *VenueMechanics) matchSingleOrder(mc orderMatchCtx) error {
	key, _ := mc.st.cfg.Interner.KeyFor(mc.wo.InstrumentID)
	listing, err := mc.st.listingAt(mc.wo.InstrumentID, mc.availUs)
	if err != nil {
		return err
	}
	mc.key, mc.listing = key, listing
	if mc.quoteKeys[key] && vm.matcher.HasQuote(key) {
		if err := vm.matchByBook(mc); err != nil {
			return err
		}
	} else if bar, hasBar := mc.bars[mc.wo.InstrumentID]; hasBar {
		if err := vm.matchByBar(mc, bar); err != nil {
			return err
		}
	}
	if _, stillOpen := mc.st.Order(mc.wo.ClientOrderID); stillOpen {
		return vm.maybeExpireTIF(mc)
	}
	return nil
}

func (vm *VenueMechanics) matchByBook(mc orderMatchCtx) error {
	remQty, _ := mc.wo.Qty.Sub(mc.wo.FilledQty)
	inst, _ := mc.st.cfg.Registry.Instrument(mc.wo.InstrumentID, mc.listing.Board)
	isResting := isBookOrderResting(mc.wo, mc.ps)
	limitCash := mc.listing.MarginMode == spec.MarginCashOnly && mc.wo.Side == spec.SideBuy
	slicesFill, cancelReason := vm.matcher.Match(BookMatchReq{
		Key: mc.key, Side: mc.wo.Side, OrderType: mc.wo.OrderType, TIF: mc.wo.TIF, RemQty: remQty,
		LimitPrice: mc.wo.LimitPrice, LotStep: mc.listing.LotStep, Fractional: inst.AllowFractionalQty,
		IsResting: isResting, LimitCash: limitCash, CashBudget: mc.st.View().Cash(mc.wo.Realm, mc.listing.QuoteAsset),
		FeeBps: effectiveBookFeeBps(mc.listing, isResting && mc.wo.OrderType == spec.OrderLimit, mc.st.cfg.CostStressMultiplier),
	})
	mc.ps.hasRested = true
	if cancelReason != "" {
		return vm.cancelImmediate(cancelReq{st: mc.st, availUs: mc.availUs, cid: mc.wo.ClientOrderID, reason: cancelReason, outs: mc.outs})
	}
	var filled fixed.Int128
	for _, sl := range slicesFill {
		filled, _ = filled.Add(sl.Qty)
		if err := vm.emitFill(mc, sl.Price, sl.Qty, sl.IsMaker); err != nil {
			return err
		}
	}
	if limitCash && mc.wo.OrderType == spec.OrderMarket && filled.Sign() > 0 && filled.Cmp(remQty) < 0 {
		return vm.cancelImmediate(cancelReq{st: mc.st, availUs: mc.availUs, cid: mc.wo.ClientOrderID, reason: CancelReasonInsufficientCash, outs: mc.outs})
	}
	return nil
}

func (vm *VenueMechanics) matchByBar(mc orderMatchCtx, bar timeline.BarPayload) error {
	if bar.Flags&(timeline.FactFlagBarHalted|timeline.FactFlagBarVITriggered|timeline.FactFlagBarDelisted) != 0 || bar.Volume.Sign() <= 0 {
		return nil
	}
	if spec.CheckKRXBarHygiene(bar, mc.listing.Board, mc.wo.Side == spec.SideBuy) != spec.HygieneOK {
		return nil
	}
	if mc.wo.OrderType == spec.OrderStopLimit && !mc.ps.stopTriggered {
		if (mc.wo.Side == spec.SideBuy && bar.High.Cmp(mc.wo.StopPrice) >= 0) || (mc.wo.Side == spec.SideSell && bar.Low.Cmp(mc.wo.StopPrice) <= 0) {
			mc.ps.stopTriggered = true
		}
		return nil
	}
	fillPx, isMaker, cancelReason := barFillPrice(mc.wo, bar, mc.listing, mc.st.cfg.CostStressMultiplier)
	if cancelReason != "" {
		return vm.cancelImmediate(cancelReq{st: mc.st, availUs: mc.availUs, cid: mc.wo.ClientOrderID, reason: cancelReason, outs: mc.outs})
	}
	return vm.executeBarFill(mc, bar, fillPx, isMaker)
}

func (vm *VenueMechanics) executeBarFill(mc orderMatchCtx, bar timeline.BarPayload, fillPx fixed.Int128, isMaker bool) error {
	if fillPx.Sign() <= 0 {
		return nil
	}
	remQty, _ := mc.wo.Qty.Sub(mc.wo.FilledQty)
	execQty := capAndClampBarQty(mc, bar, remQty, fillPx)
	if execQty.Sign() <= 0 {
		if mc.wo.TIF == spec.TIFFOK {
			return vm.cancelImmediate(cancelReq{st: mc.st, availUs: mc.availUs, cid: mc.wo.ClientOrderID, reason: CancelReasonInsufficientCash, outs: mc.outs})
		}
		return nil
	}
	if err := vm.emitFill(mc, fillPx, execQty, isMaker); err != nil {
		return err
	}
	if execQty.Cmp(remQty) < 0 && mc.listing.MarginMode == spec.MarginCashOnly && mc.wo.Side == spec.SideBuy && mc.wo.OrderType == spec.OrderMarket {
		return vm.cancelImmediate(cancelReq{st: mc.st, availUs: mc.availUs, cid: mc.wo.ClientOrderID, reason: CancelReasonInsufficientCash, outs: mc.outs})
	}
	return nil
}

func capAndClampBarQty(mc orderMatchCtx, bar timeline.BarPayload, remQty, fillPx fixed.Int128) fixed.Int128 {
	execQty := remQty
	inst, _ := mc.st.cfg.Registry.Instrument(mc.wo.InstrumentID, mc.listing.Board)
	if (mc.st.cfg.LiquidityPolicy != spec.LiquidityETFLP || mc.listing.Board != spec.BoardETF) && mc.st.cfg.MaxParticipationBps.Int64() > 0 {
		capQty, _ := bar.Volume.ScaleBpsFloor(mc.st.cfg.MaxParticipationBps)
		execQty = min128(execQty, quantizeBookQty(capQty, mc.listing.LotStep, inst.AllowFractionalQty))
	}
	if mc.wo.TIF == spec.TIFFOK && execQty.Cmp(remQty) < 0 {
		return fixed.Int128{}
	}
	if mc.listing.MarginMode == spec.MarginCashOnly && mc.wo.Side == spec.SideBuy && execQty.Sign() > 0 {
		feeBps := fixed.MustBps(min(fixed.BpsDenom, mc.listing.TakerFeeBps.Int64()*int64(max(1, mc.st.cfg.CostStressMultiplier))))
		unitOut, _ := fillPx.FeeCeil(feeBps)
		if unitCost, _ := fillPx.Add(unitOut); unitCost.Sign() > 0 {
			maxAfford, _ := mc.st.View().Cash(mc.wo.Realm, mc.listing.QuoteAsset).MulDivFloor(fixed.ScaleInt128, unitCost)
			maxAfford = quantizeBookQty(maxAfford, mc.listing.LotStep, inst.AllowFractionalQty)
			if mc.wo.TIF == spec.TIFFOK && maxAfford.Cmp(remQty) < 0 {
				return fixed.Int128{}
			}
			execQty = min128(execQty, maxAfford)
		}
	}
	return execQty
}

func (vm *VenueMechanics) emitFill(mc orderMatchCtx, px, qty fixed.Int128, isMaker bool) error {
	notional, _ := qty.MulDivFloor(px, fixed.ScaleInt128)
	bps := mc.listing.TakerFeeBps.Int64()
	if isMaker {
		bps = mc.listing.MakerFeeBps.Int64()
	}
	fee, _ := notional.FeeCeil(fixed.MustBps(min(fixed.BpsDenom, bps*int64(max(1, mc.st.cfg.CostStressMultiplier)))))
	var tax fixed.Int128
	if mc.wo.Side == spec.SideSell && mc.wo.InstrumentID.MarketType != spec.MarketPerp {
		taxBps := mc.listing.SellTaxBps
		if mc.listing.SellTaxSchedule == "krx_equity_statutory" {
			taxBps = spec.KRXSellTaxBps(mc.listing.Board, mc.st.tradingDate(mc.wo.InstrumentID, mc.availUs))
		}
		tax, _ = notional.FeeCeil(taxBps)
	}
	feeAsset := resolveFillFeeAsset(mc.st, mc.wo, mc.listing)
	key, _ := mc.st.cfg.Interner.KeyFor(mc.wo.InstrumentID)
	vm.seq++
	return emitStepFact(mc.st, mc.outs, timeline.NewControlFact(vm.nextTS(mc.availUs), timeline.FactOrderFill, key, timeline.ControlMeta{
		RealmKey: mc.wo.Realm.String(), SleeveID: mc.wo.SleeveID, ClientOrderID: mc.wo.ClientOrderID,
		VenueFillID: fmt.Sprintf("sim-%d", vm.seq), FeeAsset: string(feeAsset), Qty: qty, Price: px, Fee: fee, Tax: tax,
	}))
}
