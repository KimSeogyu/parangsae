package execution

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (m *multiHost) evaluateMultiSafety(ctx context.Context, nowUs int64) error {
	for _, sid := range m.host.SortedSleeveIDs() {
		sl := m.host.Sleeves[sid]
		if bad, msg := sl.Watchdog.CheckFeedAndFX(nowUs, sl.State.LastFX()); bad {
			_ = m.triggerMultiHalt(ctx, "feed_or_fx_stale", msg, runtime.HaltManual)
		}
		gl, _ := sl.State.Account(m.cfg.Realm)
		if dateStr, bUs, need := sl.Watchdog.NeedsDailyRollover(sl.State, m.cfg.Realm, nowUs); need {
			m.applySleeveRollover(sl, gl, rolloverArgs{dateStr: dateStr, bUs: bUs, nowUs: nowUs})
		}
		if breach, _, err := sl.Watchdog.EvaluateMTMBreach(sl.State, gl, m.cfg.Realm, nowUs); err == nil && breach {
			_ = m.triggerMultiHalt(ctx, "daily_loss_breached", fmt.Sprintf("sleeve %s loss limit", sid), runtime.HaltDailyLoss)
		}
	}
	return nil
}

type rolloverArgs struct {
	dateStr string
	bUs     int64
	nowUs   int64
}

func (m *multiHost) applySleeveRollover(sl *SleeveHost, gl *ledger.GLControl, a rolloverArgs) {
	_, eqNow, err := sl.Watchdog.EvaluateMTMBreach(sl.State, gl, m.cfg.Realm, a.nowUs)
	if err != nil {
		return
	}
	if rf, err := buildDailyRolloverFact(m.cfg.Realm, a.dateStr, a.bUs, eqNow); err == nil {
		_ = m.host.CommitAndStepControl(m.wal, rf, WALKindLedgerEvent, spec.StateNone)
	}
}

func (m *multiHost) triggerMultiHalt(ctx context.Context, code, msg string, mask runtime.HaltReasonMask) error {
	nowUs := m.nowFn()
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceKillSwitch, ReasonCode: "halt_triggered",
		HaltReasonMask: uint16(mask), RealmKey: m.cfg.Realm.String(),
	})
	if err := m.host.CommitAndStepControl(m.wal, f, WALKindHalt, spec.StateNone); err != nil {
		return err
	}
	if err := m.host.Queue.DropAll(m.wal, m.host, "halted_before_send", nowUs); err != nil {
		return err
	}
	sendAlert(ctx, m.cfg.AlertSink, AlertEvent{
		Severity: "ERROR", Code: code, Message: msg, Realm: m.cfg.Realm, AvailUs: nowUs,
		Correlation: spec.CorrelationEnvelope{Realm: m.cfg.Realm},
	})
	return nil
}

func (m *multiHost) maybeCompactMulti(nowUs int64) error {
	ccfg := DefaultCompactionConfig()
	if !ShouldCompact(m.wal, nowUs, m.lastCompactUs, ccfg) {
		return nil
	}
	newWAL, err := CompactMultiSleeve(CompactMultiRequest{
		RealmDir: m.realmDir, WAL: m.wal, Host: m.host, Header: m.header,
		LastReconciledLedgerUs: m.lastReconcile, Nonces: m.nonces, NowUs: nowUs, RetentionDays: ccfg.RetentionDays,
	})
	if err != nil {
		return err
	}
	m.wal = newWAL
	m.lastCompactUs = nowUs
	return nil
}

type CompactMultiRequest struct {
	RealmDir               string
	WAL                    *FramedLog
	Host                   *MultiSleeveHost
	Header                 WALHeader
	LastReconciledLedgerUs map[spec.Realm]int64
	Nonces                 map[spec.VenueID]uint64
	NowUs                  int64
	RetentionDays          int
}

func CompactMultiSleeve(req CompactMultiRequest) (*FramedLog, error) {
	if err := appendMultiCompactionPrune(req); err != nil {
		return nil, err
	}
	physSnap, err := req.Host.PhysicalGL.Snapshot()
	if err != nil {
		return nil, err
	}
	sleevesSnap := make(map[string]SleeveSnapshotState, len(req.Host.Sleeves))
	for _, sid := range req.Host.SortedSleeveIDs() {
		sl := req.Host.Sleeves[sid]
		stSnap, err := sl.State.Snapshot()
		if err != nil {
			return nil, err
		}
		pruneStateSnapshotMaps(&stSnap)
		sleevesSnap[sid] = SleeveSnapshotState{
			StrategyID: sl.StrategyID, CanonicalSpecSHA256: sl.CanonicalSpecSHA256,
			StrategyCodeSHA256: sl.StrategyCodeSHA256, RuntimeState: stSnap,
		}
	}
	snap := RealmSnapshot{
		SavedAtUtcUs: req.NowUs, SnapshotWALSeq: req.WAL.LastSeq(),
		InternedInstruments:  req.Host.Interner.Entries(),
		PendingDispatchQueue: req.Host.Queue.Items(),
		Accounts:             map[spec.Realm]ledger.GLSnapshot{req.Host.Realm: physSnap},
		AppliedLedgerEventIDs: map[spec.Realm]map[string]int64{
			req.Host.Realm: maps.Clone(req.Host.AppliedEventIDs),
		},
		Sleeves:                sleevesSnap,
		LastReconciledLedgerUs: maps.Clone(req.LastReconciledLedgerUs),
		LastNonceByVenue:       maps.Clone(req.Nonces),
	}
	if err := writeSnapshotAndAnchor(req.RealmDir, snap); err != nil {
		return nil, err
	}
	return rotateAndArchiveWAL(rotateWALReq{
		RealmDir: req.RealmDir, WAL: req.WAL, Header: req.Header,
		NextBaseSeq: snap.SnapshotWALSeq, RetentionDays: req.RetentionDays, NowUs: req.NowUs,
	})
}

func appendMultiCompactionPrune(req CompactMultiRequest) error {
	watermarks := make(map[spec.Realm]int64, len(req.LastReconciledLedgerUs))
	for _, sid := range req.Host.SortedSleeveIDs() {
		for r, wm := range computePruneWatermarks(req.Host.Sleeves[sid].State, req.LastReconciledLedgerUs) {
			if wm > watermarks[r] {
				watermarks[r] = wm
			}
		}
	}
	raw, err := json.Marshal(runtime.CompactionPrunePayload{LedgerPruneWatermarkUs: watermarks})
	if err != nil {
		return err
	}
	ts := timeline.Timestamps{SourceEvent: req.NowUs, SourceAvailable: req.NowUs, LocalReceived: req.NowUs}
	f := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, ReasonCode: "compaction_prune",
		RealmKey: req.Host.Realm.String(), RawJSON: raw,
	})
	return req.Host.CommitAndStepControl(req.WAL, f, WALKindEvent, spec.StateNone)
}

func (m *multiHost) handleMultiIPCFlatten(ctx context.Context, req IPCFlattenRequest) IPCFlattenResponse {
	if !req.ReduceOnly {
		return IPCFlattenResponse{Error: "emergency flatten requires reduce_only"}
	}
	slip := fixed.MustBps(req.MaxSlippageBps)
	if slip.Int64() == 0 {
		slip = fixed.MustBps(500)
	}
	res, err := flattenMultiHostOnline(ctx, m, slip)
	if err != nil {
		return IPCFlattenResponse{Error: err.Error()}
	}
	rem := map[string]int{m.cfg.Realm.String(): res.RemainingPositions[m.cfg.Realm]}
	return IPCFlattenResponse{OK: true, FlattenedOrders: res.FlattenedOrders, RemainingPositions: rem}
}
