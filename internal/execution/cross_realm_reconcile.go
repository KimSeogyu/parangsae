package execution

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func (h *groupHost) verifyFailingRealmReachableForDeleverage(ctx context.Context, failing spec.Realm, nowUs int64) bool {
	ports, ok := h.ports[failing]
	if !ok || ports.Exec == nil {
		return false
	}
	for _, wo := range h.state.WorkingOrders() {
		if wo.Realm == failing && (wo.State == spec.StateUnknownSubmit || wo.State == spec.StateUnknownCancel) {
			return false
		}
	}
	bal, _, err := ports.Exec.QueryAccountState(ctx, nil)
	if err != nil {
		return false
	}
	for _, leg := range legsByRealm(h.doc)[failing] {
		mq, ok := bal.Marks[leg.InstrumentID]
		if !ok || mq.Price.Sign() <= 0 || (mq.TsUtcUs > 0 && nowUs-mq.TsUtcUs > h.doc.GracePeriodSec*1_000_000) {
			return false
		}
	}
	return true
}

func (h *groupHost) handleRealmGraceExpiry(ctx context.Context, nowUs int64) error {
	failing, err := spec.ParseRealm(h.coord.FailingRealm)
	if err != nil {
		return h.escalateGroup(ctx, "invalid_failing_realm_on_expiry", h.coord.FailingRealm, nowUs)
	}
	if err := h.reconcileMemberViaREST(ctx, failing, nowUs); err != nil {
		return h.escalateGroup(ctx, fmt.Sprintf("grace_expiry_rest_failed:%v", err), failing.String(), nowUs)
	}
	if h.realmHasUnknownOrUnconfirmed(failing) {
		return h.escalateGroup(ctx, "grace_expiry_unknown_orders", failing.String(), nowUs)
	}
	return h.finishGraceExpiryForUnderlyings(ctx, nowUs)
}

func (h *groupHost) handleUnderlyingGraceExpiry(ctx context.Context, u string, legs []HedgeGroupLegConfig, nowUs int64) error {
	seen := make(map[spec.Realm]bool)
	for _, leg := range legs {
		if seen[leg.Realm] {
			continue
		}
		seen[leg.Realm] = true
		if err := h.reconcileMemberViaREST(ctx, leg.Realm, nowUs); err != nil {
			return h.escalateGroup(ctx, fmt.Sprintf("underlying_grace_rest_failed:%v", err), leg.Realm.String(), nowUs)
		}
		if h.realmHasUnknownOrUnconfirmed(leg.Realm) {
			return h.escalateGroup(ctx, "underlying_grace_unknown_orders", leg.Realm.String(), nowUs)
		}
	}
	m := h.computeUnderlyingMetrics(u, legs, nowUs)
	if !h.isUnderlyingImbalanced(m) {
		delete(h.coord.ImbalancesByUnderlying, u)
		h.coord.EntryHalted = true
		h.coord.EntryHaltReason = "grace_expired_flat"
		sendAlert(ctx, h.cfg.AlertSink, AlertEvent{
			Severity: "WARN", Code: "coord_grace_expired_flat", Message: fmt.Sprintf("underlying %s flat on grace expiry", u),
			Realm: h.primary, HedgeGroupID: h.doc.HedgeGroupID, AvailUs: nowUs,
			Correlation: spec.CorrelationEnvelope{Realm: h.primary},
		})
		return nil
	}
	return h.enterNeutralizingUnderlying(ctx, neutralizeReq{u: u, legs: legs, nowUs: nowUs, reason: "grace_expired_imbalance"})
}

func (h *groupHost) finishGraceExpiryForUnderlyings(ctx context.Context, nowUs int64) error {
	if len(h.pendingLiqU) > 0 {
		if err := h.processPendingLiquidations(ctx, nowUs); err != nil {
			return err
		}
	}
	byU, keys := groupUnderlyings(h.doc, h.reg)
	anyImb := false
	for _, u := range keys {
		m := h.computeUnderlyingMetrics(u, byU[u], nowUs)
		if h.isUnderlyingImbalanced(m) {
			anyImb = true
			if err := h.enterNeutralizingUnderlying(ctx, neutralizeReq{u: u, legs: byU[u], nowUs: nowUs, reason: "grace_expired_imbalance"}); err != nil {
				return err
			}
		}
	}
	if !anyImb {
		h.coord.State = CoordIdle
		h.coord.FailingRealm = ""
		h.coord.GraceDeadlineUtcUs = 0
		h.coord.EntryHalted = true
		h.coord.EntryHaltReason = "grace_expired_zero_unknown_flat"
		h.coord.Reason = "grace_expired_zero_unknown_flat"
		sendAlert(ctx, h.cfg.AlertSink, AlertEvent{
			Severity: "WARN", Code: "coord_grace_expired_flat", Message: "grace expired with zero unknowns and net_delta=0",
			Realm: h.primary, HedgeGroupID: h.doc.HedgeGroupID, AvailUs: nowUs,
			Correlation: spec.CorrelationEnvelope{Realm: h.primary},
		})
	}
	return nil
}

func (h *groupHost) reconcileMemberViaREST(ctx context.Context, r spec.Realm, _ int64) error {
	ports, ok := h.ports[r]
	if !ok || ports.Exec == nil {
		return UsageError(fmt.Sprintf("missing execution port for %s", r))
	}
	if _, err := ports.Exec.QueryOpenOrders(ctx, legIDs(legsByRealm(h.doc)[r])); err != nil {
		return err
	}
	s2 := h.newStep2CtxForRealm(r)
	for _, wo := range h.state.WorkingOrders() {
		if wo.Realm != r || (wo.State != spec.StateAcked && wo.State != spec.StatePartialFill) {
			continue
		}
		rep, err := ports.Exec.QueryOrder(ctx, QueryOrderReq{
			InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
			VenueOrderID: wo.VenueOrderID, SubmittedAtUs: wo.SubmittedAtUs,
		})
		if err != nil {
			if !errors.Is(err, ErrOrderNotFound) {
				return err
			}
			continue
		}
		if err := s2.applyOrderStatusReport(ctx, wo, rep); err != nil {
			return err
		}
	}
	return RunStep2Reconcile(ctx, s2)
}

func (h *groupHost) realmHasUnknownOrUnconfirmed(r spec.Realm) bool {
	for _, wo := range h.state.WorkingOrders() {
		if wo.Realm == r && !isTerminalState(wo.State) {
			return true
		}
	}
	return false
}

func (h *groupHost) checkGroupRolloverAndDailyLoss(ctx context.Context, nowUs int64) error {
	curDate := rolloverDateAt(h.doc.RolloverRule, nowUs)
	fx := NewFXLookup(h.state.LastFX(), nowUs)
	eqNow, err := h.sumGroupEquityReporting(nowUs, fx)
	if err != nil {
		return nil
	}
	if h.coord.GroupDailyBaseline.RolloverDate != curDate {
		h.coord.GroupDailyBaseline = runtime.DailyPnLBaseline{
			RolloverDate: curDate, RolloverTsUtcUs: nowUs, EquityRollover: eqNow,
		}
		return nil
	}
	limitRep, err := ConvertViaFX(h.doc.MaxGroupDailyLoss.Amount, h.doc.MaxGroupDailyLoss.Asset, h.doc.ReportingCurrency, fx)
	if err != nil || limitRep.Sign() <= 0 {
		return nil
	}
	adj, _ := eqNow.Sub(h.coord.GroupDailyBaseline.EquityRollover)
	adj, _ = adj.Sub(h.coord.GroupDailyBaseline.NetExternalCashFlowToday)
	negLimit, _ := limitRep.Neg()
	if adj.Cmp(negLimit) < 0 && !h.coord.GroupDailyBaseline.DailyLossBreached {
		h.coord.GroupDailyBaseline.DailyLossBreached = true
		h.coord.EntryHalted = true
		h.coord.EntryHaltReason = "max_group_daily_loss"
		for _, r := range h.realms {
			_ = h.latchRealmHalt(r, runtime.HaltDailyLoss, "max_group_daily_loss", nowUs)
			_ = h.cancelStickyRealmWorkingOrders(ctx, r, nowUs)
		}
		sendAlert(ctx, h.cfg.AlertSink, AlertEvent{
			Severity: "CRITICAL", Code: "max_group_daily_loss",
			Message: fmt.Sprintf("group daily loss breached pnl=%s limit=%s", adj, limitRep),
			Realm:   h.primary, HedgeGroupID: h.doc.HedgeGroupID, AvailUs: nowUs,
			Correlation: spec.CorrelationEnvelope{Realm: h.primary},
		})
	}
	return nil
}

func (h *groupHost) sumGroupEquityReporting(nowUs int64, fx ledgerFXLookupAlias) (fixed.Int128, error) {
	var total fixed.Int128
	marks := h.state.LastMarks()
	markFn := func(id spec.InstrumentID) (ledger.MarkQuote, bool) {
		mq, ok := marks[id]
		return mq, ok
	}
	for _, r := range h.realms {
		gl, ok := h.state.Account(r)
		if !ok || gl == nil {
			continue
		}
		venue, err := h.reg.Venue(r.VenueID)
		if err != nil {
			return fixed.Int128{}, err
		}
		eq, err := gl.AccountEquity(nowUs, venue.AccountBaseCurrency, markFn, fx)
		if err != nil {
			return fixed.Int128{}, err
		}
		conv, err := ConvertViaFX(eq, venue.AccountBaseCurrency, h.doc.ReportingCurrency, fx)
		if err != nil {
			return fixed.Int128{}, err
		}
		total, _ = total.Add(conv)
	}
	return total, nil
}

func rolloverDateAt(rr spec.RolloverRule, nowUs int64) string {
	loc, err := time.LoadLocation(rr.Timezone)
	if err != nil || loc == nil {
		loc = time.UTC
	}
	t := time.UnixMicro(nowUs).In(loc)
	cutoff := time.Date(t.Year(), t.Month(), t.Day(), rr.Hour, rr.Minute, 0, 0, loc)
	if t.Before(cutoff) {
		t = t.AddDate(0, 0, -1)
	}
	return t.Format("2006-01-02")
}

func (h *groupHost) reevalCoordinatorPostStep2(ctx context.Context, nowUs int64) error {
	if h.coord.State == CoordEscalated {
		return nil
	}
	if len(h.pendingLiqU) > 0 {
		if err := h.processPendingLiquidations(ctx, nowUs); err != nil {
			return err
		}
	}
	switch h.coord.State {
	case CoordDeleveraging:
		return h.handleLowMarginDeleverage(ctx, nowUs)
	case CoordNeutralizing:
		byU, keys := groupUnderlyings(h.doc, h.reg)
		for _, u := range keys {
			if imb := h.coord.ImbalancesByUnderlying[u]; imb.State == CoordNeutralizing {
				if err := h.enterNeutralizingUnderlying(ctx, neutralizeReq{u: u, legs: byU[u], nowUs: nowUs, reason: "restart_reeval"}); err != nil {
					return err
				}
			}
		}
	}
	return h.evaluateCoordinator(ctx, nowUs)
}

func (h *groupHost) anyUnderlyingImbalanced(nowUs int64) bool {
	byU, keys := groupUnderlyings(h.doc, h.reg)
	for _, u := range keys {
		if h.isUnderlyingImbalanced(h.computeUnderlyingMetrics(u, byU[u], nowUs)) {
			return true
		}
	}
	return false
}

func (h *groupHost) eligibleDeleverageUnderlyings(nowUs int64) ([]string, int) {
	byU, keys := groupUnderlyings(h.doc, h.reg)
	var eligible []string
	excluded := 0
	for _, u := range keys {
		if !h.hasLiquidatablePosition(byU[u], nowUs) {
			continue
		}
		imb := h.coord.ImbalancesByUnderlying[u]
		if imb.State == CoordNeutralizing || imb.State == CoordEscalated {
			excluded++
			continue
		}
		eligible = append(eligible, u)
	}
	slices.SortFunc(eligible, strings.Compare)
	return eligible, excluded
}

func (h *groupHost) hasLiquidatablePosition(legs []HedgeGroupLegConfig, nowUs int64) bool {
	for _, leg := range legs {
		pos := h.legNetQty(leg)
		absPos, _ := pos.Abs()
		if absPos.IsZero() {
			continue
		}
		l, err := h.reg.ListingAt(leg.InstrumentID, leg.Board, nowUs)
		if err != nil {
			continue
		}
		if quantizeToLotStep(absPos, l.LotStep).Sign() > 0 {
			return true
		}
	}
	return false
}
