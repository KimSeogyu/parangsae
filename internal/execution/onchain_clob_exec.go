package execution

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type onchainFactStep struct {
	fact       timeline.Fact
	walKind    string
	stateAfter spec.OrderState
}

type onchainOutcomeReq struct {
	realm   spec.Realm
	sleeve  string
	cid     string
	key     uint32
	nonce   uint64
	nowUs   int64
	control uint8
}

func refreshClockOffset(ctx context.Context, exec ExecutionPort, curOffset, nowUs int64) (int64, error) {
	if exec == nil {
		return curOffset, nil
	}
	tp, ok := exec.(ServerTimePort)
	if !ok {
		return curOffset, nil
	}
	srvMs, err := tp.ServerTimeMs(ctx)
	if err != nil {
		return curOffset, err
	}
	return srvMs*1000 - nowUs, nil
}

func isVenueOrderReject(err error) (string, bool) {
	var rej *VenueRejectError
	if errors.As(err, &rej) {
		if rej.Code != "" {
			return rej.Code, true
		}
		return ErrOrderRejected.Error(), true
	}
	if errors.Is(err, ErrOrderRejected) {
		return ErrOrderRejected.Error(), true
	}
	return "", false
}

func buildBroadcastSubmitSteps(a onchainOutcomeReq, resp SubmitOrderResp, err error) []onchainFactStep {
	ts := timeline.Timestamps{SourceEvent: a.nowUs, SourceAvailable: a.nowUs, LocalReceived: a.nowUs}
	if err != nil {
		if code, isRej := isVenueOrderReject(err); isRej {
			return []onchainFactStep{{
				fact: timeline.NewControlFact(ts, timeline.FactOrderReject, a.key, timeline.ControlMeta{
					ControlSource: timeline.ControlSourceReconcile, RealmKey: a.realm.String(),
					SleeveID: a.sleeve, ClientOrderID: a.cid, ReasonCode: code,
				}),
				walKind: WALKindEvent, stateAfter: spec.StateRejected,
			}}
		}
		return []onchainFactStep{{
			fact: timeline.NewControlFact(ts, timeline.FactOrderUnknown, a.key, timeline.ControlMeta{
				ControlSource: a.control, OrderAction: timeline.OrderActionSubmit,
				RealmKey: a.realm.String(), SleeveID: a.sleeve, ClientOrderID: a.cid,
			}),
			walKind: WALKindEvent, stateAfter: spec.StateUnknownSubmit,
		}}
	}
	steps := []onchainFactStep{{
		fact: timeline.NewControlFact(ts, timeline.FactOrderBroadcastAccepted, a.key, timeline.ControlMeta{
			ControlSource: a.control, RealmKey: a.realm.String(),
			SleeveID: a.sleeve, ClientOrderID: a.cid, Nonce: a.nonce,
		}),
		walKind: WALKindEvent, stateAfter: spec.StateSubmitted,
	}}
	if resp.VenueOrderID != "" {
		steps = append(steps, onchainFactStep{
			fact: timeline.NewControlFact(ts, timeline.FactOrderAck, a.key, timeline.ControlMeta{
				ControlSource: timeline.ControlSourceReconcile, RealmKey: a.realm.String(),
				SleeveID: a.sleeve, ClientOrderID: a.cid, VenueOrderID: resp.VenueOrderID,
			}),
			walKind: WALKindEvent, stateAfter: spec.StateAcked,
		})
	}
	return steps
}

func buildBroadcastCancelSteps(a onchainOutcomeReq, err error) ([]onchainFactStep, bool) {
	ts := timeline.Timestamps{SourceEvent: a.nowUs, SourceAvailable: a.nowUs, LocalReceived: a.nowUs}
	if err == nil {
		return []onchainFactStep{{
			fact: timeline.NewControlFact(ts, timeline.FactCancelBroadcastAccepted, a.key, timeline.ControlMeta{
				ControlSource: a.control, RealmKey: a.realm.String(),
				SleeveID: a.sleeve, ClientOrderID: a.cid, Nonce: a.nonce,
			}),
			walKind: WALKindEvent, stateAfter: spec.StateCancelPending,
		}}, false
	}
	if errors.Is(err, ErrCancelRejected) {
		return []onchainFactStep{{
			fact: timeline.NewControlFact(ts, timeline.FactOrderCancelReject, a.key, timeline.ControlMeta{
				ControlSource: timeline.ControlSourceReconcile, RealmKey: a.realm.String(),
				SleeveID: a.sleeve, ClientOrderID: a.cid, ReasonCode: err.Error(),
			}),
			walKind: WALKindEvent, stateAfter: spec.StateAcked,
		}}, false
	}
	if errors.Is(err, ErrOrderNotFound) {
		return nil, true
	}
	return []onchainFactStep{{
		fact: timeline.NewControlFact(ts, timeline.FactOrderUnknown, a.key, timeline.ControlMeta{
			ControlSource: a.control, OrderAction: timeline.OrderActionCancel,
			RealmKey: a.realm.String(), SleeveID: a.sleeve, ClientOrderID: a.cid,
		}),
		walKind: WALKindEvent, stateAfter: spec.StateUnknownCancel,
	}}, false
}

type onchainSchedReq struct {
	Realm         spec.Realm
	Exec          ExecutionPort
	Signed        SignedOrderPort
	Tracker       *OnChainCLOBTracker
	Nonces        map[spec.VenueID]uint64
	ClockOffsetUs int64
	NowUs         int64
	CommitFn      func(timeline.Fact, string, spec.OrderState) error
	FallbackFn    func(string)
}

func dispatchOnChainScheduleCancel(ctx context.Context, r onchainSchedReq) error {
	if r.Tracker == nil || r.Signed == nil {
		return nil
	}
	plan, tx, ok := prepareSignedSchedCancelTx(r)
	if !ok {
		return nil
	}
	ts := timeline.Timestamps{SourceEvent: r.NowUs, SourceAvailable: r.NowUs, LocalReceived: r.NowUs}
	f := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, ReasonCode: "schedule_cancel_dispatched",
		RealmKey: r.Realm.String(), Nonce: plan.Nonce,
	})
	if err := r.CommitFn(f, WALKindEvent, spec.StateNone); err != nil {
		return err
	}
	if r.Nonces != nil {
		r.Nonces[r.Realm.VenueID] = r.Tracker.LastNonce()
	}
	if _, berr := r.Signed.BroadcastSigned(ctx, tx); berr != nil {
		invokeSchedFallback(r.FallbackFn, berr.Error())
		if r.Exec != nil {
			_, _ = r.Exec.QueryOpenOrders(ctx, nil)
		}
	}
	return nil
}

func prepareSignedSchedCancelTx(r onchainSchedReq) (ScheduleCancelPlan, SignedTx, bool) {
	plan, allowed, err := r.Tracker.PrepareScheduleCancel(r.NowUs, r.ClockOffsetUs, OnChainScheduleCancelMinMs)
	if err != nil {
		invokeSchedFallback(r.FallbackFn, err.Error())
		return ScheduleCancelPlan{}, SignedTx{}, false
	}
	if !allowed {
		invokeSchedFallback(r.FallbackFn, "schedule_cancel_daily_cap_reached")
		return ScheduleCancelPlan{}, SignedTx{}, false
	}
	tx, err := r.Signed.PrepareAndSignScheduleCancel(plan.Nonce, plan.DeadlineMs)
	if err != nil {
		invokeSchedFallback(r.FallbackFn, err.Error())
		return ScheduleCancelPlan{}, SignedTx{}, false
	}
	return plan, tx, true
}

func invokeSchedFallback(fn func(string), msg string) {
	if fn != nil {
		fn(msg)
	}
}

type offlineSeedReq struct {
	Exec  ExecutionPort
	Snap  RealmSnapshot
	Recs  []WALRecord
	Venue spec.VenueID
}

func seedTrackerForOffline(ctx context.Context, r offlineSeedReq) (*OnChainCLOBTracker, int64, error) {
	nowUs := time.Now().UTC().UnixMicro()
	tr := NewOnChainCLOBTracker(0, "", 0)
	tr.RestoreFromStep1(r.Snap, r.Recs, r.Venue, nowUs)
	offsetUs, err := refreshClockOffset(ctx, r.Exec, 0, nowUs)
	if err != nil {
		return tr, offsetUs, err
	}
	if err := ValidateClockOffset(offsetUs); err != nil {
		return tr, offsetUs, err
	}
	estMs := EstimatedServerMs(nowUs, offsetUs)
	if estMs > 0 {
		tr.SeedNonce(uint64(estMs))
	}
	return tr, offsetUs, nil
}

func flattenNowFn(fc flattenCtx) func() int64 {
	if fc.nowFn != nil {
		return fc.nowFn
	}
	return func() int64 { return time.Now().UTC().UnixMicro() }
}

func flattenSleeveID(sid string) string {
	if sid == "" {
		return "DEFAULT"
	}
	return sid
}

func ResolveWorkingClientOrderID(st *runtime.RuntimeState, reg *spec.Registry, realm spec.Realm, incoming string) string {
	if st == nil || incoming == "" {
		return incoming
	}
	if wo, ok := st.OrderIncludingTerminal(incoming); ok && wo.Realm == realm {
		return incoming
	}
	if !IsOnChainCLOBVenue(reg, realm.VenueID) {
		return incoming
	}
	for _, wo := range st.WorkingOrders() {
		if wo.Realm != realm {
			continue
		}
		if norm, err := NormalizeCloid128(wo.ClientOrderID); err == nil && strings.EqualFold(norm, incoming) {
			return wo.ClientOrderID
		}
	}
	return incoming
}

func resolveFeedFactCloid(st *runtime.RuntimeState, reg *spec.Registry, realm spec.Realm, f timeline.Fact) timeline.Fact {
	meta, ok := f.ControlMeta()
	if !ok || meta.ClientOrderID == "" {
		return f
	}
	resolved := ResolveWorkingClientOrderID(st, reg, realm, meta.ClientOrderID)
	if resolved == meta.ClientOrderID {
		return f
	}
	meta.ClientOrderID = resolved
	out := timeline.NewControlFact(f.TS, f.Kind, f.InstrumentKey, meta)
	out.Flags = f.Flags
	return out
}
