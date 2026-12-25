package execution

import (
	"context"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	CoordIdle         = "CoordIdle"
	CoordGuardedWait  = "CoordGuardedWait"
	CoordDeleveraging = "CoordDeleveraging"
	CoordNeutralizing = "CoordNeutralizing"
	CoordEscalated    = "CoordEscalated"
)

func (h *groupHost) evaluateCoordinator(ctx context.Context, nowUs int64) error {
	defer func() { _ = h.persistCoordIfChanged(nowUs) }()
	for _, fn := range []func(context.Context, int64) error{
		h.checkGroupRolloverAndDailyLoss,
		h.evaluateLowMarginIfNeeded,
		h.processPendingLiquidations,
		h.evaluateUnderlyingImbalances,
		h.evaluateRealmFaultGrace,
	} {
		if h.coord.State == CoordEscalated {
			return nil
		}
		if err := fn(ctx, nowUs); err != nil {
			return err
		}
	}
	return nil
}

func (h *groupHost) evaluateLowMarginIfNeeded(ctx context.Context, nowUs int64) error {
	if !h.anyConstrainedLegLowMargin(nowUs) {
		return nil
	}
	return h.handleLowMarginDeleverage(ctx, nowUs)
}

func (h *groupHost) processPendingLiquidations(ctx context.Context, nowUs int64) error {
	if len(h.pendingLiqU) == 0 {
		return nil
	}
	byU, keys := groupUnderlyings(h.doc, h.reg)
	for _, u := range keys {
		reason, ok := h.pendingLiqU[u]
		if !ok {
			continue
		}
		delete(h.pendingLiqU, u)
		if err := h.enterNeutralizingUnderlying(ctx, neutralizeReq{u: u, legs: byU[u], nowUs: nowUs, reason: reason}); err != nil {
			return err
		}
	}
	return nil
}

func (h *groupHost) evaluateUnderlyingImbalances(ctx context.Context, nowUs int64) error {
	byU, keys := groupUnderlyings(h.doc, h.reg)
	for _, u := range keys {
		legs := byU[u]
		h.syncSpotDustAfterPositionChange(u, legs)
		m := h.computeUnderlyingMetrics(u, legs, nowUs)
		imb := h.coord.ImbalancesByUnderlying[u]
		if !h.isUnderlyingImbalanced(m) {
			h.clearRecoveredUnderlying(u, imb, nowUs)
			continue
		}
		if imb.State == CoordEscalated || imb.State == CoordNeutralizing {
			continue
		}
		if h.hasActiveCompensatingOrder(m) {
			if err := h.stepUnderlyingGuardedWait(ctx, guardedWaitStepReq{u: u, m: m, imb: imb, nowUs: nowUs}); err != nil {
				return err
			}
			continue
		}
		if err := h.enterNeutralizingUnderlying(ctx, neutralizeReq{u: u, legs: legs, nowUs: nowUs, reason: "imbalance_no_active_order"}); err != nil {
			return err
		}
	}
	return nil
}

func (h *groupHost) clearRecoveredUnderlying(u string, imb UnderlyingImbalanceState, nowUs int64) {
	if imb.State == "" || imb.State == CoordIdle {
		return
	}
	delete(h.coord.ImbalancesByUnderlying, u)
	delete(h.coord.ConfirmedDeltaByUnderlying, u)
	if h.coord.State == CoordGuardedWait && len(h.coord.ImbalancesByUnderlying) == 0 && h.coord.FailingRealm == "" {
		h.coord.State = CoordIdle
		h.coord.GraceDeadlineUtcUs = 0
		h.coord.Reason = "recovered_within_threshold"
		_ = nowUs
	}
}

type guardedWaitStepReq struct {
	u     string
	m     underlyingMetrics
	imb   UnderlyingImbalanceState
	nowUs int64
}

func (h *groupHost) stepUnderlyingGuardedWait(ctx context.Context, r guardedWaitStepReq) error {
	imb := r.imb
	if imb.State != CoordGuardedWait {
		deadline := r.nowUs + h.doc.ImbalanceGraceSec*1_000_000
		h.coord.ImbalancesByUnderlying[r.u] = UnderlyingImbalanceState{
			State: CoordGuardedWait, GraceDeadlineUtcUs: deadline, NetDelta: r.m.NetDelta, Reason: "pending_order_lag",
		}
		if h.doc.ImbalanceGraceSec > 0 {
			return nil
		}
		imb = h.coord.ImbalancesByUnderlying[r.u]
	}
	if r.nowUs < imb.GraceDeadlineUtcUs {
		return nil
	}
	return h.handleUnderlyingGraceExpiry(ctx, r.u, r.m.Legs, r.nowUs)
}

func (h *groupHost) hasActiveCompensatingOrder(m underlyingMetrics) bool {
	for _, wo := range h.state.WorkingOrders() {
		if h.isCompensatingOrderForUnderlying(wo, m) {
			return true
		}
	}
	return false
}

func (h *groupHost) evaluateRealmFaultGrace(ctx context.Context, nowUs int64) error {
	if h.coord.State == CoordEscalated {
		return nil
	}
	failing, hasUnknown, faultReason := h.detectFailingRealm()
	if h.coord.State == CoordGuardedWait && h.coord.FailingRealm != "" {
		if failing == (spec.Realm{}) {
			h.coord.State = CoordIdle
			h.coord.FailingRealm = ""
			h.coord.GraceDeadlineUtcUs = 0
			h.coord.Reason = "realm_recovered"
			return nil
		}
		if nowUs >= h.coord.GraceDeadlineUtcUs {
			return h.handleRealmGraceExpiry(ctx, nowUs)
		}
		return nil
	}
	if failing == (spec.Realm{}) {
		return nil
	}
	_ = hasUnknown
	h.coord.State = CoordGuardedWait
	h.coord.FailingRealm = failing.String()
	h.coord.GraceDeadlineUtcUs = nowUs + h.doc.GracePeriodSec*1_000_000
	h.coord.Reason = faultReason
	return nil
}

func (h *groupHost) detectFailingRealm() (spec.Realm, bool, string) {
	for _, wo := range h.state.WorkingOrders() {
		if wo.State == spec.StateUnknownSubmit || wo.State == spec.StateUnknownCancel {
			return wo.Realm, true, "unknown_order_state"
		}
	}
	for _, r := range h.realms {
		if h.state.IsHalted(r) {
			return r, false, fmt.Sprintf("realm_halted:%d", h.state.HaltReasons(r))
		}
	}
	return spec.Realm{}, false, ""
}

func (h *groupHost) anyConstrainedLegLowMargin(nowUs int64) bool {
	for _, leg := range h.doc.Legs {
		if leg.MinFreeMargin.Amount.Sign() <= 0 {
			continue
		}
		fm, ok := h.legFreeMarginInAsset(leg, leg.MinFreeMargin.Asset, nowUs)
		if !ok || fm.Cmp(leg.MinFreeMargin.Amount) < 0 {
			return true
		}
	}
	return false
}

func (h *groupHost) allConstrainedLegsRecovered(nowUs int64) bool {
	for _, leg := range h.doc.Legs {
		if leg.MinFreeMargin.Amount.Sign() <= 0 {
			continue
		}
		target, _ := leg.MinFreeMargin.Amount.MulDivCeil(fixed.Int128FromRaw(12), fixed.Int128FromRaw(10))
		fm, ok := h.legFreeMarginInAsset(leg, leg.MinFreeMargin.Asset, nowUs)
		if !ok || fm.Cmp(target) < 0 {
			return false
		}
	}
	return true
}

func (h *groupHost) legFreeMarginInAsset(leg HedgeGroupLegConfig, targetAsset spec.AssetID, nowUs int64) (fixed.Int128, bool) {
	venue, err := h.reg.Venue(leg.Realm.VenueID)
	if err != nil {
		return fixed.Int128{}, false
	}
	fmBase, err := h.groupRealmFreeMargin(leg.Realm, venue.AccountBaseCurrency, nowUs)
	if err != nil {
		return fixed.Int128{}, false
	}
	if venue.AccountBaseCurrency == targetAsset {
		return fmBase, true
	}
	fx := NewFXLookup(h.state.LastFX(), nowUs)
	conv, err := ConvertViaFX(fmBase, venue.AccountBaseCurrency, targetAsset, fx)
	if err != nil {
		return fixed.Int128{}, false
	}
	return conv, true
}

func (h *groupHost) escalateGroup(ctx context.Context, reason, failingRealm string, nowUs int64) error {
	h.coord.State = CoordEscalated
	h.coord.EntryHalted = true
	h.coord.EntryHaltReason = reason
	h.coord.Reason = reason
	h.coord.FailingRealm = failingRealm
	h.coord.GraceDeadlineUtcUs = 0
	for _, r := range h.realms {
		_ = h.latchRealmHalt(r, runtime.HaltCoordEscalated, reason, nowUs)
		_ = h.cancelStickyRealmWorkingOrders(ctx, r, nowUs)
	}
	sendAlert(ctx, h.cfg.AlertSink, AlertEvent{
		Severity: "CRITICAL", Code: "coord_escalated", Message: reason,
		Realm: h.primary, HedgeGroupID: h.doc.HedgeGroupID, AvailUs: nowUs,
		Correlation: spec.CorrelationEnvelope{Realm: h.primary},
	})
	return nil
}

func (h *groupHost) latchRealmHalt(r spec.Realm, mask runtime.HaltReasonMask, reason string, nowUs int64) error {
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, ReasonCode: "halt_triggered",
		HaltReasonMask: uint16(mask), RealmKey: r.String(), SleeveID: h.doc.Legs[0].SleeveID,
	})
	_ = reason
	return h.commitAndStepControlFact(f, WALKindHalt, spec.StateNone)
}

func (h *groupHost) cancelStickyRealmWorkingOrders(ctx context.Context, r spec.Realm, nowUs int64) error {
	for _, wo := range h.state.WorkingOrders() {
		if wo.Realm != r || isTerminalState(wo.State) {
			continue
		}
		if wo.State == spec.StateAcked || wo.State == spec.StatePartialFill {
			if err := h.sendGroupWorkingCancel(ctx, wo, nowUs); err != nil {
				return err
			}
			continue
		}
		key := h.interner.Intern(wo.InstrumentID, "")
		ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
		f := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
			CancelStage: timeline.CancelStageLatched, CancelSticky: true,
			RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
		})
		if err := h.commitAndStepControlFact(f, WALKindEvent, wo.State); err != nil {
			return err
		}
	}
	return nil
}

func (h *groupHost) persistCoordIfChanged(nowUs int64) error {
	raw, err := marshalCoordinatorRaw(h.coord)
	if err != nil {
		return err
	}
	cur := string(raw)
	if cur == h.lastCoordBytes {
		return nil
	}
	if err := appendCoordinatorWALRecord(coordWALArgs{
		wal: h.wal, coord: h.coord, primary: h.primary, ingestSeq: h.ingestSeq, nowUs: nowUs,
	}); err != nil {
		return err
	}
	h.lastCoordBytes = cur
	return nil
}

func (h *groupHost) isEntryBlockedByCoordinator(leg HedgeGroupLegConfig) bool {
	if h.coord.EntryHalted || h.coord.State != CoordIdle {
		return true
	}
	u := h.underlyingForLeg(leg)
	if imb, ok := h.coord.ImbalancesByUnderlying[u]; ok && imb.State != "" && imb.State != CoordIdle {
		return true
	}
	return false
}
