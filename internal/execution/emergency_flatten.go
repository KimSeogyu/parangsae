package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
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
	ports, err := req.PortFactory(req.Realm, req.MarketType)
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	if err := cancelVenueOpenOrders(ctx, req.Realm, ports.Exec); err != nil {
		return EmergencyFlattenResult{}, err
	}
	nowUs := time.Now().UTC().UnixMicro()
	sent, err := flattenForcePositions(ctx, forcePosReq{
		realm: req.Realm, reg: reg, exec: ports.Exec, slip: defaultSlippage(req.MaxSlippageBps), nowUs: nowUs,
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

func cancelVenueOpenOrders(ctx context.Context, realm spec.Realm, exec ExecutionPort) error {
	openOrders, err := exec.QueryOpenOrders(ctx, nil)
	if err != nil {
		return err
	}
	for _, oo := range openOrders {
		_ = exec.CancelOrder(ctx, CancelOrderReq{
			Realm: realm, InstrumentID: oo.InstrumentID, ClientOrderID: oo.ClientOrderID, VenueOrderID: oo.VenueOrderID,
		})
	}
	return nil
}

type forcePosReq struct {
	realm spec.Realm
	reg   *spec.Registry
	exec  ExecutionPort
	slip  fixed.Bps
	nowUs int64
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
		if _, err := r.exec.SubmitOrder(ctx, SubmitOrderReq{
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

type forceFlattenReportArgs struct {
	realmDir string
	realm    spec.Realm
	nowUs    int64
	sent     int
	rem      int
}

func writeForceFlattenJSON(a forceFlattenReportArgs) error {
	raw, err := json.Marshal(struct {
		Realm              string `json:"realm"`
		AvailUs            int64  `json:"avail_us"`
		FlattenedOrders    int    `json:"flattened_orders"`
		RemainingPositions int    `json:"remaining_positions"`
	}{Realm: a.realm.String(), AvailUs: a.nowUs, FlattenedOrders: a.sent, RemainingPositions: a.rem})
	if err != nil {
		return err
	}
	return forward.WriteFileAtomic(filepath.Join(a.realmDir, "force_venue_flatten.json"), raw, 0o600, 0o700)
}

func walHeaderFromSnapshot(realm spec.Realm, snap RealmSnapshot) WALHeader {
	hdr := WALHeader{Env: realm.Env, Venue: realm.VenueID, Account: realm.AccountID}
	if len(snap.Sleeves) == 0 {
		return hdr
	}
	hdr.Sleeves = make(map[string]WALSleeveHeader, len(snap.Sleeves))
	for sid, ss := range snap.Sleeves {
		hdr.Sleeves[sid] = WALSleeveHeader{
			StrategyID: ss.StrategyID, CanonicalSpecSHA256: ss.CanonicalSpecSHA256,
			StrategyCodeSHA256: ss.StrategyCodeSHA256,
		}
	}
	return hdr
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
		wal: wal, recs: recs, reg: reg, interner: interner, snap: snap, req: req, exec: ports.Exec, ids: ids,
	})
}

func openFlattenPorts(req EmergencyFlattenRequest, ids []spec.InstrumentID) (VenuePorts, error) {
	mkt := req.MarketType
	if mkt == "" && len(ids) > 0 {
		mkt = ids[0].MarketType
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
	exec     ExecutionPort
	ids      []spec.InstrumentID
}

func runSingleOfflineFlatten(ctx context.Context, r offlineSingleReq) (EmergencyFlattenResult, error) {
	st, err := restoreOfflineFlattenState(flattenRestoreReq{reg: r.reg, interner: r.interner, snap: r.snap, recs: r.recs, realm: r.req.Realm})
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	s2 := &Step2Context{
		Realm: r.req.Realm, State: st, WAL: r.wal, Interner: r.interner, Registry: r.reg,
		Exec: r.exec, AlertSink: r.req.AlertSink, Universe: r.ids, LastReconciledLedgerUs: restoreLastReconciledLedgerUs(r.snap, st),
	}
	if err := RunStep2Reconcile(ctx, s2); err != nil {
		return EmergencyFlattenResult{}, err
	}
	nowUs := time.Now().UTC().UnixMicro()
	sent, err := executeStateFlatten(ctx, flattenCtx{
		realm: r.req.Realm, state: st, wal: r.wal, interner: r.interner, reg: r.reg,
		exec: r.exec, alert: r.req.AlertSink, slip: defaultSlippage(r.req.MaxSlippageBps), nowUs: nowUs,
	})
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	rem, err := countRemainingBrokerPositions(ctx, r.exec)
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	return EmergencyFlattenResult{
		FlattenedOrders: sent, RemainingPositions: map[spec.Realm]int{r.req.Realm: rem}, OfflinePath: true,
	}, nil
}
