package execution

import (
	"context"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type deleverageLegOrder struct {
	leg  HedgeGroupLegConfig
	side spec.Side
	qty  fixed.Int128
}

func (h *groupHost) executeDeleverageStep(ctx context.Context, eligible []string, slip fixed.Bps, nowUs int64) (string, bool, error) {
	deficitNotional := h.computeDeleverageTargetNotional(nowUs)
	if deficitNotional.Sign() <= 0 {
		return "", false, nil
	}
	byU, _ := groupUnderlyings(h.doc, h.reg)
	weights, totalW := h.underlyingNotionalWeights(eligible, byU, nowUs)
	if totalW.Sign() <= 0 {
		return "", false, nil
	}
	for _, u := range eligible {
		shareN, err := deficitNotional.MulDivCeil(weights[u], totalW)
		if err != nil || shareN.Sign() <= 0 {
			continue
		}
		orders := h.buildPairedDeleverageOrders(byU[u], shareN, nowUs)
		if len(orders) == 0 {
			continue
		}
		asym, unk, err := h.dispatchDeleveragePair(ctx, orders, slip, nowUs)
		if err != nil || unk || asym {
			if asym {
				return u, unk, err
			}
			return "", unk, err
		}
	}
	return "", false, nil
}

func (h *groupHost) computeDeleverageTargetNotional(nowUs int64) fixed.Int128 {
	var maxTarget fixed.Int128
	for _, leg := range h.doc.Legs {
		if leg.MinFreeMargin.Amount.Sign() <= 0 {
			continue
		}
		target120, _ := leg.MinFreeMargin.Amount.MulDivCeil(fixed.Int128FromRaw(12), fixed.Int128FromRaw(10))
		fm, ok := h.legFreeMarginInAsset(leg, leg.MinFreeMargin.Asset, nowUs)
		if !ok || fm.Cmp(target120) >= 0 {
			continue
		}
		deficit, _ := target120.Sub(fm)
		relBps := h.legReleaseRateBps(leg, nowUs)
		need, err := deficit.MulDivCeil(fixed.Int128FromRaw(fixed.BpsDenom), fixed.Int128FromRaw(relBps))
		if err != nil {
			continue
		}
		fx := NewFXLookup(h.state.LastFX(), nowUs)
		if conv, err := ConvertViaFX(need, leg.MinFreeMargin.Asset, h.doc.ReportingCurrency, fx); err == nil {
			need = conv
		}
		if need.Cmp(maxTarget) > 0 {
			maxTarget = need
		}
	}
	return maxTarget
}

func (h *groupHost) legReleaseRateBps(leg HedgeGroupLegConfig, nowUs int64) int64 {
	l, err := h.reg.ListingAt(leg.InstrumentID, leg.Board, nowUs)
	if err != nil {
		return 1
	}
	var imrBps int64 = 1000
	if len(l.MarginTiers) > 0 {
		imrBps = l.MarginTiers[0].IMRBps.Int64()
	} else if l.MarginMode == spec.MarginCashOnly {
		imrBps = fixed.BpsDenom
	}
	rel := imrBps - l.TakerFeeBps.Int64() - h.doc.MaxSlippageBps.Int64()
	if rel < 1 {
		return 1
	}
	return rel
}

func (h *groupHost) underlyingNotionalWeights(eligible []string, byU map[string][]HedgeGroupLegConfig, nowUs int64) (map[string]fixed.Int128, fixed.Int128) {
	w := make(map[string]fixed.Int128, len(eligible))
	var total fixed.Int128
	fx := NewFXLookup(h.state.LastFX(), nowUs)
	for _, u := range eligible {
		uMax := h.maxUnderlyingReportingNotional(byU[u], fx, nowUs)
		if uMax.Sign() > 0 {
			w[u] = uMax
			total, _ = total.Add(uMax)
		}
	}
	return w, total
}

func (h *groupHost) maxUnderlyingReportingNotional(legs []HedgeGroupLegConfig, fx ledgerFXLookupAlias, nowUs int64) fixed.Int128 {
	markPx, quote := h.selectHealthyUnderlyingMark(legs, nowUs)
	if markPx.Sign() <= 0 {
		return fixed.Int128{}
	}
	var uMax fixed.Int128
	for _, leg := range legs {
		absQ, _ := h.legNetQty(leg).Abs()
		if absQ.Sign() <= 0 {
			continue
		}
		n, _ := absQ.MulDivCeil(markPx, fixed.ScaleInt128)
		if conv, err := ConvertViaFX(n, quote, h.doc.ReportingCurrency, fx); err == nil {
			n = conv
		}
		if n.Cmp(uMax) > 0 {
			uMax = n
		}
	}
	return uMax
}

func (h *groupHost) buildPairedDeleverageOrders(legs []HedgeGroupLegConfig, targetNotional fixed.Int128, nowUs int64) []deleverageLegOrder {
	markPx, quote := h.selectHealthyUnderlyingMark(legs, nowUs)
	if markPx.Sign() <= 0 {
		return nil
	}
	fx := NewFXLookup(h.state.LastFX(), nowUs)
	needQuote, err := ConvertViaFX(targetNotional, h.doc.ReportingCurrency, quote, fx)
	if err != nil {
		needQuote = targetNotional
	}
	targetBase, err := needQuote.MulDivCeil(fixed.ScaleInt128, markPx)
	if err != nil || targetBase.Sign() <= 0 {
		return nil
	}
	coarserStep := h.coarserHedgeStep(legs, nowUs)
	baseStep := quantizeToLotStep(targetBase, coarserStep)
	if baseStep.IsZero() && coarserStep.Sign() > 0 {
		baseStep = coarserStep
	}
	var out []deleverageLegOrder
	for _, leg := range legs {
		if ord, ok := h.singleDeleverageOrder(leg, baseStep, nowUs); ok {
			out = append(out, ord)
		}
	}
	return out
}

func (h *groupHost) singleDeleverageOrder(leg HedgeGroupLegConfig, baseStep fixed.Int128, nowUs int64) (deleverageLegOrder, bool) {
	pos := h.legNetQty(leg)
	if pos.IsZero() {
		return deleverageLegOrder{}, false
	}
	absPos, _ := pos.Abs()
	q, _ := baseStep.MulDivFloor(fixed.ScaleInt128, leg.HedgeRatio)
	if l, err := h.reg.ListingAt(leg.InstrumentID, leg.Board, nowUs); err == nil {
		q = quantizeToLotStep(q, l.LotStep)
	}
	if q.Cmp(absPos) > 0 {
		q = absPos
	}
	if q.Sign() <= 0 {
		return deleverageLegOrder{}, false
	}
	side := spec.SideSell
	if pos.Sign() < 0 {
		side = spec.SideBuy
	}
	return deleverageLegOrder{leg: leg, side: side, qty: q}, true
}

func (h *groupHost) coarserHedgeStep(legs []HedgeGroupLegConfig, nowUs int64) fixed.Int128 {
	var best fixed.Int128
	for _, leg := range legs {
		l, err := h.reg.ListingAt(leg.InstrumentID, leg.Board, nowUs)
		if err != nil || l.LotStep.Sign() <= 0 {
			continue
		}
		scaled, _ := l.LotStep.MulDivCeil(leg.HedgeRatio, fixed.ScaleInt128)
		if scaled.Cmp(best) > 0 {
			best = scaled
		}
	}
	return best
}

func (h *groupHost) dispatchDeleveragePair(ctx context.Context, orders []deleverageLegOrder, slip fixed.Bps, nowUs int64) (bool, bool, error) {
	cids := make([]string, 0, len(orders))
	for _, ord := range orders {
		cid, unk, err := h.submitAndReconcileReduceOnly(ctx, reduceOnlyReq{
			leg: ord.leg, side: ord.side, qty: ord.qty, slip: slip, nowUs: nowUs,
		})
		if err != nil || unk {
			return false, true, err
		}
		cids = append(cids, cid)
	}
	asym := h.hasAsymmetricPairFill(orders, cids)
	return asym, false, nil
}

func (h *groupHost) hasAsymmetricPairFill(orders []deleverageLegOrder, cids []string) bool {
	filledCount := 0
	var minFilled, maxFilled fixed.Int128
	hasFilled := false
	for i, cid := range cids {
		wo, ok := h.state.OrderIncludingTerminal(cid)
		if !ok || wo.FilledQty.Sign() <= 0 {
			continue
		}
		filledCount++
		scaled, err := wo.FilledQty.MulDivFloor(orders[i].leg.HedgeRatio, fixed.ScaleInt128)
		if err != nil {
			scaled = wo.FilledQty
		}
		if !hasFilled || scaled.Cmp(minFilled) < 0 {
			minFilled = scaled
		}
		if !hasFilled || scaled.Cmp(maxFilled) > 0 {
			maxFilled = scaled
		}
		hasFilled = true
	}
	return len(orders) >= 2 && filledCount > 0 && (filledCount < len(orders) || maxFilled.Cmp(minFilled) > 0)
}

type reduceOnlyReq struct {
	leg   HedgeGroupLegConfig
	side  spec.Side
	qty   fixed.Int128
	slip  fixed.Bps
	nowUs int64
}

func (h *groupHost) submitAndReconcileReduceOnly(ctx context.Context, r reduceOnlyReq) (string, bool, error) {
	ports, ok := h.ports[r.leg.Realm]
	if !ok || ports.Exec == nil {
		return "", true, UsageError(fmt.Sprintf("missing execution port for %s", r.leg.Realm))
	}
	markPx := h.state.LastMarks()[r.leg.InstrumentID].Price
	px := resolveFlattenLimitPx(flattenPxReq{
		reg: h.reg, id: r.leg.InstrumentID, side: r.side, mark: markPx, slippage: r.slip, nowUs: r.nowUs,
	})
	cid := runtime.DeriveExternalClientOrderID(r.leg.Realm, r.leg.SleeveID, h.state.ExternalOrderSeq()+1)
	key := h.interner.Intern(r.leg.InstrumentID, r.leg.Board)
	if ports.Signed != nil && IsOnChainCLOBVenue(h.reg, r.leg.Realm.VenueID) && h.onchain[r.leg.Realm.VenueID] != nil {
		return h.submitOnChainReduceOnly(ctx, r, ports.Signed, onchainROArgs{cid: cid, key: key, px: px, markPx: markPx})
	}
	h.nonces[r.leg.Realm.VenueID]++
	nonce := h.nonces[r.leg.Realm.VenueID]
	ts := timeline.Timestamps{SourceEvent: r.nowUs, SourceAvailable: r.nowUs, LocalReceived: r.nowUs}
	pre := timeline.NewControlFact(ts, timeline.FactExternalOrderSubmitted, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: r.leg.Realm.String(), SleeveID: r.leg.SleeveID, ClientOrderID: cid,
		Side: encodeSideUint8(r.side), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFIOC),
		ReduceOnly: true, Qty: r.qty, LimitPrice: px, SubmittedAtUs: r.nowUs, Nonce: nonce,
	})
	if err := h.commitAndStepControlFact(pre, WALKindPreSubmit, spec.StateDispatching); err != nil {
		return cid, true, err
	}
	resp, err := ports.Exec.SubmitOrder(ctx, SubmitOrderReq{
		Realm: r.leg.Realm, InstrumentID: r.leg.InstrumentID, ClientOrderID: cid,
		Side: r.side, OrderType: spec.OrderLimit, TIF: spec.TIFIOC, Qty: r.qty,
		LimitPrice: px, MarkPrice: markPx, MaxSlippageBps: r.slip, ReduceOnly: true, Nonce: nonce,
	})
	if err != nil {
		unk, rerr := h.recordDeleverageSubmitError(submitErrArgs{leg: r.leg, key: key, cid: cid, err: err, nowUs: r.nowUs})
		return cid, unk, rerr
	}
	unk, rerr := h.reconcileReduceOnlyResp(ctx, roRespArgs{leg: r.leg, key: key, cid: cid, resp: resp, nowUs: r.nowUs})
	return cid, unk, rerr
}
