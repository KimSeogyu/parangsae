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

func RunEmergencyFlatten(ctx context.Context, req EmergencyFlattenRequest) (EmergencyFlattenResult, error) {
	if !req.ReduceOnly || req.RealmRoot == "" || (req.SpecDir == "" && req.Registry == nil) || req.PortFactory == nil {
		return EmergencyFlattenResult{}, UsageError("invalid or incomplete EmergencyFlattenRequest")
	}
	if err := validateGroupMembershipForFlatten(req); err != nil {
		return EmergencyFlattenResult{}, err
	}
	realmDir := RealmDir(req.RealmRoot, req.Realm)
	if resp, alive, err := tryCallFlattenIPC(ctx, RealmSockPath(realmDir), req); alive {
		return handleAliveFlattenIPC(req, resp, err)
	}
	if req.HedgeGroupPath != "" {
		reg, err := loadConfigRegistry(req.SpecDir, req.Registry)
		if err != nil {
			return EmergencyFlattenResult{}, err
		}
		return runGroupOfflineFlatten(ctx, reg, req)
	}
	if err := CheckHedgeGroupRefAbsent(realmDir); err != nil {
		return EmergencyFlattenResult{}, err
	}
	return runOfflineEmergencyFlatten(ctx, realmDir, req)
}

func validateGroupMembershipForFlatten(req EmergencyFlattenRequest) error {
	if req.HedgeGroupPath == "" {
		return nil
	}
	doc, err := ParseHedgeGroupConfig(req.HedgeGroupPath, req.Realm.Env)
	if err != nil {
		return err
	}
	if !groupHasMemberRealm(doc, req.Realm) {
		return UsageError(fmt.Sprintf("realm %s is not a member of hedge group %q", req.Realm, doc.HedgeGroupID))
	}
	return nil
}

func handleAliveFlattenIPC(req EmergencyFlattenRequest, resp IPCFlattenResponse, err error) (EmergencyFlattenResult, error) {
	if req.ForceVenueState {
		return EmergencyFlattenResult{}, UsageError("--force-venue-state refused while live daemon owns realm.sock")
	}
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	return convertIPCFlattenResult(req.Realm, resp), nil
}

func tryCallFlattenIPC(ctx context.Context, sockPath string, req EmergencyFlattenRequest) (IPCFlattenResponse, bool, error) {
	if _, err := os.Lstat(sockPath); errors.Is(err, os.ErrNotExist) {
		return IPCFlattenResponse{}, false, nil
	}
	slip := req.MaxSlippageBps
	if slip.Int64() == 0 {
		slip = fixed.MustBps(500)
	}
	resp, err := CallRealmIPC(ctx, sockPath, IPCFlattenRequest{
		Cmd: "EMERGENCY_FLATTEN", ReduceOnly: true, ForceVenueState: req.ForceVenueState, MaxSlippageBps: slip.Int64(),
	})
	if err != nil {
		return IPCFlattenResponse{}, false, err
	}
	if !resp.OK || resp.Error != "" {
		return resp, true, UsageError(fmt.Sprintf("IPC flatten failed: %s", resp.Error))
	}
	return resp, true, nil
}

func convertIPCFlattenResult(realm spec.Realm, resp IPCFlattenResponse) EmergencyFlattenResult {
	rem := make(map[spec.Realm]int, len(resp.RemainingPositions))
	for k, v := range resp.RemainingPositions {
		if r, err := spec.ParseRealm(k); err == nil {
			rem[r] = v
		}
	}
	if _, ok := rem[realm]; !ok {
		rem[realm] = 0
	}
	return EmergencyFlattenResult{FlattenedOrders: resp.FlattenedOrders, RemainingPositions: rem, OfflinePath: false}
}

func runOfflineEmergencyFlatten(ctx context.Context, realmDir string, req EmergencyFlattenRequest) (EmergencyFlattenResult, error) {
	if err := EnsureRealmDirs(realmDir); err != nil {
		return EmergencyFlattenResult{}, err
	}
	lock, err := AcquireRealmLock(realmDir)
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	defer func() { _ = lock.Release() }()
	reg, err := loadConfigRegistry(req.SpecDir, req.Registry)
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	if req.ForceVenueState {
		return runForceVenueFlatten(ctx, realmDir, reg, req)
	}
	return runWALBackedOfflineFlatten(ctx, realmDir, reg, req)
}

func isTerminalState(s spec.OrderState) bool {
	return s == spec.StateFilled || s == spec.StateCanceled || s == spec.StateRejected
}

func runForceVenueFlatten(ctx context.Context, realmDir string, reg *spec.Registry, req EmergencyFlattenRequest) (EmergencyFlattenResult, error) {
	if req.Realm.VenueID == spec.VenueIDBinance && req.MarketType == "" {
		return EmergencyFlattenResult{}, UsageError("--market-type required with --force-venue-state on BINANCE")
	}
	mkt := req.MarketType
	if mkt == "" && req.Realm.VenueID == spec.VenueIDHyperliquid {
		mkt = spec.MarketPerp
	}
	ports, err := req.PortFactory(req.Realm, mkt)
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	tr, offsetUs, err := prepareForceOnChain(ctx, forceSeedReq{realm: req.Realm, reg: reg, ports: ports, alert: req.AlertSink})
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	if err := cancelVenueOpenOrdersSigned(ctx, forceCancelReq{realm: req.Realm, ports: ports, tracker: tr, clockOffsetUs: offsetUs}); err != nil {
		return EmergencyFlattenResult{}, err
	}
	nowUs := time.Now().UTC().UnixMicro()
	sent, err := flattenForcePositions(ctx, forcePosReq{
		realm: req.Realm, reg: reg, exec: ports.Exec, signed: ports.Signed,
		onchain: tr, clockOffsetUs: offsetUs, slip: defaultSlippage(req.MaxSlippageBps), nowUs: nowUs,
	})
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	rem, err := countRemainingBrokerPositions(ctx, ports.Exec)
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	_ = writeForceFlattenJSON(forceFlattenReportArgs{realmDir: realmDir, realm: req.Realm, nowUs: nowUs, sent: sent, rem: rem})
	sendAlert(ctx, req.AlertSink, AlertEvent{
		Severity: "WARN", Code: "force_venue_flatten",
		Message: fmt.Sprintf("force venue flatten on %s orders=%d remaining=%d", req.Realm, sent, rem),
		Realm:   req.Realm, AvailUs: nowUs,
		Correlation: spec.CorrelationEnvelope{Realm: req.Realm},
	})
	return EmergencyFlattenResult{
		FlattenedOrders: sent, RemainingPositions: map[spec.Realm]int{req.Realm: rem}, OfflinePath: true,
	}, nil
}

type forcePosReq struct {
	realm         spec.Realm
	reg           *spec.Registry
	exec          ExecutionPort
	signed        SignedOrderPort
	onchain       *OnChainCLOBTracker
	clockOffsetUs int64
	slip          fixed.Bps
	nowUs         int64
}

func flattenForcePositions(ctx context.Context, r forcePosReq) (int, error) {
	bal, positions, err := r.exec.QueryAccountState(ctx, nil)
	if err != nil {
		return 0, err
	}
	sent := 0
	for i, pos := range positions {
		if pos.SignedQty.IsZero() {
			continue
		}
		side, qty := flattenSideAndQty(pos.SignedQty)
		markPx := pos.MarkPrice
		if m := bal.Marks[pos.InstrumentID].Price; m.Sign() > 0 {
			markPx = m
		}
		px := resolveFlattenLimitPx(flattenPxReq{
			reg: r.reg, id: pos.InstrumentID, side: side, mark: markPx,
			fallback: pos.MarkPrice, slippage: r.slip, nowUs: r.nowUs,
		})
		cid := runtime.DeriveExternalClientOrderID(r.realm, "FORCE", uint64(i+1))
		if err := submitForceReduceOnlySigned(ctx, r, SubmitOrderReq{
			Realm: r.realm, InstrumentID: pos.InstrumentID, ClientOrderID: cid,
			Side: side, OrderType: spec.OrderLimit, TIF: spec.TIFIOC, Qty: qty,
			LimitPrice: px, MarkPrice: markPx, MaxSlippageBps: r.slip, ReduceOnly: true,
		}); err != nil {
			return sent, err
		}
		sent++
	}
	return sent, nil
}

func runWALBackedOfflineFlatten(ctx context.Context, realmDir string, reg *spec.Registry, req EmergencyFlattenRequest) (EmergencyFlattenResult, error) {
	snap, err := LoadAndVerifySnapshot(RealmSnapshotPath(realmDir))
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	interner := spec.NewMutableInternerFrom(nil)
	RestoreInternerFromEntries(interner, snap.InternedInstruments)
	wal, recs, err := loadOrInitRealmWAL(realmDir, snap, walHeaderFromSnapshot(req.Realm, snap))
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	defer func() { _ = wal.Close() }()
	ids := collectInstrumentsFromInterner(snap.InternedInstruments)
	ports, err := openFlattenPorts(req, ids)
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	if len(snap.Sleeves) > 0 {
		return runMultiOfflineFlatten(ctx, multiFlattenReq{
			wal: wal, recs: recs, reg: reg, interner: interner, snap: snap, req: req, exec: ports.Exec, ids: ids,
		})
	}
	return runSingleOfflineFlatten(ctx, offlineSingleReq{
		wal: wal, recs: recs, reg: reg, interner: interner, snap: snap, req: req, ports: ports, ids: ids,
	})
}

func openFlattenPorts(req EmergencyFlattenRequest, ids []spec.InstrumentID) (VenuePorts, error) {
	mkt := req.MarketType
	if mkt == "" && len(ids) > 0 {
		mkt = ids[0].MarketType
	}
	if mkt == "" && req.Realm.VenueID == spec.VenueIDHyperliquid {
		mkt = spec.MarketPerp
	}
	if mkt == "" && req.Realm.VenueID == spec.VenueIDBinance {
		return VenuePorts{}, UsageError("--market-type required on BINANCE when snapshot has no interned instruments")
	}
	return req.PortFactory(req.Realm, mkt)
}

type offlineSingleReq struct {
	wal      *FramedLog
	recs     []WALRecord
	reg      *spec.Registry
	interner spec.MutableInterner
	snap     RealmSnapshot
	req      EmergencyFlattenRequest
	ports    VenuePorts
	ids      []spec.InstrumentID
}

func runSingleOfflineFlatten(ctx context.Context, r offlineSingleReq) (EmergencyFlattenResult, error) {
	st, err := restoreOfflineFlattenState(flattenRestoreReq{
		reg: r.reg, interner: r.interner, snap: r.snap, recs: r.recs, realm: r.req.Realm, provider: r.req.AssetSpecProvider,
	})
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	var tr *OnChainCLOBTracker
	var offsetUs int64
	if r.ports.Signed != nil && IsOnChainCLOBVenue(r.reg, r.req.Realm.VenueID) {
		tr, offsetUs, err = seedTrackerForOffline(ctx, offlineSeedReq{Exec: r.ports.Exec, Snap: r.snap, Recs: r.recs, Venue: r.req.Realm.VenueID})
		if err != nil {
			sendAlert(ctx, r.req.AlertSink, AlertEvent{
				Severity: "CRITICAL", Code: "clock_drift", Message: err.Error(),
				Realm: r.req.Realm, AvailUs: time.Now().UTC().UnixMicro(), Correlation: spec.CorrelationEnvelope{Realm: r.req.Realm},
			})
			return EmergencyFlattenResult{}, err
		}
		if err := waitOfflineMemberInflight(ctx, offlineWaitReq{
			ports: r.ports, reg: r.reg, st: st, realm: r.req.Realm, offsetUs: offsetUs,
		}); err != nil {
			return EmergencyFlattenResult{}, err
		}
	}
	s2 := &Step2Context{
		Realm: r.req.Realm, State: st, WAL: r.wal, Interner: r.interner, Registry: r.reg,
		Exec: r.ports.Exec, Signed: r.ports.Signed, OnChain: tr, ClockOffsetUs: offsetUs,
		AlertSink: r.req.AlertSink, Universe: r.ids, LastReconciledLedgerUs: restoreLastReconciledLedgerUs(r.snap, st),
	}
	if err := RunStep2Reconcile(ctx, s2); err != nil {
		return EmergencyFlattenResult{}, err
	}
	nowUs := time.Now().UTC().UnixMicro()
	sent, err := executeStateFlatten(ctx, flattenCtx{
		realm: r.req.Realm, state: st, wal: r.wal, interner: r.interner, reg: r.reg,
		exec: r.ports.Exec, signed: r.ports.Signed, onchain: tr, clockOffsetUs: s2.ClockOffsetUs,
		alert: r.req.AlertSink, slip: defaultSlippage(r.req.MaxSlippageBps), nowUs: nowUs,
	})
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	rem, err := countRemainingBrokerPositions(ctx, r.ports.Exec)
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	return EmergencyFlattenResult{
		FlattenedOrders: sent, RemainingPositions: map[spec.Realm]int{r.req.Realm: rem}, OfflinePath: true,
	}, nil
}
