package execution

import (
	"context"
	"fmt"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func (h *groupHost) handleGroupIPCFlatten(ctx context.Context, req IPCFlattenRequest) IPCFlattenResponse {
	if !req.ReduceOnly {
		return IPCFlattenResponse{Error: "emergency flatten requires reduce_only"}
	}
	slip := fixed.MustBps(req.MaxSlippageBps)
	if slip.Int64() == 0 {
		slip = defaultSlippage(h.doc.MaxSlippageBps)
	}
	res, err := flattenGroupOnline(ctx, h, slip)
	if err != nil {
		return IPCFlattenResponse{Error: err.Error()}
	}
	rem := make(map[string]int, len(res.RemainingPositions))
	for r, c := range res.RemainingPositions {
		rem[r.String()] = c
	}
	return IPCFlattenResponse{OK: true, FlattenedOrders: res.FlattenedOrders, RemainingPositions: rem}
}

func flattenGroupOnline(ctx context.Context, h *groupHost, slip fixed.Bps) (EmergencyFlattenResult, error) {
	nowUs := h.nowFn()
	h.coord.EntryHalted = true
	h.coord.EntryHaltReason = "emergency_flatten"
	h.coord.Reason = "emergency_flatten"
	_ = h.persistCoordIfChanged(nowUs)
	sent := 0
	remMap := make(map[spec.Realm]int, len(h.realms))
	for _, r := range h.realms {
		n, err := executeStateFlatten(ctx, flattenCtx{
			realm: r, state: h.state, wal: h.wal, interner: h.interner, reg: h.reg,
			exec: h.ports[r].Exec, signed: h.ports[r].Signed, onchain: h.onchain[r.VenueID],
			clockOffsetUs: h.clockOffsets[r], nowFn: h.nowFn,
			alert: h.cfg.AlertSink, slip: slip, nowUs: nowUs, sleeveID: h.doc.Legs[0].SleeveID,
		})
		if err != nil {
			return EmergencyFlattenResult{}, err
		}
		sent += n
		rem, err := countRemainingBrokerPositions(ctx, h.ports[r].Exec)
		if err != nil {
			return EmergencyFlattenResult{}, err
		}
		remMap[r] = rem
	}
	return EmergencyFlattenResult{FlattenedOrders: sent, RemainingPositions: remMap}, nil
}

func runGroupOfflineFlatten(ctx context.Context, reg *spec.Registry, req EmergencyFlattenRequest) (EmergencyFlattenResult, error) {
	doc, err := ParseHedgeGroupConfig(req.HedgeGroupPath, req.Realm.Env)
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	if !groupHasMemberRealm(doc, req.Realm) {
		return EmergencyFlattenResult{}, UsageError(fmt.Sprintf("realm %s is not a member of hedge group %q", req.Realm, doc.HedgeGroupID))
	}
	nowUs := time.Now().UTC().UnixMicro()
	if err := validateHedgeGroupRegistryRules(doc, reg, nowUs); err != nil {
		return EmergencyFlattenResult{}, err
	}
	groupDir := HedgeGroupDir(req.RealmRoot, req.Realm.Env, doc.HedgeGroupID)
	realms := groupSortedRealms(doc)
	locks, err := AcquireHedgeGroupLocks(groupDir, req.RealmRoot, realms)
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	defer func() { _ = locks.Release() }()
	if err := verifyDissolveMemberRefs(req.RealmRoot, realms, doc.HedgeGroupID); err != nil {
		return EmergencyFlattenResult{}, err
	}
	if req.ForceVenueState {
		return runGroupForceVenueFlatten(ctx, groupForceReq{groupDir: groupDir, reg: reg, doc: doc, req: req, realms: realms})
	}
	return runGroupWALOfflineFlatten(ctx, groupWALFlattenReq{groupDir: groupDir, reg: reg, doc: doc, req: req, realms: realms})
}

type groupForceReq struct {
	groupDir string
	reg      *spec.Registry
	doc      HedgeGroupConfigDoc
	req      EmergencyFlattenRequest
	realms   []spec.Realm
}

func runGroupForceVenueFlatten(ctx context.Context, a groupForceReq) (EmergencyFlattenResult, error) {
	sent := 0
	remMap := make(map[spec.Realm]int, len(a.realms))
	byRealm := legsByRealm(a.doc)
	nowUs := time.Now().UTC().UnixMicro()
	slip := defaultSlippage(a.req.MaxSlippageBps)
	for _, r := range a.realms {
		legs := byRealm[r]
		ports, err := a.req.PortFactory(r, legs[0].InstrumentID.MarketType)
		if err != nil {
			return EmergencyFlattenResult{}, err
		}
		tr, offsetUs, err := prepareForceOnChain(ctx, forceSeedReq{realm: r, reg: a.reg, ports: ports, alert: a.req.AlertSink})
		if err != nil {
			return EmergencyFlattenResult{}, err
		}
		if err := cancelVenueOpenOrdersSigned(ctx, forceCancelReq{realm: r, ports: ports, tracker: tr, clockOffsetUs: offsetUs}); err != nil {
			return EmergencyFlattenResult{}, err
		}
		n, err := flattenForcePositions(ctx, forcePosReq{
			realm: r, reg: a.reg, exec: ports.Exec, signed: ports.Signed,
			onchain: tr, clockOffsetUs: offsetUs, slip: slip, nowUs: nowUs,
		})
		if err != nil {
			return EmergencyFlattenResult{}, err
		}
		rem, err := countRemainingBrokerPositions(ctx, ports.Exec)
		if err != nil {
			return EmergencyFlattenResult{}, err
		}
		sent += n
		remMap[r] = rem
	}
	_ = writeForceFlattenJSON(forceFlattenReportArgs{
		realmDir: a.groupDir, realm: a.realms[0], nowUs: nowUs, sent: sent, rem: sumRemainingMap(remMap),
	})
	return EmergencyFlattenResult{FlattenedOrders: sent, RemainingPositions: remMap, OfflinePath: true}, nil
}

type groupWALFlattenReq struct {
	groupDir string
	reg      *spec.Registry
	doc      HedgeGroupConfigDoc
	req      EmergencyFlattenRequest
	realms   []spec.Realm
}

func runGroupWALOfflineFlatten(ctx context.Context, a groupWALFlattenReq) (EmergencyFlattenResult, error) {
	snap, err := LoadAndVerifySnapshot(RealmSnapshotPath(a.groupDir))
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	interner := spec.NewMutableInternerFrom(nil)
	RestoreInternerFromEntries(interner, snap.InternedInstruments)
	hdr := WALHeader{Magic: walMagicGroup, Env: a.req.Realm.Env, HedgeGroupID: a.doc.HedgeGroupID}
	wal, recs, err := loadOrInitGroupWAL(a.groupDir, a.realms[0], snap, hdr)
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	defer func() { _ = wal.Close() }()
	st, coord, err := restoreOfflineGroupState(a, interner, snap, recs)
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	nowUs := time.Now().UTC().UnixMicro()
	coord.EntryHalted = true
	coord.EntryHaltReason = "emergency_flatten"
	coord.Reason = "emergency_flatten"
	_ = appendCoordinatorWALRecord(coordWALArgs{
		wal: wal, coord: coord, primary: a.realms[0], ingestSeq: snap.LastIngestSeq, nowUs: nowUs,
	})
	return executeGroupOfflinePortsFlatten(ctx, groupPortFlattenArgs{
		a: a, st: st, wal: wal, interner: interner, snap: snap, recs: recs, lastRec: restoreLastReconciledLedgerUs(snap, st), nowUs: nowUs,
	})
}

func restoreOfflineGroupState(a groupWALFlattenReq, interner spec.MutableInterner, snap RealmSnapshot, recs []WALRecord) (*runtime.RuntimeState, CoordinatorSnapshot, error) {
	marginRules := make(map[spec.VenueID]spec.MarginRule, len(a.realms))
	for _, r := range a.realms {
		marginRules[r.VenueID] = lookupMarginRule(a.req.AssetSpecProvider, r.VenueID)
	}
	rcfg := runtime.RunConfig{
		Mode: runtime.RunModeForensicReplay, Registry: a.reg, Interner: interner,
		DefaultRealm: a.realms[0], DefaultSleeveID: a.doc.Legs[0].SleeveID,
		InstrumentRealms:  groupInstrumentRealms(a.doc),
		ReportingCurrency: a.doc.ReportingCurrency, BarInterval: a.doc.BarInterval,
		AssetSpecProvider: a.req.AssetSpecProvider, MarginRules: marginRules,
	}
	st, err := runtime.NewRuntimeState(rcfg, noopFlattenStrategy{})
	if err != nil {
		return nil, CoordinatorSnapshot{}, err
	}
	if err := st.Restore(stateSnapshotFromRealmSnapshot(snap)); err != nil {
		return nil, CoordinatorSnapshot{}, err
	}
	coord, err := unmarshalCoordinatorRaw(snap.Coordinator, a.doc.HedgeGroupID)
	if err != nil {
		return nil, CoordinatorSnapshot{}, err
	}
	if err := replayOfflineGroupWALRecords(st, interner, &coord, recs); err != nil {
		return nil, CoordinatorSnapshot{}, err
	}
	return st, coord, nil
}

func replayOfflineGroupWALRecords(st *runtime.RuntimeState, interner spec.MutableInterner, coord *CoordinatorSnapshot, recs []WALRecord) error {
	for _, rec := range recs {
		if rec.Kind == WALKindCoord {
			*coord = CoordinatorSnapshot{}
			if err := jsonUnmarshalPayload(rec.PayloadJSON, coord); err != nil {
				return err
			}
			ensureCoordinatorMaps(coord)
			continue
		}
		f, isFact, err := DecodeWALRecordToFact(rec, interner)
		if err != nil {
			return err
		}
		if isFact {
			if _, err := runtime.Step(st, f); err != nil {
				return err
			}
		}
	}
	return nil
}

type groupPortFlattenArgs struct {
	a        groupWALFlattenReq
	st       *runtime.RuntimeState
	wal      *FramedLog
	interner spec.MutableInterner
	snap     RealmSnapshot
	recs     []WALRecord
	lastRec  map[spec.Realm]int64
	nowUs    int64
}

func executeGroupOfflinePortsFlatten(ctx context.Context, g groupPortFlattenArgs) (EmergencyFlattenResult, error) {
	byRealm := legsByRealm(g.a.doc)
	sent := 0
	remMap := make(map[spec.Realm]int, len(g.a.realms))
	slip := defaultSlippage(g.a.req.MaxSlippageBps)
	for _, r := range g.a.realms {
		ids := legIDs(byRealm[r])
		ports, err := g.a.req.PortFactory(r, ids[0].MarketType)
		if err != nil {
			return EmergencyFlattenResult{}, err
		}
		tr, offsetUs, err := seedGroupOfflineMember(ctx, g, r, ports)
		if err != nil {
			return EmergencyFlattenResult{}, err
		}
		if err := waitOfflineMemberInflight(ctx, offlineWaitReq{
			ports: ports, reg: g.a.reg, st: g.st, realm: r, offsetUs: offsetUs,
		}); err != nil {
			return EmergencyFlattenResult{}, err
		}
		s2 := &Step2Context{
			Realm: r, State: g.st, WAL: g.wal, Interner: g.interner, Registry: g.a.reg,
			Exec: ports.Exec, Signed: ports.Signed, OnChain: tr, ClockOffsetUs: offsetUs,
			AlertSink: g.a.req.AlertSink, Universe: ids, LastReconciledLedgerUs: g.lastRec,
		}
		if err := RunStep2Reconcile(ctx, s2); err != nil {
			return EmergencyFlattenResult{}, err
		}
		n, err := executeStateFlatten(ctx, flattenCtx{
			realm: r, state: g.st, wal: g.wal, interner: g.interner, reg: g.a.reg,
			exec: ports.Exec, signed: ports.Signed, onchain: tr, clockOffsetUs: s2.ClockOffsetUs,
			alert: g.a.req.AlertSink, slip: slip, nowUs: g.nowUs, sleeveID: g.a.doc.Legs[0].SleeveID,
		})
		if err != nil {
			return EmergencyFlattenResult{}, err
		}
		rem, err := countRemainingBrokerPositions(ctx, ports.Exec)
		if err != nil {
			return EmergencyFlattenResult{}, err
		}
		sent += n
		remMap[r] = rem
	}
	return EmergencyFlattenResult{FlattenedOrders: sent, RemainingPositions: remMap, OfflinePath: true}, nil
}

func seedGroupOfflineMember(ctx context.Context, g groupPortFlattenArgs, r spec.Realm, ports VenuePorts) (*OnChainCLOBTracker, int64, error) {
	if ports.Signed == nil || !IsOnChainCLOBVenue(g.a.reg, r.VenueID) {
		return nil, 0, nil
	}
	tr, offsetUs, err := seedTrackerForOffline(ctx, offlineSeedReq{Exec: ports.Exec, Snap: g.snap, Recs: g.recs, Venue: r.VenueID})
	if err != nil {
		sendAlert(ctx, g.a.req.AlertSink, AlertEvent{
			Severity: "CRITICAL", Code: "clock_drift", Message: err.Error(),
			Realm: r, AvailUs: time.Now().UTC().UnixMicro(), Correlation: spec.CorrelationEnvelope{Realm: r},
		})
		return nil, 0, err
	}
	return tr, offsetUs, nil
}

func sumRemainingMap(m map[spec.Realm]int) int {
	tot := 0
	for _, v := range m {
		tot += v
	}
	return tot
}
