package execution

import (
	"context"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (h *groupHost) preCancelBarrier(ctx context.Context, legs []HedgeGroupLegConfig, nowUs int64) (bool, error) {
	byLeg := make(map[spec.Realm]map[spec.InstrumentID]bool)
	for _, leg := range legs {
		if byLeg[leg.Realm] == nil {
			byLeg[leg.Realm] = make(map[spec.InstrumentID]bool)
		}
		byLeg[leg.Realm][leg.InstrumentID] = true
	}
	for _, wo := range h.state.WorkingOrders() {
		if isTerminalState(wo.State) || !byLeg[wo.Realm][wo.InstrumentID] {
			continue
		}
		if err := h.cancelAndConfirmBarrierOrder(ctx, wo, nowUs); err != nil {
			return false, err
		}
		cur, ok := h.state.OrderIncludingTerminal(wo.ClientOrderID)
		if ok && !isTerminalState(cur.State) {
			if err := h.escalateGroup(ctx, "pre_cancel_barrier_unknown", wo.Realm.String(), nowUs); err != nil {
				return false, err
			}
			return false, nil
		}
	}
	return true, nil
}

func (h *groupHost) cancelAndConfirmBarrierOrder(ctx context.Context, wo runtime.WorkingOrderView, nowUs int64) error {
	ports, ok := h.ports[wo.Realm]
	if !ok || ports.Exec == nil {
		return nil
	}
	if wo.State != spec.StateAcked && wo.State != spec.StatePartialFill {
		return h.reconcileNonAckedBarrierOrder(ctx, ports.Exec, wo, nowUs)
	}
	if ports.Signed != nil && IsOnChainCLOBVenue(h.reg, wo.Realm.VenueID) && h.onchain[wo.Realm.VenueID] != nil {
		return h.cancelAndConfirmOnChainBarrier(ctx, wo, nowUs)
	}
	key := h.interner.Intern(wo.InstrumentID, "")
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
		CancelStage: timeline.CancelStageDispatched, CancelSticky: true,
		RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
	})
	if err := h.commitAndStepControlFact(f, WALKindPreSubmit, spec.StateCancelPending); err != nil {
		return err
	}
	err := ports.Exec.CancelOrder(ctx, CancelOrderReq{
		Realm: wo.Realm, InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
	})
	rep, qerr := ports.Exec.QueryOrder(ctx, QueryOrderReq{
		InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID, SubmittedAtUs: wo.SubmittedAtUs,
	})
	if qerr == nil {
		return h.newStep2CtxForRealm(wo.Realm).applyOrderStatusReport(ctx, wo, rep)
	}
	if err != nil {
		uf := timeline.NewControlFact(ts, timeline.FactOrderUnknown, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
			RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
		})
		return h.commitAndStepControlFact(uf, WALKindEvent, spec.StateUnknownCancel)
	}
	cf := timeline.NewControlFact(ts, timeline.FactOrderCancel, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: wo.Realm.String(),
		SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
	})
	return h.commitAndStepControlFact(cf, WALKindEvent, spec.StateCanceled)
}

type neutralizeReq struct {
	u      string
	legs   []HedgeGroupLegConfig
	nowUs  int64
	reason string
}

func (h *groupHost) enterNeutralizingUnderlying(ctx context.Context, r neutralizeReq) error {
	h.coord.ImbalancesByUnderlying[r.u] = UnderlyingImbalanceState{
		State: CoordNeutralizing, Reason: r.reason,
	}
	if h.coord.State == CoordIdle || h.coord.State == CoordGuardedWait {
		h.coord.State = CoordNeutralizing
		h.coord.Reason = r.reason
	}
	okBarrier, err := h.preCancelBarrier(ctx, r.legs, r.nowUs)
	if err != nil || !okBarrier {
		return err
	}
	m := h.computeUnderlyingMetrics(r.u, r.legs, r.nowUs)
	h.coord.ConfirmedDeltaByUnderlying[r.u] = m.NetDelta
	if !h.isUnderlyingImbalanced(m) || m.EffectiveNotional.Cmp(m.MinTradeableDustNotional) < 0 {
		return h.settleNeutralizingDust(ctx, r.u, m, r.nowUs)
	}
	return h.runNeutralizingSteps(ctx, r.u, m, r.nowUs)
}

func (h *groupHost) settleNeutralizingDust(ctx context.Context, u string, m underlyingMetrics, nowUs int64) error {
	if m.EffectiveNotional.Cmp(h.doc.MaxUnhedgedNotional.Amount) > 0 {
		return h.escalateGroup(ctx, "unhedged_dust_exceeds_max_notional", "", nowUs)
	}
	delete(h.coord.ImbalancesByUnderlying, u)
	h.coord.EntryHalted = true
	h.coord.EntryHaltReason = "neutralize_dust_settled"
	if h.coord.State == CoordNeutralizing {
		h.coord.State = CoordIdle
		h.coord.Reason = "neutralize_dust_settled"
	}
	sendAlert(ctx, h.cfg.AlertSink, AlertEvent{
		Severity: "WARN", Code: "coord_dust_settled", Message: fmt.Sprintf("underlying %s settled as non-tradeable dust", u),
		Realm: h.primary, HedgeGroupID: h.doc.HedgeGroupID, AvailUs: nowUs,
		Correlation: spec.CorrelationEnvelope{Realm: h.primary},
	})
	return nil
}

func (h *groupHost) runNeutralizingSteps(ctx context.Context, u string, m underlyingMetrics, nowUs int64) error {
	imb := h.coord.ImbalancesByUnderlying[u]
	for step := imb.RelaxStep; step < h.doc.PriceRelaxSteps; step++ {
		imb.RelaxStep = step
		imb.NetDelta = m.NetDelta
		h.coord.ImbalancesByUnderlying[u] = imb
		pick, ok := h.selectNeutralizingOrder(m, nowUs)
		if !ok {
			return h.settleNeutralizingDust(ctx, u, m, nowUs)
		}
		slip := stepSlippageBps(h.doc.MaxSlippageBps, h.doc.PriceRelaxSteps, step)
		if _, unknownErr, err := h.submitAndReconcileReduceOnly(ctx, reduceOnlyReq{
			leg: pick.leg, side: pick.side, qty: pick.qty, slip: slip, nowUs: nowUs,
		}); err != nil || unknownErr {
			return h.escalateGroup(ctx, "neutralize_submit_unknown_or_error", pick.leg.Realm.String(), nowUs)
		}
		m = h.computeUnderlyingMetrics(u, m.Legs, nowUs)
		h.coord.ConfirmedDeltaByUnderlying[u] = m.NetDelta
		if !h.isUnderlyingImbalanced(m) {
			h.markNeutralizedIdle(u)
			return nil
		}
		if m.EffectiveNotional.Cmp(m.MinTradeableDustNotional) < 0 {
			return h.settleNeutralizingDust(ctx, u, m, nowUs)
		}
	}
	return h.escalateGroup(ctx, fmt.Sprintf("neutralize_relax_exhausted:%s", u), "", nowUs)
}

type neutralizePick struct {
	leg  HedgeGroupLegConfig
	side spec.Side
	qty  fixed.Int128
}

func (h *groupHost) selectNeutralizingOrder(m underlyingMetrics, nowUs int64) (neutralizePick, bool) {
	if m.NetDelta.IsZero() {
		return neutralizePick{}, false
	}
	wantSign := m.NetDelta.Sign()
	var bestLeg HedgeGroupLegConfig
	var bestQty fixed.Int128
	for _, leg := range m.Legs {
		q := h.candidateNeutralizeQty(leg, m.EffectiveDelta, wantSign, nowUs)
		if q.Cmp(bestQty) > 0 {
			bestQty = q
			bestLeg = leg
		}
	}
	if bestQty.Sign() <= 0 {
		return neutralizePick{}, false
	}
	side := spec.SideSell
	if wantSign < 0 {
		side = spec.SideBuy
	}
	return neutralizePick{leg: bestLeg, side: side, qty: bestQty}, true
}

func (h *groupHost) candidateNeutralizeQty(leg HedgeGroupLegConfig, effDelta fixed.Int128, wantSign int, nowUs int64) fixed.Int128 {
	pos := h.legNetQty(leg)
	if pos.Sign() != wantSign {
		return fixed.Int128{}
	}
	needBase, err := effDelta.MulDivFloor(fixed.ScaleInt128, leg.HedgeRatio)
	if err != nil || needBase.Sign() <= 0 {
		return fixed.Int128{}
	}
	absPos, _ := pos.Abs()
	if needBase.Cmp(absPos) > 0 {
		needBase = absPos
	}
	l, err := h.reg.ListingAt(leg.InstrumentID, leg.Board, nowUs)
	if err != nil {
		return fixed.Int128{}
	}
	return quantizeToLotStep(needBase, l.LotStep)
}

func (h *groupHost) handleLowMarginDeleverage(ctx context.Context, nowUs int64) error {
	if h.coord.State == CoordGuardedWait && h.coord.FailingRealm != "" {
		failing, err := spec.ParseRealm(h.coord.FailingRealm)
		if err != nil || !h.verifyFailingRealmReachableForDeleverage(ctx, failing, nowUs) {
			return h.escalateGroup(ctx, "guarded_wait_deleverage_rest_unreachable", h.coord.FailingRealm, nowUs)
		}
	}
	h.coord.State = CoordDeleveraging
	h.coord.Reason = "min_free_margin_breach"
	okBarrier, err := h.preCancelBarrier(ctx, h.doc.Legs, nowUs)
	if err != nil || !okBarrier {
		return err
	}
	return h.runDeleverageLoop(ctx, nowUs)
}

func (h *groupHost) runDeleverageLoop(ctx context.Context, nowUs int64) error {
	for step := h.coord.DeleverageRelaxStep; step < h.doc.PriceRelaxSteps; step++ {
		h.coord.DeleverageRelaxStep = step
		done, err := h.stepDeleverageOnce(ctx, step, nowUs)
		if err != nil || done {
			return err
		}
	}
	if h.allConstrainedLegsRecovered(nowUs) && !h.anyUnderlyingImbalanced(nowUs) {
		h.coord.State = CoordIdle
		h.coord.FailingRealm = ""
		h.coord.GraceDeadlineUtcUs = 0
		h.coord.DeleverageRelaxStep = 0
		h.coord.Reason = "deleverage_recovered"
		return nil
	}
	return h.escalateGroup(ctx, "deleverage_relax_exhausted", "", nowUs)
}

func (h *groupHost) stepDeleverageOnce(ctx context.Context, step int, nowUs int64) (bool, error) {
	if h.allConstrainedLegsRecovered(nowUs) && !h.anyUnderlyingImbalanced(nowUs) {
		h.coord.State = CoordIdle
		h.coord.FailingRealm = ""
		h.coord.GraceDeadlineUtcUs = 0
		h.coord.DeleverageRelaxStep = 0
		h.coord.Reason = "deleverage_recovered"
		return true, nil
	}
	eligible, excluded := h.eligibleDeleverageUnderlyings(nowUs)
	if len(eligible) == 0 {
		if excluded > 0 {
			return true, h.escalateGroup(ctx, "all_held_underlyings_excluded_from_deleverage", "", nowUs)
		}
		return true, h.finishFullDeleverage(ctx, nowUs)
	}
	slip := stepSlippageBps(h.doc.MaxSlippageBps, h.doc.PriceRelaxSteps, step)
	asym, unk, err := h.executeDeleverageStep(ctx, eligible, slip, nowUs)
	if err != nil || unk {
		return true, h.escalateGroup(ctx, "deleverage_unknown_or_error", "", nowUs)
	}
	if asym != "" {
		byU, _ := groupUnderlyings(h.doc, h.reg)
		return true, h.enterNeutralizingUnderlying(ctx, neutralizeReq{
			u: asym, legs: byU[asym], nowUs: nowUs, reason: "deleverage_asymmetric_fill",
		})
	}
	return false, nil
}

func (h *groupHost) finishFullDeleverage(ctx context.Context, nowUs int64) error {
	if h.anyUnderlyingImbalanced(nowUs) {
		return h.escalateGroup(ctx, "full_deleverage_residual_imbalance", "", nowUs)
	}
	h.coord.State = CoordIdle
	h.coord.DeleverageRelaxStep = 0
	h.coord.EntryHalted = true
	h.coord.EntryHaltReason = "insufficient_margin_after_full_deleverage"
	h.coord.Reason = "insufficient_margin_after_full_deleverage"
	sendAlert(ctx, h.cfg.AlertSink, AlertEvent{
		Severity: "WARN", Code: "insufficient_margin_after_full_deleverage",
		Message: "all positions closed yet FreeMargin remains below 1.2x min_free_margin",
		Realm:   h.primary, HedgeGroupID: h.doc.HedgeGroupID, AvailUs: nowUs,
		Correlation: spec.CorrelationEnvelope{Realm: h.primary},
	})
	return nil
}
