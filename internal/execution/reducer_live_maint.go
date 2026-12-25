package execution

import (
	"context"
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (h *singleHost) scheduleCancelRetry(cid string, nowUs int64) {
	st := h.cancelRetry[cid]
	if st == nil {
		st = &cancelRetryState{}
		h.cancelRetry[cid] = st
	}
	st.attempts++
	shift := min(st.attempts-1, 7)
	backoffUs := int64(50_000) << shift
	if backoffUs > 5_000_000 {
		backoffUs = 5_000_000
	}
	st.nextRetryUs = nowUs + backoffUs
	if st.attempts >= 3 {
		sendAlert(context.Background(), h.cfg.AlertSink, AlertEvent{
			Severity: "WARN", Code: "cancel_sticky_retry", Message: fmt.Sprintf("sticky cancel retries=%d on %s", st.attempts, cid),
			Realm: h.cfg.Realm, AvailUs: nowUs, Correlation: spec.CorrelationEnvelope{Realm: h.cfg.Realm, ClientOrderID: cid},
		})
	}
}

func (h *singleHost) processCancelRetries(ctx context.Context, nowUs int64) error {
	for _, wo := range h.state.WorkingOrders() {
		if !wo.CancelRequested || !wo.CancelSticky || isTerminalState(wo.State) {
			delete(h.cancelRetry, wo.ClientOrderID)
			continue
		}
		if wo.State != spec.StateAcked && wo.State != spec.StatePartialFill {
			continue
		}
		st := h.cancelRetry[wo.ClientOrderID]
		if st != nil && nowUs < st.nextRetryUs {
			continue
		}
		key := h.interner.Intern(wo.InstrumentID, "")
		ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
		if err := h.sendWorkingCancel(ctx, wo, key, ts); err != nil {
			return err
		}
	}
	return nil
}

func (h *singleHost) newStep2Context() *Step2Context {
	return &Step2Context{
		Realm: h.cfg.Realm, State: h.state, WAL: h.wal, Interner: h.interner, Registry: h.reg,
		Exec: h.ports.Exec, Signed: h.ports.Signed, OnChain: h.onchain,
		AlertSink: h.cfg.AlertSink, Universe: h.cfg.Universe,
		CashTolerance: h.cfg.CashTolerance, LastReconciledLedgerUs: h.lastReconcile,
		PollTimeout: h.cfg.PollTimeout, ClockOffsetUs: h.clockOffsetUs,
		PositionRules: h.cfg.PositionRiskRules, NowFn: h.nowFn,
	}
}

func (h *singleHost) syncSingleClockOffset(ctx context.Context, nowUs int64) error {
	offset, err := refreshClockOffset(ctx, h.ports.Exec, h.clockOffsetUs, nowUs)
	if err != nil {
		return err
	}
	h.clockOffsetUs = offset
	if IsOnChainCLOBVenue(h.reg, h.cfg.Realm.VenueID) {
		if derr := ValidateClockOffset(offset); derr != nil {
			return h.triggerWatchdogHalt(ctx, "clock_drift", derr.Error(), runtime.HaltClockDrift)
		}
	}
	return nil
}

func (h *singleHost) dispatchSingleScheduleCancel(ctx context.Context, nowUs int64) error {
	if h.state.IsHalted(h.cfg.Realm) {
		return nil
	}
	if h.ports.ScheduleCancel != nil {
		_ = h.ports.ScheduleCancel.ScheduleCancel(ctx, h.cfg.Universe, 10_000)
		return nil
	}
	if h.ports.Signed == nil || !IsOnChainCLOBVenue(h.reg, h.cfg.Realm.VenueID) || h.onchain == nil {
		return nil
	}
	return dispatchOnChainScheduleCancel(ctx, onchainSchedReq{
		Realm: h.cfg.Realm, Exec: h.ports.Exec, Signed: h.ports.Signed, Tracker: h.onchain,
		Nonces: h.nonces, ClockOffsetUs: h.clockOffsetUs, NowUs: nowUs,
		CommitFn: h.commitAndStepControl,
		FallbackFn: func(reason string) {
			sendAlert(ctx, h.cfg.AlertSink, AlertEvent{
				Severity: "WARN", Code: "schedule_cancel_fallback", Message: reason,
				Realm: h.cfg.Realm, AvailUs: nowUs, Correlation: spec.CorrelationEnvelope{Realm: h.cfg.Realm},
			})
		},
	})
}

func (h *singleHost) reconcileCancelNotFound(ctx context.Context, wo runtime.WorkingOrderView, key uint32, ts timeline.Timestamps) error {
	s2 := h.newStep2Context()
	rep, err := h.ports.Exec.QueryOrder(ctx, QueryOrderReq{
		InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
		VenueOrderID: wo.VenueOrderID, SubmittedAtUs: wo.SubmittedAtUs,
	})
	if err == nil {
		delete(h.cancelRetry, wo.ClientOrderID)
		return s2.applyOrderStatusReport(ctx, wo, rep)
	}
	h.scheduleCancelRetry(wo.ClientOrderID, ts.SourceAvailable)
	uf := timeline.NewControlFact(ts, timeline.FactOrderUnknown, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
		RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
	})
	return h.commitAndStepControl(uf, WALKindEvent, spec.StateUnknownCancel)
}

func (h *singleHost) pollDowntimeLedger(ctx context.Context) error {
	s2 := h.newStep2Context()
	var bal AccountBalanceReport
	if h.cfg.Realm.VenueID == spec.VenueIDKRX {
		if b, _, err := h.ports.Exec.QueryAccountState(ctx, h.cfg.Universe); err == nil {
			bal = b
		}
	}
	return s2.reconcileDowntimeLedger(ctx, bal)
}

func (h *singleHost) pollActiveOrders(ctx context.Context) error {
	s2 := h.newStep2Context()
	for _, wo := range h.state.WorkingOrders() {
		if isTerminalState(wo.State) {
			continue
		}
		rep, err := h.ports.Exec.QueryOrder(ctx, QueryOrderReq{
			InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
			VenueOrderID: wo.VenueOrderID, SubmittedAtUs: wo.SubmittedAtUs,
		})
		if err == nil {
			if err := s2.applyOrderStatusReport(ctx, wo, rep); err != nil {
				return err
			}
			continue
		}
		if errors.Is(err, ErrOrderNotFound) && wo.State == spec.StateUnknownSubmit {
			if err := s2.commitQueryNotFound(wo, s2.isWindowElapsed(wo)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (h *singleHost) maybeCompact(nowUs int64) error {
	ccfg := DefaultCompactionConfig()
	if !ShouldCompact(h.wal, nowUs, h.lastCompactUs, ccfg) {
		return nil
	}
	var schedDate string
	var schedCount int
	if h.onchain != nil {
		schedDate, schedCount = h.onchain.ScheduleCancelState()
		if h.onchain.LastNonce() > h.nonces[h.cfg.Realm.VenueID] {
			h.nonces[h.cfg.Realm.VenueID] = h.onchain.LastNonce()
		}
	}
	newWAL, err := CompactSingleRealm(CompactSingleRequest{
		RealmDir: h.realmDir, WAL: h.wal, State: h.state, Interner: h.interner,
		Realm: h.cfg.Realm, Header: h.header, LastReconciledLedgerUs: h.lastReconcile,
		Nonces: h.nonces, ScheduleCancelDate: schedDate, ScheduleCancelCount: schedCount,
		NowUs: nowUs, RetentionDays: ccfg.RetentionDays,
	})
	if err != nil {
		return err
	}
	h.wal = newWAL
	h.lastCompactUs = nowUs
	return nil
}

func (h *singleHost) handleOnlineIPCFlatten(ctx context.Context, req IPCFlattenRequest) IPCFlattenResponse {
	if !req.ReduceOnly {
		return IPCFlattenResponse{Error: "emergency flatten requires reduce_only"}
	}
	slip := fixed.MustBps(req.MaxSlippageBps)
	if slip.Int64() == 0 {
		slip = h.cfg.MaxSlippageBps
	}
	if slip.Int64() == 0 {
		slip = fixed.MustBps(500)
	}
	res, err := flattenSingleStateOnline(ctx, h, slip)
	if err != nil {
		return IPCFlattenResponse{Error: err.Error()}
	}
	rem := map[string]int{h.cfg.Realm.String(): res.RemainingPositions[h.cfg.Realm]}
	return IPCFlattenResponse{OK: true, FlattenedOrders: res.FlattenedOrders, RemainingPositions: rem}
}
