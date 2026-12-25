package execution

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (h *groupHost) triggerLegDailyLossHalt(ctx context.Context, r spec.Realm, nowUs int64) {
	if h.state.HaltReasons(r)&runtime.HaltDailyLoss == 0 {
		_ = h.commitAndStepControlFact(buildDailyLossBreachedFact(r, nowUs), WALKindHalt, spec.StateNone)
		_ = h.cancelStickyRealmWorkingOrders(ctx, r, nowUs)
		sendAlert(ctx, h.cfg.AlertSink, AlertEvent{
			Severity: "CRITICAL", Code: "daily_loss_breached", Message: "leg MTM daily loss kill-switch triggered",
			Realm: r, HedgeGroupID: h.doc.HedgeGroupID, AvailUs: nowUs,
			Correlation: spec.CorrelationEnvelope{Realm: r},
		})
	}
	h.coord.EntryHalted = true
	if h.coord.EntryHaltReason == "" {
		h.coord.EntryHaltReason = "leg_daily_loss"
	}
	_ = h.persistCoordIfChanged(nowUs)
}

func (h *groupHost) checkGroupCapitalCapOnDeposit(ctx context.Context, nowUs int64) {
	if h.receipt == nil || h.receipt.Payload.InitialCapitalReporting == "" {
		return
	}
	totalPaid := make(map[spec.AssetID]fixed.Int128)
	for _, r := range h.realms {
		gl, ok := h.state.Account(r)
		if !ok || gl == nil {
			continue
		}
		paidIn := h.checkMemberCapitalCapOnDeposit(ctx, r, gl, nowUs)
		for asset, amt := range paidIn {
			totalPaid[asset], _ = totalPaid[asset].Add(amt)
		}
	}
	if len(totalPaid) == 0 {
		return
	}
	initRep, err := fixed.ParseInt128(h.receipt.Payload.InitialCapitalReporting)
	if err != nil || initRep.Sign() <= 0 {
		return
	}
	fx := NewFXLookup(h.state.LastFX(), nowUs)
	totalRep, err := sumCapitalInReporting(totalPaid, h.receipt.Payload.ReportingCurrency, fx)
	if err == nil && totalRep.Cmp(initRep) <= 0 {
		return
	}
	msg := fmt.Sprintf("group external deposit total %s exceeds initial_capital_reporting %s", totalRep, initRep)
	if err != nil {
		msg = err.Error()
	}
	for _, r := range h.realms {
		h.latchCapitalCapHalt(ctx, r, msg, nowUs)
	}
}

func (h *groupHost) checkMemberCapitalCapOnDeposit(ctx context.Context, r spec.Realm, gl *ledger.GLControl, nowUs int64) map[spec.AssetID]fixed.Int128 {
	if gl == nil || h.receipt == nil || h.receipt.Payload.InitialCapitalReporting == "" {
		return nil
	}
	snap, err := gl.Snapshot()
	if err != nil {
		return nil
	}
	paidIn := collectPaidInCapitalByAsset(snap)
	if len(paidIn) == 0 || h.state.HaltReasons(r)&runtime.HaltCapitalCap != 0 {
		return paidIn
	}
	fx := NewFXLookup(h.state.LastFX(), nowUs)
	if err := CheckExternalCashflowDepositCap(DepositCapReq{
		Receipt: h.receipt.Payload, VenueID: r.VenueID,
		Universe: legIDs(legsByRealm(h.doc)[r]), PaidIn: paidIn, FX: fx,
	}); err != nil {
		h.latchCapitalCapHalt(ctx, r, err.Error(), nowUs)
	}
	return paidIn
}

func (h *groupHost) latchCapitalCapHalt(ctx context.Context, r spec.Realm, msg string, nowUs int64) {
	if h.state.HaltReasons(r)&runtime.HaltCapitalCap == 0 {
		_ = h.latchRealmHalt(r, runtime.HaltCapitalCap, msg, nowUs)
		sendAlert(ctx, h.cfg.AlertSink, AlertEvent{
			Severity: "CRITICAL", Code: "capital_cap_exceeded", Message: msg,
			Realm: r, HedgeGroupID: h.doc.HedgeGroupID, AvailUs: nowUs,
			Correlation: spec.CorrelationEnvelope{Realm: r},
		})
	}
	h.coord.EntryHalted = true
	h.coord.EntryHaltReason = "capital_cap_exceeded"
	_ = h.persistCoordIfChanged(nowUs)
}

func (h *groupHost) isCompensatingOrderForUnderlying(wo runtime.WorkingOrderView, m underlyingMetrics) bool {
	if isTerminalState(wo.State) || wo.State == spec.StateUnknownSubmit || wo.State == spec.StateUnknownCancel || m.NetDelta.Sign() == 0 {
		return false
	}
	for _, leg := range m.Legs {
		if leg.Realm == wo.Realm && leg.InstrumentID == wo.InstrumentID {
			return h.legMatchesCompensatingOrder(leg, wo, m)
		}
	}
	return false
}

func (h *groupHost) legMatchesCompensatingOrder(leg HedgeGroupLegConfig, wo runtime.WorkingOrderView, m underlyingMetrics) bool {
	ordSign := -1
	if wo.Side == spec.SideBuy {
		ordSign = 1
	}
	if ordSign == m.NetDelta.Sign() {
		return false
	}
	legPos := h.legNetQty(leg)
	if wo.ReduceOnly {
		return legPos.Sign() == m.NetDelta.Sign()
	}
	absQ, _ := legPos.Abs()
	scaledAbs, err := absQ.MulDivFloor(leg.HedgeRatio, fixed.ScaleInt128)
	if err != nil {
		scaledAbs = absQ
	}
	return legPos.Sign() != m.NetDelta.Sign() || scaledAbs.Cmp(m.GrossTargetQty) < 0
}

func (h *groupHost) reconcileNonAckedBarrierOrder(ctx context.Context, exec ExecutionPort, wo runtime.WorkingOrderView, nowUs int64) error {
	if wo.State == spec.StateUnknownSubmit || wo.State == spec.StateUnknownCancel {
		return h.escalateGroup(ctx, "pre_cancel_barrier_unknown", wo.Realm.String(), nowUs)
	}
	if rep, qerr := exec.QueryOrder(ctx, QueryOrderReq{
		InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
		VenueOrderID: wo.VenueOrderID, SubmittedAtUs: wo.SubmittedAtUs,
	}); qerr == nil {
		if err := h.newStep2CtxForRealm(wo.Realm).applyOrderStatusReport(ctx, wo, rep); err != nil {
			return err
		}
		if cur, ok := h.state.OrderIncludingTerminal(wo.ClientOrderID); ok && isTerminalState(cur.State) {
			return nil
		}
	}
	return h.escalateGroup(ctx, "pre_cancel_barrier_non_acked", wo.Realm.String(), nowUs)
}

func (h *groupHost) markNeutralizedIdle(u string) {
	delete(h.coord.ImbalancesByUnderlying, u)
	delete(h.coord.ConfirmedDeltaByUnderlying, u)
	h.coord.EntryHalted = true
	if h.coord.EntryHaltReason == "" {
		h.coord.EntryHaltReason = "neutralized"
	}
	if h.coord.State == CoordNeutralizing {
		h.coord.State = CoordIdle
		h.coord.Reason = "neutralized"
	}
}

func (h *groupHost) runMemberDailyRolloverAndMTM(ctx context.Context, r spec.Realm, nowUs int64) {
	gl, ok := h.state.Account(r)
	if !ok {
		return
	}
	wd := h.watchdogs[r]
	if dateStr, bUs, need := wd.NeedsDailyRollover(h.state, r, nowUs); need {
		if _, eqNow, err := wd.EvaluateMTMBreach(h.state, gl, r, nowUs); err == nil {
			if rf, rerr := buildDailyRolloverFact(r, dateStr, bUs, eqNow); rerr == nil {
				_ = h.commitAndStepControlFact(rf, WALKindLedgerEvent, spec.StateNone)
			}
		}
	}
	if breach, _, err := wd.EvaluateMTMBreach(h.state, gl, r, nowUs); err == nil && breach {
		h.triggerLegDailyLossHalt(ctx, r, nowUs)
	}
}

func (h *groupHost) applyGroupCoordWALRecord(rec WALRecord, coord *CoordinatorSnapshot, isLast bool) error {
	*coord = CoordinatorSnapshot{}
	if err := json.Unmarshal(rec.PayloadJSON, coord); err != nil {
		return err
	}
	ensureCoordinatorMaps(coord)
	if isLast {
		h.seedPrevSpotQtyFromState()
	}
	return nil
}

func (h *groupHost) legNetQty(leg HedgeGroupLegConfig) fixed.Int128 {
	if h.state.LastAvailUs() > 0 {
		return h.state.View().Position(leg.Realm, leg.InstrumentID).NetQty
	}
	gl, ok := h.state.Account(leg.Realm)
	if !ok || gl == nil {
		return fixed.Int128{}
	}
	inst, err := h.reg.Instrument(leg.InstrumentID, leg.Board)
	if err != nil {
		return fixed.Int128{}
	}
	lq := gl.Balance(ledger.CoAKey{Realm: leg.Realm, SleeveID: leg.SleeveID, AssetID: inst.BaseCurrency, InstrumentID: leg.InstrumentID, Bucket: ledger.BucketPositionInventory})
	sq := gl.Balance(ledger.CoAKey{Realm: leg.Realm, SleeveID: leg.SleeveID, AssetID: inst.BaseCurrency, InstrumentID: leg.InstrumentID, Bucket: ledger.BucketShortInventory})
	net, _ := lq.Sub(sq)
	return net
}

func (h *groupHost) syncGroupMemberClock(ctx context.Context, r spec.Realm, nowUs int64) error {
	offset, err := refreshClockOffset(ctx, h.ports[r].Exec, h.clockOffsets[r], nowUs)
	if err != nil {
		return err
	}
	if h.clockOffsets == nil {
		h.clockOffsets = make(map[spec.Realm]int64)
	}
	h.clockOffsets[r] = offset
	if IsOnChainCLOBVenue(h.reg, r.VenueID) {
		if derr := ValidateClockOffset(offset); derr != nil {
			_ = h.latchRealmHalt(r, runtime.HaltClockDrift, derr.Error(), nowUs)
			h.coord.EntryHalted = true
			if h.coord.EntryHaltReason == "" {
				h.coord.EntryHaltReason = "clock_drift"
			}
			_ = h.persistCoordIfChanged(nowUs)
			sendAlert(ctx, h.cfg.AlertSink, AlertEvent{
				Severity: "CRITICAL", Code: "clock_drift", Message: derr.Error(),
				Realm: r, HedgeGroupID: h.doc.HedgeGroupID, AvailUs: nowUs,
				Correlation: spec.CorrelationEnvelope{Realm: r},
			})
		}
	}
	return nil
}

func (h *groupHost) dispatchGroupMemberScheduleCancel(ctx context.Context, r spec.Realm, ids []spec.InstrumentID, nowUs int64) error {
	if h.state.IsHalted(r) {
		return nil
	}
	if h.ports[r].ScheduleCancel != nil {
		_ = h.ports[r].ScheduleCancel.ScheduleCancel(ctx, ids, 10_000)
		return nil
	}
	if h.ports[r].Signed == nil || !IsOnChainCLOBVenue(h.reg, r.VenueID) || h.coord.EntryHalted {
		return nil
	}
	tr := h.onchain[r.VenueID]
	return dispatchOnChainScheduleCancel(ctx, onchainSchedReq{
		Realm: r, Exec: h.ports[r].Exec, Signed: h.ports[r].Signed, Tracker: tr,
		Nonces: h.nonces, ClockOffsetUs: h.clockOffsets[r], NowUs: nowUs,
		CommitFn: func(f timeline.Fact, k string, s spec.OrderState) error {
			return h.commitAndStepControlFact(f, k, s)
		},
		FallbackFn: func(reason string) {
			sendAlert(ctx, h.cfg.AlertSink, AlertEvent{
				Severity: "WARN", Code: "schedule_cancel_fallback", Message: reason,
				Realm: r, HedgeGroupID: h.doc.HedgeGroupID, AvailUs: nowUs,
				Correlation: spec.CorrelationEnvelope{Realm: r},
			})
		},
	})
}
