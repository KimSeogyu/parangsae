package runtime

import (
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type realmInstSide struct {
	realm spec.Realm
	id    spec.InstrumentID
	side  spec.Side
}

type realmAssetKey struct {
	realm spec.Realm
	asset spec.AssetID
}

type decisionBatch struct {
	canceledCIDs map[string]bool
	seenSides    map[realmInstSide]bool
	batchCash    map[realmAssetKey]fixed.Int128
	batchIM      map[spec.Realm]fixed.Int128
}

func newDecisionBatch() *decisionBatch {
	return &decisionBatch{
		canceledCIDs: make(map[string]bool),
		seenSides:    make(map[realmInstSide]bool),
		batchCash:    make(map[realmAssetKey]fixed.Int128),
		batchIM:      make(map[spec.Realm]fixed.Int128),
	}
}

func (a *stepAcc) bindDecisionIntents(raw []Intent) {
	batch := newDecisionBatch()
	for idx, in := range raw {
		if in.Realm.VenueID == "" {
			in.Realm = a.st.cfg.DefaultRealm
		}
		in.SleeveID = a.sleeveOrDefault(in.SleeveID)
		if in.Action == IntentCancel {
			if _, ok := a.st.Order(in.TargetClientOrderID); !ok || in.TargetClientOrderID == "" {
				a.emitReject("unknown_cancel_target", in, "")
				continue
			}
			batch.canceledCIDs[in.TargetClientOrderID] = true
			a.out.Intents = append(a.out.Intents, BoundIntent{ClientOrderID: in.TargetClientOrderID, Intent: in})
			continue
		}
		cid := DeriveIntentClientOrderID(in.Realm, in.SleeveID, a.st.decisionSeq, idx)
		if reason := a.validateSubmitIntent(batch, in); reason != "" {
			a.emitReject(reason, in, cid)
			continue
		}
		a.out.Intents = append(a.out.Intents, BoundIntent{ClientOrderID: cid, Intent: in})
	}
}

func (a *stepAcc) emitReject(reason string, in Intent, cid string) {
	a.out.Rejects = append(a.out.Rejects, RejectEvent{
		ReasonCode: reason,
		Correlation: spec.CorrelationEnvelope{
			Realm: in.Realm, SleeveID: in.SleeveID, InstrumentID: in.InstrumentID,
			DecisionTimeUs: a.availUs, IntentID: in.IntentID, ClientOrderID: cid,
		},
	})
}

func (a *stepAcc) validateSubmitIntent(batch *decisionBatch, in Intent) string {
	if a.st.IsHalted(in.Realm) && !in.ReduceOnly {
		return "realm_halted"
	}
	if in.Qty.Sign() <= 0 || in.InstrumentID.IsZero() {
		return "invalid_intent"
	}
	board, _ := a.st.cfg.Interner.BoardFor(in.InstrumentID)
	inst, iErr := a.st.cfg.Registry.Instrument(in.InstrumentID, board)
	listing, lErr := a.st.listingAt(in.InstrumentID, a.availUs)
	venue, vErr := a.st.cfg.Registry.Venue(in.Realm.VenueID)
	if iErr != nil || lErr != nil || vErr != nil {
		return "unknown_listing"
	}
	if !slices.Contains(venue.AllowedTIFs, in.TIF) {
		return "unsupported_tif"
	}
	if in.Qty.Cmp(listing.LotStep) < 0 {
		return "below_lot_step"
	}
	if hasActiveSameSideOrder(a.st, batch, in) {
		return "duplicate_order_same_side"
	}
	if reason := checkKRXLimitTick(a.st, in, listing, a.availUs); reason != "" {
		return reason
	}
	return a.checkPreTradeAndCash(batch, in, preTradeEnv{inst: inst, listing: listing, venue: venue})
}

func hasActiveSameSideOrder(st *RuntimeState, batch *decisionBatch, in Intent) bool {
	if batch.seenSides[realmInstSide{realm: in.Realm, id: in.InstrumentID, side: in.Side}] {
		return true
	}
	for _, wo := range st.workingOrders {
		if wo.Realm == in.Realm && wo.InstrumentID == in.InstrumentID && wo.Side == in.Side && !batch.canceledCIDs[wo.ClientOrderID] {
			return true
		}
	}
	return false
}

type preTradeEnv struct {
	inst    spec.InstrumentSpec
	listing spec.ListingSpec
	venue   spec.VenueSpec
}

func checkKRXLimitTick(st *RuntimeState, in Intent, listing spec.ListingSpec, availUs int64) string {
	if in.Realm.VenueID != spec.VenueIDKRX || (in.OrderType != spec.OrderLimit && in.OrderType != spec.OrderStopLimit) {
		return ""
	}
	dt := st.tradingDate(in.InstrumentID, availUs)
	if in.LimitPrice.Sign() > 0 && !spec.IsOnKRXTickGrid(in.LimitPrice, listing.Board, dt) {
		return "off_tick_grid"
	}
	if in.OrderType == spec.OrderStopLimit && in.StopPrice.Sign() > 0 && !spec.IsOnKRXTickGrid(in.StopPrice, listing.Board, dt) {
		return "off_tick_grid"
	}
	return ""
}

func (a *stepAcc) checkPreTradeAndCash(batch *decisionBatch, in Intent, env preTradeEnv) string {
	pos := a.st.View().Position(in.Realm, in.InstrumentID)
	if in.InstrumentID.MarketType != spec.MarketPerp && in.Side == spec.SideSell {
		if reason := a.checkNonPerpSellQty(in, pos.NetQty, env.listing); reason != "" {
			return reason
		}
	}
	mq, _ := a.st.markLookup(in.InstrumentID)
	eq, _ := a.st.View().Equity(in.Realm, env.venue.AccountBaseCurrency)
	ptCtx := spec.PreTradeContext{
		Realm: in.Realm, Instrument: env.inst, Venue: env.venue, Listing: env.listing, AvailUs: a.availUs,
		Side: in.Side, ReduceOnly: in.ReduceOnly, OrderQty: in.Qty, MarkPrice: mq.Price,
		IndexPrice: mq.IndexPrice, UnderlyingRefClose: mq.UnderlyingRefClose, AccountEquity: eq,
		CurrentPositionQty: pos.NetQty, OtherPositionsGrossNotional: otherGrossNotional(a.st, in.Realm, in.InstrumentID, env.venue.AccountBaseCurrency),
	}
	for _, rule := range a.st.preTradeRules {
		if err := rule.CheckEntry(ptCtx); err != nil {
			return "pre_trade_risk_reject"
		}
	}
	if rej := a.checkCashAndMarginReserves(batch, in, mq, env); rej != "" {
		return rej
	}
	batch.seenSides[realmInstSide{realm: in.Realm, id: in.InstrumentID, side: in.Side}] = true
	return ""
}

func (a *stepAcc) checkCashAndMarginReserves(batch *decisionBatch, in Intent, mq MarkSnapshot, env preTradeEnv) string {
	if in.ReduceOnly {
		return ""
	}
	px := intentRefPrice(in, mq)
	if px.Sign() <= 0 {
		return ""
	}
	if in.InstrumentID.MarketType != spec.MarketPerp && env.listing.MarginMode == spec.MarginCashOnly {
		if in.Side != spec.SideBuy {
			return ""
		}
		need, _ := in.Qty.MulDivCeil(px, fixed.ScaleInt128)
		cash := a.st.View().Cash(in.Realm, env.listing.QuoteAsset)
		res := a.st.calcOpenOrderReserves(in.Realm, env.listing.QuoteAsset)
		rk := realmAssetKey{realm: in.Realm, asset: env.listing.QuoteAsset}
		used, _ := res.fullCash.Add(batch.batchCash[rk])
		if avail, _ := cash.Sub(used); avail.Cmp(need) < 0 {
			return "insufficient_cash"
		}
		batch.batchCash[rk], _ = batch.batchCash[rk].Add(need)
		return ""
	}
	return a.checkMarginReserve(batch, in, px, env)
}

func (a *stepAcc) checkMarginReserve(batch *decisionBatch, in Intent, px fixed.Int128, env preTradeEnv) string {
	deltaIM := estimateIntentIM(a.st, in, px, env)
	if deltaIM.Sign() <= 0 {
		return ""
	}
	fm, err := a.st.View().FreeMargin(in.Realm, env.venue.AccountBaseCurrency)
	if err != nil {
		return "insufficient_margin"
	}
	if rem, _ := fm.Sub(batch.batchIM[in.Realm]); rem.Cmp(deltaIM) < 0 {
		return "insufficient_margin"
	}
	batch.batchIM[in.Realm], _ = batch.batchIM[in.Realm].Add(deltaIM)
	return ""
}

func (a *stepAcc) checkNonPerpSellQty(in Intent, netQty fixed.Int128, listing spec.ListingSpec) string {
	sellable := netQty
	if gl := a.st.accounts[in.Realm]; gl != nil && netQty.Sign() > 0 {
		if locked := lockedQtyForInstrument(gl, in.Realm, in.SleeveID, in.InstrumentID); locked.Sign() > 0 {
			sellable, _ = sellable.Sub(locked)
		}
	}
	if in.Qty.Cmp(sellable) <= 0 {
		return ""
	}
	if in.Qty.Cmp(netQty) <= 0 {
		return "shares_locked"
	}
	if !listing.AllowShort {
		return "short_not_allowed"
	}
	if !in.ReduceOnly && in.Realm.Env != spec.EnvBacktest && in.LocateID == "" {
		return "locate_required"
	}
	return ""
}

func lockedQtyForInstrument(gl *ledger.GLControl, r spec.Realm, sleeve string, id spec.InstrumentID) fixed.Int128 {
	snap, err := gl.Snapshot()
	if err != nil {
		return fixed.Int128{}
	}
	var sum fixed.Int128
	for k, v := range snap.LockedQty {
		if k.Realm == r && k.SleeveID == sleeve && k.InstrumentID == id {
			sum, _ = sum.Add(v)
		}
	}
	return sum
}

func intentRefPrice(in Intent, mq MarkSnapshot) fixed.Int128 {
	if in.LimitPrice.Sign() > 0 {
		return in.LimitPrice
	}
	return mq.Price
}

func estimateIntentIM(st *RuntimeState, in Intent, px fixed.Int128, env preTradeEnv) fixed.Int128 {
	effPx := bufferedIntentRefPrice(in, px, env.venue.MarketOrderReserveBufferBps)
	if in.InstrumentID.MarketType == spec.MarketPerp {
		imReq := perpInitialMarginReq(st, in, effPx, env)
		conv, _ := imReq.MulDivCeil(resolveReportingRate(st, env.listing.MarginAsset, env.venue.AccountBaseCurrency), fixed.ScaleInt128)
		return conv
	}
	if in.Side == spec.SideBuy {
		notional, _ := in.Qty.MulDivCeil(effPx, fixed.ScaleInt128)
		conv, _ := notional.MulDivCeil(resolveReportingRate(st, env.listing.QuoteAsset, env.venue.AccountBaseCurrency), fixed.ScaleInt128)
		hc, _ := conv.FeeCeil(env.listing.CollateralHaircutBps)
		return hc
	}
	if env.listing.AllowShort && env.listing.ShortInitialMarginBps.Int64() > 0 {
		pos := st.View().Position(in.Realm, in.InstrumentID)
		shortInc := in.Qty
		if pos.NetQty.Sign() > 0 {
			shortInc, _ = in.Qty.Sub(pos.NetQty)
		}
		if shortInc.Sign() > 0 {
			notional, _ := shortInc.MulDivCeil(effPx, fixed.ScaleInt128)
			conv, _ := notional.MulDivCeil(resolveReportingRate(st, env.listing.QuoteAsset, env.venue.AccountBaseCurrency), fixed.ScaleInt128)
			req, _ := conv.FeeCeil(env.listing.ShortInitialMarginBps)
			return req
		}
	}
	return fixed.Int128{}
}

func bufferedIntentRefPrice(in Intent, px fixed.Int128, buf fixed.Bps) fixed.Int128 {
	if in.OrderType != spec.OrderMarket || buf.Int64() <= 0 {
		return px
	}
	out, err := px.ApplySlippage(buf, true)
	if err != nil {
		return px
	}
	return out
}

func (a *stepAcc) precheckExecDedup(kind timeline.FactKind, wo *WorkingOrderView, meta timeline.ControlMeta) (bool, bool) {
	if kind == timeline.FactOrderFill {
		return a.precheckFillDedup(wo, meta)
	}
	if kind == timeline.FactOrderReject && meta.ReasonCode == "query_not_found" && wo.State == spec.StateUnknownSubmit {
		wo.NotFoundCount++
		if wo.NotFoundCount < 2 || !meta.WindowElapsed {
			a.st.workingOrders[meta.ClientOrderID] = *wo
			return true, false
		}
	}
	return false, false
}

func (a *stepAcc) precheckFillDedup(wo *WorkingOrderView, meta timeline.ControlMeta) (bool, bool) {
	if meta.VenueFillID != "" && a.st.HasAppliedFill(meta.ClientOrderID, meta.VenueFillID) {
		return true, false
	}
	if meta.VenueFillID != "" || meta.ControlSource == timeline.ControlSourceReconcile {
		return false, false
	}
	if meta.CumFilledQty.IsZero() && wo.ReconciledCumFilledQty.Sign() > 0 {
		return true, true
	}
	if (meta.CumFilledQty.Sign() > 0 && meta.CumFilledQty.Cmp(wo.ReconciledCumFilledQty) <= 0) || wo.State == spec.StateFilled {
		return true, false
	}
	return false, false
}
