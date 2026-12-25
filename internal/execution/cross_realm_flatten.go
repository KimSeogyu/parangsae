package execution

import (
	"context"
	"errors"
	"fmt"
	"os"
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
			exec: h.ports[r].Exec, alert: h.cfg.AlertSink, slip: slip, nowUs: nowUs,
			sleeveID: h.doc.Legs[0].SleeveID,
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
		if err := cancelVenueOpenOrders(ctx, r, ports.Exec); err != nil {
			return EmergencyFlattenResult{}, err
		}
		n, err := flattenForcePositions(ctx, forcePosReq{realm: r, reg: a.reg, exec: ports.Exec, slip: slip, nowUs: nowUs})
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
		a: a, st: st, wal: wal, interner: interner, lastRec: restoreLastReconciledLedgerUs(snap, st), nowUs: nowUs,
	})
}

func restoreOfflineGroupState(a groupWALFlattenReq, interner spec.MutableInterner, snap RealmSnapshot, recs []WALRecord) (*runtime.RuntimeState, CoordinatorSnapshot, error) {
	marginRules := make(map[spec.VenueID]spec.MarginRule, len(a.realms))
	for _, r := range a.realms {
		marginRules[r.VenueID] = lookupMarginRule(a.req.AssetSpecProvider, r.VenueID)
	}
	rcfg := runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: a.reg, Interner: interner,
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
		s2 := &Step2Context{
			Realm: r, State: g.st, WAL: g.wal, Interner: g.interner, Registry: g.a.reg,
			Exec: ports.Exec, AlertSink: g.a.req.AlertSink, Universe: ids, LastReconciledLedgerUs: g.lastRec,
		}
		if err := RunStep2Reconcile(ctx, s2); err != nil {
			return EmergencyFlattenResult{}, err
		}
		n, err := executeStateFlatten(ctx, flattenCtx{
			realm: r, state: g.st, wal: g.wal, interner: g.interner, reg: g.a.reg,
			exec: ports.Exec, alert: g.a.req.AlertSink, slip: slip, nowUs: g.nowUs,
			sleeveID: g.a.doc.Legs[0].SleeveID,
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

func sumRemainingMap(m map[spec.Realm]int) int {
	tot := 0
	for _, v := range m {
		tot += v
	}
	return tot
}

func verifyGroupWALFlatForDissolve(a groupFlatCheckArgs, snap RealmSnapshot) error {
	segs, err := ListRotatedSegments(RealmWALDir(a.groupDir), "group")
	if err != nil {
		return err
	}
	walPath := HedgeGroupWALPath(a.groupDir)
	_, walErr := os.Lstat(walPath)
	if len(segs) == 0 && errors.Is(walErr, os.ErrNotExist) {
		return nil
	} else if walErr != nil && !errors.Is(walErr, os.ErrNotExist) {
		return walErr
	}
	recs, err := readWALRecordsAfterWithPrefix(a.groupDir, "group", walPath, snap.SnapshotWALSeq)
	if err != nil {
		return err
	}
	if len(recs) == 0 {
		return nil
	}
	interner := spec.NewMutableInternerFrom(nil)
	RestoreInternerFromEntries(interner, snap.InternedInstruments)
	reg, err := loadConfigRegistry(a.cfg.SpecDir, a.cfg.Registry)
	if err != nil {
		return err
	}
	st, _, err := restoreOfflineGroupState(groupWALFlattenReq{
		groupDir: a.groupDir, reg: reg, doc: a.doc, realms: a.realms,
	}, interner, snap, recs)
	if err != nil {
		return err
	}
	if len(st.WorkingOrders()) > 0 {
		return UsageError(fmt.Sprintf("cannot dissolve %s: uncompacted WAL has %d working/unknown order(s)", a.doc.HedgeGroupID, len(st.WorkingOrders())))
	}
	postSnap, err := st.Snapshot()
	if err != nil {
		return err
	}
	outSnap := RealmSnapshot{WorkingOrders: postSnap.WorkingOrders, Accounts: postSnap.Accounts}
	if !isSnapshotFlat(outSnap) {
		return UsageError(fmt.Sprintf("cannot dissolve %s: uncompacted WAL has non-flat positions or orders", a.doc.HedgeGroupID))
	}
	return nil
}
