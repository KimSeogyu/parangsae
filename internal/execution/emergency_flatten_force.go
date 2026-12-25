package execution

import (
	"context"
	"time"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type offlineWaitReq struct {
	ports    VenuePorts
	reg      *spec.Registry
	st       *runtime.RuntimeState
	realm    spec.Realm
	offsetUs int64
}

func waitOfflineMemberInflight(ctx context.Context, r offlineWaitReq) error {
	if r.ports.Signed == nil || !IsOnChainCLOBVenue(r.reg, r.realm.VenueID) {
		return nil
	}
	return WaitInflightExpired(ctx, WaitInflightReq{
		NowFn:         func() int64 { return time.Now().UTC().UnixMicro() },
		ClockOffsetUs: r.offsetUs, Orders: r.st.WorkingOrders(), Realm: r.realm,
	})
}

type forceCancelReq struct {
	realm         spec.Realm
	ports         VenuePorts
	tracker       *OnChainCLOBTracker
	clockOffsetUs int64
}

func cancelVenueOpenOrdersSigned(ctx context.Context, r forceCancelReq) error {
	openOrders, err := r.ports.Exec.QueryOpenOrders(ctx, nil)
	if err != nil {
		return err
	}
	nowUs := time.Now().UTC().UnixMicro()
	for _, oo := range openOrders {
		if r.tracker != nil && r.ports.Signed != nil {
			nonce, err := r.tracker.NextCancelNonce(nowUs, r.clockOffsetUs)
			if err != nil {
				return err
			}
			tx, err := r.ports.Signed.PrepareAndSignCancel(CancelOrderReq{
				Realm: r.realm, InstrumentID: oo.InstrumentID, ClientOrderID: oo.ClientOrderID, VenueOrderID: oo.VenueOrderID, Nonce: nonce,
			})
			if err != nil {
				return err
			}
			_, _ = r.ports.Signed.BroadcastSigned(ctx, tx)
			continue
		}
		_ = r.ports.Exec.CancelOrder(ctx, CancelOrderReq{
			Realm: r.realm, InstrumentID: oo.InstrumentID, ClientOrderID: oo.ClientOrderID, VenueOrderID: oo.VenueOrderID,
		})
	}
	return nil
}

func submitForceReduceOnlySigned(ctx context.Context, r forcePosReq, req SubmitOrderReq) error {
	if r.signed != nil && r.onchain != nil {
		nonce, exp, err := r.onchain.NextOrderNonce(r.nowUs, r.clockOffsetUs)
		if err != nil {
			return err
		}
		req.Nonce, req.ExpiresAfterMs = nonce, exp
		tx, err := r.signed.PrepareAndSignOrder(req)
		if err != nil {
			return err
		}
		_, err = r.signed.BroadcastSigned(ctx, tx)
		return err
	}
	_, err := r.exec.SubmitOrder(ctx, req)
	return err
}

type forceSeedReq struct {
	realm spec.Realm
	reg   *spec.Registry
	ports VenuePorts
	alert AlertSink
}

func prepareForceOnChain(ctx context.Context, r forceSeedReq) (*OnChainCLOBTracker, int64, error) {
	if r.ports.Signed == nil || !IsOnChainCLOBVenue(r.reg, r.realm.VenueID) {
		return nil, 0, nil
	}
	tr, offsetUs, err := seedTrackerForOffline(ctx, offlineSeedReq{Exec: r.ports.Exec, Venue: r.realm.VenueID})
	if err != nil {
		sendAlert(ctx, r.alert, AlertEvent{
			Severity: "CRITICAL", Code: "clock_drift", Message: err.Error(),
			Realm: r.realm, AvailUs: time.Now().UTC().UnixMicro(), Correlation: spec.CorrelationEnvelope{Realm: r.realm},
		})
		return nil, 0, err
	}
	return tr, offsetUs, nil
}

type flattenRestoreReq struct {
	reg      *spec.Registry
	interner spec.MutableInterner
	snap     RealmSnapshot
	recs     []WALRecord
	realm    spec.Realm
	provider spec.AssetSpecProvider
}

func restoreOfflineFlattenState(r flattenRestoreReq) (*runtime.RuntimeState, error) {
	marginRules := map[spec.VenueID]spec.MarginRule{
		r.realm.VenueID: lookupMarginRule(r.provider, r.realm.VenueID),
	}
	rcfg := runtime.RunConfig{
		Mode: runtime.RunModeForensicReplay, Registry: r.reg, Interner: r.interner,
		DefaultRealm: r.realm, DefaultSleeveID: "DEFAULT",
		AssetSpecProvider: r.provider, MarginRules: marginRules,
	}
	st, err := runtime.NewRuntimeState(rcfg, noopFlattenStrategy{})
	if err != nil {
		return nil, err
	}
	if err := st.Restore(stateSnapshotFromRealmSnapshot(r.snap)); err != nil {
		return nil, err
	}
	if err := replaySingleRealmStep1(st, r.interner, r.recs); err != nil {
		return nil, err
	}
	return st, nil
}
