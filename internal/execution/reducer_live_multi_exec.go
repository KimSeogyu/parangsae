package execution

import (
	"context"
	"fmt"
	"maps"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (m *multiHost) setupWALRecoverAndIPC(ctx context.Context, snap RealmSnapshot, fresh bool, nowUs int64) error {
	var bootReq *ledger.BootstrapRequest
	if fresh {
		var err error
		bootReq, err = m.prepareFreshMultiBootstrap(ctx, nowUs)
		if err != nil {
			return err
		}
	}
	wal, recs, err := setupSingleWALAndState(m.realmDir, snap, m.header, fresh)
	if err != nil {
		return err
	}
	m.wal = wal
	for _, rec := range recs {
		if rec.Kind == WALKindSleeveQueue {
			if err := m.host.Queue.ReplayRecord(rec); err != nil {
				_ = wal.Close()
				return err
			}
			continue
		}
		if err := replayMultiSleeveRecord(m.host, rec); err != nil {
			_ = wal.Close()
			return err
		}
	}
	m.initMultiBookkeeping(snap, recs, nowUs)
	if err := m.bootstrapAndRecover(ctx, bootReq, nowUs); err != nil {
		_ = wal.Close()
		return err
	}
	m.ipc, err = StartRealmIPC(RealmSockPath(m.realmDir), func(req IPCFlattenRequest) IPCFlattenResponse {
		return m.handleMultiIPCFlatten(ctx, req)
	})
	if err != nil {
		_ = wal.Close()
		return err
	}
	return nil
}

func (m *multiHost) initMultiBookkeeping(snap RealmSnapshot, recs []WALRecord, nowUs int64) {
	nonces := maps.Clone(snap.LastNonceByVenue)
	if nonces == nil {
		nonces = make(map[spec.VenueID]uint64)
	}
	nonces[m.cfg.Realm.VenueID] = maxNonceFromWAL(recs, m.cfg.Realm.VenueID, nonces[m.cfg.Realm.VenueID])
	m.nonces = nonces
	m.lastReconcile = maps.Clone(snap.LastReconciledLedgerUs)
	if m.lastReconcile == nil {
		m.lastReconcile = make(map[spec.Realm]int64)
	}
	m.lastCompactUs = nowUs
	m.startAvailUs = snap.LastAvailUs
}

func (m *multiHost) bootstrapAndRecover(ctx context.Context, bootReq *ledger.BootstrapRequest, nowUs int64) error {
	if bootReq != nil {
		bf, err := buildBootstrapLedgerFact(*bootReq, nowUs, fmt.Sprintf("bootstrap:%s", m.cfg.Realm))
		if err != nil {
			return err
		}
		if err := m.host.CommitAndStepControl(m.wal, bf, WALKindLedgerEvent, spec.StateNone); err != nil {
			return err
		}
	}
	step2 := &Step2Context{
		Realm: m.cfg.Realm, WAL: m.wal, Interner: m.host.Interner, Registry: m.reg,
		Exec: m.ports.Exec, AlertSink: m.cfg.AlertSink, Universe: m.host.AllInstruments(),
		CashTolerance: m.cfg.CashTolerance, LastReconciledLedgerUs: m.lastReconcile,
		PollTimeout: m.cfg.PollTimeout, ClockOffsetUs: m.cfg.ClockOffsetUs,
		PositionRules: m.cfg.PositionRiskRules, NowFn: m.nowFn, Sleeves: m.host,
	}
	if err := RunStep2Reconcile(ctx, step2); err != nil {
		return err
	}
	if err := m.handleMultiResetHalt(nowUs); err != nil {
		return err
	}
	return m.runMultiStep3AndEnableWatchdogs(ctx, nowUs)
}

func (m *multiHost) prepareFreshMultiBootstrap(ctx context.Context, nowUs int64) (*ledger.BootstrapRequest, error) {
	if !m.cfg.BootstrapFromBroker {
		return nil, VerifyBrokerFlatWhenNotBootstrapping(ctx, m.ports.Exec, m.host.AllInstruments())
	}
	allocs := make(map[string]map[spec.AssetID]fixed.Int128, len(m.host.Sleeves))
	for _, sid := range m.host.SortedSleeveIDs() {
		sl := m.host.Sleeves[sid]
		allocs[sid] = map[spec.AssetID]fixed.Int128{sl.AllocatedCapital.Asset: sl.AllocatedCapital.Amount}
	}
	req, _, err := BuildBootstrapFromBroker(ctx, m.ports.Exec, BootstrapBuildReq{
		Realm: m.cfg.Realm, Universe: m.host.AllInstruments(), Registry: m.reg,
		SleeveAllocations: allocs, NowUs: nowUs,
	})
	if err != nil {
		return nil, err
	}
	for _, sid := range m.host.SortedSleeveIDs() {
		if rec, ok := m.receipts[sid]; ok {
			if err := checkBootstrapReceiptCap(rec, m.cfg.Realm.VenueID, m.host.Sleeves[sid].Universe, req.SleeveAllocations[sid]); err != nil {
				return nil, err
			}
		}
	}
	return &req, nil
}

func (m *multiHost) handleMultiResetHalt(nowUs int64) error {
	if !m.cfg.ResetHalt {
		return nil
	}
	anyHalted := false
	for _, sid := range m.host.SortedSleeveIDs() {
		st := m.host.Sleeves[sid].State
		if !st.IsHalted(m.cfg.Realm) {
			continue
		}
		anyHalted = true
		if st.HaltReasons(m.cfg.Realm)&runtime.HaltReconcileUnknown != 0 {
			return UsageError("--reset-halt refused while unresolved unknown orders exist")
		}
	}
	if !anyHalted {
		return nil
	}
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, ReasonCode: "halt_cleared", RealmKey: m.cfg.Realm.String(),
	})
	return m.host.CommitAndStepControl(m.wal, f, WALKindHalt, spec.StateNone)
}

func (m *multiHost) runMultiStep3AndEnableWatchdogs(ctx context.Context, nowUs int64) error {
	if m.ports.Feed != nil {
		if err := m.replayMultiWarmup(ctx, nowUs); err != nil {
			return err
		}
	}
	for _, sid := range m.host.SortedSleeveIDs() {
		m.host.Sleeves[sid].Watchdog.Enable(nowUs)
	}
	return nil
}

func (m *multiHost) replayMultiWarmup(ctx context.Context, nowUs int64) error {
	allIDs := m.host.AllInstruments()
	firstSid := m.host.SortedSleeveIDs()[0]
	fromMap := computeBackfillFromMap(m.host.Sleeves[firstSid].State, allIDs, "", m.startAvailUs)
	evs, err := m.ports.Feed.BackfillRange(ctx, fromMap, nowUs)
	if err != nil {
		return err
	}
	canonicalSortFeedEvents(evs)
	startUs := nowUs
	if len(evs) > 0 && evs[0].Fact.TS.SourceAvailable > 0 {
		startUs = evs[0].Fact.TS.SourceAvailable
	}
	if err := emitWarmupMarker(watermarkEmitReq{
		wal: m.wal, interner: m.host.Interner, realm: m.cfg.Realm, reason: "warmup_start", tsUs: startUs,
		applyFn: func(f timeline.Fact) error { return m.host.stepFactIntoAccount(f) },
	}); err != nil {
		return err
	}
	dedup := newWarmupDedup(m.host.Sleeves[firstSid].State)
	for _, ev := range evs {
		if dedup.seenOrRecord(ev) {
			continue
		}
		wf := ev.Fact
		wf.InstrumentKey = m.host.Interner.Intern(ev.InstrumentID, ev.Board)
		wf = wf.WithWarmup()
		if err := m.commitAndStepMultiFact(ctx, wf); err != nil {
			return err
		}
	}
	return emitWarmupMarker(watermarkEmitReq{
		wal: m.wal, interner: m.host.Interner, realm: m.cfg.Realm, reason: "warmup_end", tsUs: nowUs,
		applyFn: func(f timeline.Fact) error { return m.host.stepFactIntoAccount(f) },
	})
}

func (m *multiHost) runLoop(ctx context.Context) error {
	pollDur := m.cfg.PollInterval
	if pollDur <= 0 {
		pollDur = 500 * time.Millisecond
	}
	if m.cfg.Once || m.ports.Feed == nil {
		return m.runMultiMaintenance(ctx)
	}
	feedCh, errCh := m.ports.Feed.Stream(ctx)
	ticker := time.NewTicker(pollDur)
	defer ticker.Stop()
	return streamFeedLoop(ctx, streamLoopOpts{
		feedCh: feedCh, errCh: &errCh, tick: ticker.C,
		onErr:  func(err error) { _ = m.triggerMultiHalt(ctx, "feed_stream_error", err.Error(), runtime.HaltManual) },
		onEv:   func(ev FeedEvent) error { return m.processMultiFeedEvent(ctx, ev) },
		onTick: func() error { return m.runMultiMaintenance(ctx) },
	})
}

func (m *multiHost) processMultiFeedEvent(ctx context.Context, ev FeedEvent) error {
	nowUs := m.nowFn()
	if px := markPriceFromFact(ev.Fact); px.Sign() > 0 {
		for _, sid := range m.host.SortedSleeveIDs() {
			if jump, msg := m.host.Sleeves[sid].Watchdog.RecordMarketMark(ev.InstrumentID, ev.Fact.TS.SourceAvailable, px); jump {
				_ = m.triggerMultiHalt(ctx, "mark_jump", msg, runtime.HaltManual)
			}
		}
	}
	f := ev.Fact
	f.InstrumentKey = m.host.Interner.Intern(ev.InstrumentID, ev.Board)
	if err := m.commitAndStepMultiFact(ctx, f); err != nil {
		return err
	}
	return m.evaluateMultiSafety(ctx, nowUs)
}

func (m *multiHost) commitAndStepMultiFact(ctx context.Context, f timeline.Fact) error {
	rec, err := EncodeFactWALRecord(f, WALTransition{Kind: WALKindFACT}, m.host.Interner)
	if err != nil {
		return err
	}
	if _, err := m.wal.AppendAndSync(rec); err != nil {
		return err
	}
	var allIntents []runtime.BoundIntent
	for _, sid := range m.host.SortedSleeveIDs() {
		sl := m.host.Sleeves[sid]
		sf := f
		if sf.Kind == timeline.FactHorizonWatermark && (sf.Flags&timeline.FactFlagDecisionBarrier) != 0 {
			if ShouldSuppressBarrierForSleeve(m.host, sid) {
				sf.Flags &^= timeline.FactFlagDecisionBarrier
			}
		}
		out, err := runtime.Step(sl.State, sf)
		if err != nil {
			return m.triggerMultiHalt(ctx, "protocol_anomaly", err.Error(), runtime.HaltManual)
		}
		allIntents = append(allIntents, out.Intents...)
	}
	return m.dispatchMultiIntents(ctx, allIntents)
}
