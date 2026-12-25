package execution

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (h *groupHost) recoverAndBindGroupIPC(ctx context.Context, bootReqs []ledger.BootstrapRequest, nowUs int64) error {
	for _, br := range bootReqs {
		bf, err := buildBootstrapLedgerFact(br, nowUs, fmt.Sprintf("bootstrap:%s", br.Correlation.Realm))
		if err != nil {
			return err
		}
		if err := h.commitAndStepControlFact(bf, WALKindLedgerEvent, spec.StateNone); err != nil {
			return err
		}
	}
	if err := h.runGroupStep2All(ctx); err != nil {
		return err
	}
	postStep2Us := h.nowFn()
	if err := h.handleGroupResetHalt(postStep2Us); err != nil {
		return err
	}
	h.checkGroupCapitalCapOnDeposit(ctx, postStep2Us)
	if err := h.reevalCoordinatorPostStep2(ctx, postStep2Us); err != nil {
		return err
	}
	if err := h.runGroupStep3AndWatchdogs(ctx, postStep2Us); err != nil {
		return err
	}
	return h.bindAndPersistGroupIPC(ctx, postStep2Us)
}

func (h *groupHost) runGroupStep2All(ctx context.Context) error {
	for _, r := range h.realms {
		s2 := h.newStep2CtxForRealm(r)
		if err := RunStep2Reconcile(ctx, s2); err != nil {
			return err
		}
		if h.clockOffsets == nil {
			h.clockOffsets = make(map[spec.Realm]int64)
		}
		h.clockOffsets[r] = s2.ClockOffsetUs
		if tr := h.onchain[r.VenueID]; tr != nil && tr.LastNonce() > h.nonces[r.VenueID] {
			h.nonces[r.VenueID] = tr.LastNonce()
		}
	}
	return nil
}

func (h *groupHost) bindAndPersistGroupIPC(ctx context.Context, nowUs int64) error {
	ipcs, err := startMemberIPCServers(h.cfg.RealmRoot, h.realms, func(req IPCFlattenRequest) IPCFlattenResponse {
		if h.ipcCh == nil || h.cfg.Once || !h.anyFeedPresent() {
			return h.handleGroupIPCFlatten(ctx, req)
		}
		respCh := make(chan IPCFlattenResponse, 1)
		select {
		case h.ipcCh <- groupIPCReq{req: req, respCh: respCh}:
		case <-ctx.Done():
			return IPCFlattenResponse{Error: ctx.Err().Error()}
		}
		select {
		case resp := <-respCh:
			return resp
		case <-ctx.Done():
			return IPCFlattenResponse{Error: ctx.Err().Error()}
		}
	})
	if err != nil {
		return err
	}
	h.ipcs = ipcs
	return h.persistCoordIfChanged(nowUs)
}

func (h *groupHost) handleGroupResetHalt(nowUs int64) error {
	if !h.cfg.ResetHalt {
		return nil
	}
	for _, wo := range h.state.WorkingOrders() {
		if wo.State == spec.StateUnknownSubmit || wo.State == spec.StateUnknownCancel {
			return UsageError("--reset-halt refused while unresolved unknown orders exist")
		}
	}
	for _, r := range h.realms {
		if h.state.HaltReasons(r)&runtime.HaltReconcileUnknown != 0 {
			return UsageError("--reset-halt refused while HaltReconcileUnknown active")
		}
	}
	if err := h.clearHaltsOnAllRealms(nowUs); err != nil {
		return err
	}
	h.coord.EntryHalted = false
	h.coord.EntryHaltReason = ""
	if h.coord.State == CoordEscalated {
		h.coord.State = CoordIdle
		h.coord.FailingRealm = ""
		h.coord.GraceDeadlineUtcUs = 0
		h.coord.DeleverageRelaxStep = 0
		h.coord.Reason = "reset_halt"
	}
	h.coord.ImbalancesByUnderlying = make(map[string]UnderlyingImbalanceState)
	return h.persistCoordIfChanged(nowUs)
}

func (h *groupHost) clearHaltsOnAllRealms(nowUs int64) error {
	for _, r := range h.realms {
		if !h.state.IsHalted(r) {
			continue
		}
		ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
		f := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, ReasonCode: "halt_cleared", RealmKey: r.String(),
		})
		if err := h.commitAndStepControlFact(f, WALKindHalt, spec.StateNone); err != nil {
			return err
		}
	}
	return nil
}

func (h *groupHost) muxGroupStreamLoop(ctx context.Context, msgCh <-chan groupFeedMsg, pollDur time.Duration, active int) error {
	ticker := time.NewTicker(pollDur)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ipc := <-h.ipcCh:
			ipc.respCh <- h.handleGroupIPCFlatten(ctx, ipc.req)
		case msg := <-msgCh:
			done, err := h.handleMuxFeedMsg(ctx, msg, &active)
			if err != nil {
				return err
			}
			if done {
				return h.runGroupMaintenance(ctx)
			}
		case <-ticker.C:
			if err := h.runGroupMaintenance(ctx); err != nil {
				return err
			}
		}
	}
}

func (h *groupHost) handleMuxFeedMsg(ctx context.Context, msg groupFeedMsg, active *int) (bool, error) {
	if msg.eof {
		*active--
		return *active <= 0, nil
	}
	if msg.err != nil {
		_ = h.latchRealmHalt(msg.realm, runtime.HaltManual, msg.err.Error(), h.nowFn())
		return false, h.evaluateCoordinator(ctx, h.nowFn())
	}
	return false, h.processGroupFeedEvent(ctx, msg.realm, msg.ev)
}

func (h *groupHost) drainAllOnce(ctx context.Context) error {
	for _, r := range h.realms {
		feed := h.ports[r].Feed
		if feed == nil {
			continue
		}
		evCh, errCh := feed.Stream(ctx)
		if err := drainStreamChannel(ctx, evCh, errCh, func(ev FeedEvent) error {
			return h.processGroupFeedEvent(ctx, r, ev)
		}); err != nil {
			return err
		}
	}
	return h.runGroupMaintenance(ctx)
}

func (h *groupHost) processGroupFeedEvent(ctx context.Context, r spec.Realm, ev FeedEvent) error {
	nowUs := h.nowFn()
	if px := markPriceFromFact(ev.Fact); px.Sign() > 0 {
		if jump, msg := h.watchdogs[r].RecordMarketMark(ev.InstrumentID, ev.Fact.TS.SourceAvailable, px); jump {
			_ = h.latchRealmHalt(r, runtime.HaltManual, msg, nowUs)
		}
	}
	f := resolveFeedFactCloid(h.state, h.reg, r, ev.Fact)
	f.InstrumentKey = h.interner.Intern(ev.InstrumentID, ev.Board)
	h.ingestSeq++
	f.TS.IngestSeq = h.ingestSeq
	if err := prevalidateStateFact(h.state, h.reg, f); err != nil {
		return h.latchRealmHalt(r, runtime.HaltManual, err.Error(), nowUs)
	}
	rec, err := EncodeFactWALRecord(f, WALTransition{Kind: walKindForFeedFact(f)}, h.interner)
	if err != nil {
		return err
	}
	if _, err := h.wal.AppendAndSync(rec); err != nil {
		return err
	}
	out, err := runtime.Step(h.state, f)
	if err != nil {
		return h.latchRealmHalt(r, runtime.HaltManual, err.Error(), nowUs)
	}
	h.observeFactSideEffects(f)
	if err := h.dispatchGroupIntents(ctx, out.Intents); err != nil {
		return err
	}
	h.checkGroupCapitalCapOnDeposit(ctx, nowUs)
	return h.evaluateCoordinator(ctx, nowUs)
}

func (h *groupHost) runGroupMaintenance(ctx context.Context) error {
	nowUs := h.nowFn()
	for _, r := range h.realms {
		if err := h.maintainMemberRealm(ctx, r, nowUs); err != nil {
			return err
		}
	}
	h.checkGroupCapitalCapOnDeposit(ctx, nowUs)
	if err := h.evaluateCoordinator(ctx, nowUs); err != nil {
		return err
	}
	return h.maybeCompactGroup(nowUs)
}

func (h *groupHost) maintainMemberRealm(ctx context.Context, r spec.Realm, nowUs int64) error {
	if err := h.syncGroupMemberClock(ctx, r, nowUs); err != nil {
		return err
	}
	s2 := h.newStep2CtxForRealm(r)
	if err := h.pollRealmOrders(ctx, s2); err != nil {
		return err
	}
	var bal AccountBalanceReport
	if r.VenueID == spec.VenueIDKRX {
		if b, _, err := h.ports[r].Exec.QueryAccountState(ctx, s2.Universe); err == nil {
			bal = b
		}
	}
	if err := s2.reconcileDowntimeLedger(ctx, bal); err != nil {
		return err
	}
	if err := h.dispatchGroupMemberScheduleCancel(ctx, r, s2.Universe, nowUs); err != nil {
		return err
	}
	if bad, msg := h.watchdogs[r].CheckFeedAndFX(nowUs, h.state.LastFX()); bad {
		_ = h.latchRealmHalt(r, runtime.HaltManual, msg, nowUs)
	}
	h.runMemberDailyRolloverAndMTM(ctx, r, nowUs)
	return nil
}

func (h *groupHost) pollRealmOrders(ctx context.Context, s2 *Step2Context) error {
	for _, wo := range h.state.WorkingOrders() {
		if wo.Realm != s2.Realm || isTerminalState(wo.State) {
			continue
		}
		rep, err := s2.Exec.QueryOrder(ctx, QueryOrderReq{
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

func (h *groupHost) maybeCompactGroup(nowUs int64) error {
	ccfg := DefaultCompactionConfig()
	if !ShouldCompact(h.wal, nowUs, h.lastCompactUs, ccfg) {
		return nil
	}
	var schedDate string
	var schedCount int
	if tr := h.onchain[spec.VenueIDHyperliquid]; tr != nil {
		schedDate, schedCount = tr.ScheduleCancelState()
		if tr.LastNonce() > h.nonces[spec.VenueIDHyperliquid] {
			h.nonces[spec.VenueIDHyperliquid] = tr.LastNonce()
		}
	}
	newWAL, err := CompactHedgeGroup(CompactGroupRequest{
		GroupDir: h.groupDir, PrimaryRealm: h.primary, WAL: h.wal, State: h.state,
		Coordinator: h.coord, Interner: h.interner, Header: h.header,
		LastReconciledLedgerUs: h.lastReconcile, Nonces: h.nonces,
		ScheduleCancelDate: schedDate, ScheduleCancelCount: schedCount,
		NowUs: nowUs, RetentionDays: ccfg.RetentionDays,
	})
	if err != nil {
		return err
	}
	h.wal = newWAL
	h.lastCompactUs = nowUs
	return nil
}
