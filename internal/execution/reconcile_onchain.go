package execution

import (
	"context"
	"errors"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (c *Step2Context) syncStep2ClockOffset(ctx context.Context) error {
	nowUs := c.nowUs()
	offset, err := refreshClockOffset(ctx, c.Exec, c.ClockOffsetUs, nowUs)
	if err != nil {
		return err
	}
	c.ClockOffsetUs = offset
	if IsOnChainCLOBVenue(c.Registry, c.Realm.VenueID) {
		if derr := ValidateClockOffset(offset); derr != nil {
			_ = c.latchClockDriftHalt(ctx, derr.Error(), nowUs)
		}
	}
	return nil
}

func (c *Step2Context) latchClockDriftHalt(ctx context.Context, msg string, nowUs int64) error {
	if c.State != nil && c.State.HaltReasons(c.Realm)&runtime.HaltClockDrift != 0 {
		return nil
	}
	if err := c.commitAndStepControl(BuildClockDriftHaltFact(c.Realm, timeline.ControlSourceReconcile, nowUs), WALKindHalt, spec.StateNone); err != nil {
		return err
	}
	_ = c.dropMultiQueueOnHalt(nowUs)
	sendAlert(ctx, c.AlertSink, AlertEvent{
		Severity: "CRITICAL", Code: "clock_drift", Message: msg,
		Realm: c.Realm, AvailUs: nowUs, Correlation: spec.CorrelationEnvelope{Realm: c.Realm},
	})
	return nil
}

func (c *Step2Context) dispatchSignedSurvivingCancel(ctx context.Context, wo runtime.WorkingOrderView, nowUs int64) error {
	nonce, err := c.OnChain.NextCancelNonce(nowUs, c.ClockOffsetUs)
	if err != nil {
		_ = c.latchClockDriftHalt(ctx, err.Error(), nowUs)
		return nil
	}
	req := CancelOrderReq{
		Realm: c.Realm, InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
		VenueOrderID: wo.VenueOrderID, Nonce: nonce,
	}
	tx, err := c.Signed.PrepareAndSignCancel(req)
	if err != nil {
		return err
	}
	key := c.Interner.Intern(wo.InstrumentID, "")
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, OrderAction: timeline.OrderActionCancel,
		CancelStage: timeline.CancelStageDispatched, CancelSticky: wo.CancelSticky, Nonce: nonce,
		RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
	})
	if err := c.commitAndStepControl(f, WALKindPreSubmit, spec.StateCancelSigned); err != nil {
		return err
	}
	_, berr := c.Signed.BroadcastSigned(ctx, tx)
	steps, needQ := buildBroadcastCancelSteps(onchainOutcomeReq{
		realm: c.Realm, sleeve: wo.SleeveID, cid: wo.ClientOrderID, key: key,
		nonce: nonce, nowUs: nowUs, control: timeline.ControlSourceReconcile,
	}, berr)
	if needQ {
		if rep, qerr := c.Exec.QueryOrder(ctx, QueryOrderReq{
			InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
			VenueOrderID: wo.VenueOrderID, SubmittedAtUs: wo.SubmittedAtUs,
		}); qerr == nil {
			return c.applyOrderStatusReport(ctx, wo, rep)
		}
		steps, _ = buildBroadcastCancelSteps(onchainOutcomeReq{
			realm: c.Realm, sleeve: wo.SleeveID, cid: wo.ClientOrderID, key: key,
			nonce: nonce, nowUs: nowUs, control: timeline.ControlSourceReconcile,
		}, errors.New("cancel order query not found"))
	}
	for _, st := range steps {
		if err := c.commitAndStepControl(st.fact, st.walKind, st.stateAfter); err != nil {
			return err
		}
	}
	return nil
}

func (c *Step2Context) commitStep2SubmitOutcome(args onchainOutcomeReq, resp SubmitOrderResp, err error, onchain bool) error {
	if onchain {
		for _, st := range buildBroadcastSubmitSteps(args, resp, err) {
			if cerr := c.commitAndStepControl(st.fact, st.walKind, st.stateAfter); cerr != nil {
				return cerr
			}
		}
		return err
	}
	ts := timeline.Timestamps{SourceEvent: args.nowUs, SourceAvailable: args.nowUs, LocalReceived: args.nowUs}
	if err != nil {
		if code, isRej := isVenueOrderReject(err); isRej {
			f := timeline.NewControlFact(ts, timeline.FactOrderReject, args.key, timeline.ControlMeta{
				ControlSource: timeline.ControlSourceReconcile, RealmKey: args.realm.String(),
				SleeveID: args.sleeve, ClientOrderID: args.cid, ReasonCode: code,
			})
			_ = c.commitAndStepControl(f, WALKindEvent, spec.StateRejected)
			return err
		}
		f := timeline.NewControlFact(ts, timeline.FactOrderUnknown, args.key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, OrderAction: timeline.OrderActionSubmit,
			RealmKey: args.realm.String(), SleeveID: args.sleeve, ClientOrderID: args.cid,
		})
		_ = c.commitAndStepControl(f, WALKindEvent, spec.StateUnknownSubmit)
		return err
	}
	if resp.VenueOrderID != "" {
		f := timeline.NewControlFact(ts, timeline.FactOrderAck, args.key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: args.realm.String(),
			SleeveID: args.sleeve, ClientOrderID: args.cid, VenueOrderID: resp.VenueOrderID,
		})
		return c.commitAndStepControl(f, WALKindEvent, spec.StateAcked)
	}
	return nil
}

func (c *Step2Context) nextTrimSleeveAndSeq() (string, uint64) {
	if c.State != nil {
		return "DEFAULT", c.State.ExternalOrderSeq() + 1
	}
	if c.Sleeves != nil && len(c.Sleeves.SortedSleeveIDs()) > 0 {
		sid := c.Sleeves.SortedSleeveIDs()[0]
		return sid, c.Sleeves.Sleeves[sid].State.ExternalOrderSeq() + 1
	}
	return "DEFAULT", 1
}

func (c *Step2Context) prepareSignedTrimTx(req SubmitOrderReq, onchain bool) (SignedTx, error) {
	if !onchain {
		return SignedTx{}, nil
	}
	return c.Signed.PrepareAndSignOrder(req)
}

func (c *Step2Context) broadcastOrSubmitTrim(ctx context.Context, req SubmitOrderReq, tx SignedTx, onchain bool) (SubmitOrderResp, error) {
	if onchain {
		return c.Signed.BroadcastSigned(ctx, tx)
	}
	return c.Exec.SubmitOrder(ctx, req)
}

func buildTrimControlFact(req SubmitOrderReq, key uint32, sid string, nowUs int64) timeline.Fact {
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	return timeline.NewControlFact(ts, timeline.FactExternalOrderSubmitted, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, OrderAction: timeline.OrderActionSubmit,
		RealmKey: req.Realm.String(), SleeveID: sid, ClientOrderID: req.ClientOrderID,
		Side: encodeSideUint8(req.Side), OrderType: encodeOrderTypeUint8(req.OrderType), TIF: encodeTIFUint8(req.TIF),
		ReduceOnly: true, Qty: req.Qty, LimitPrice: req.LimitPrice, SubmittedAtUs: nowUs,
		Nonce: req.Nonce, ExpiresAfterMs: req.ExpiresAfterMs,
	})
}

func classifyInflightOrder(st spec.OrderState) (timeline.OrderAction, spec.OrderState, bool) {
	switch st {
	case spec.StateDispatching, spec.StateSigned, spec.StateSubmitted:
		return timeline.OrderActionSubmit, spec.StateUnknownSubmit, true
	case spec.StateCancelPending, spec.StateCancelSigned:
		return timeline.OrderActionCancel, spec.StateUnknownCancel, true
	default:
		return 0, spec.StateNone, false
	}
}

func (c *Step2Context) dropMultiQueueOnHalt(nowUs int64) error {
	if c.Sleeves != nil && c.Sleeves.Queue != nil {
		return c.Sleeves.Queue.DropAll(c.WAL, c.Sleeves, "halted_before_send", nowUs)
	}
	return nil
}

func minRuleCap(rules []spec.PositionRiskRule, pctx spec.PositionRiskContext) *fixed.Int128 {
	var best *fixed.Int128
	for _, r := range rules {
		lim, err := r.MaxPositionAbsQty(pctx)
		if err != nil || lim == nil {
			continue
		}
		if best == nil || lim.Cmp(*best) < 0 {
			cp := *lim
			best = &cp
		}
	}
	return best
}

func (c *Step2Context) reconcileOpenOrdersCloid(ctx context.Context) error {
	if !IsOnChainCLOBVenue(c.Registry, c.Realm.VenueID) {
		return nil
	}
	open, err := c.Exec.QueryOpenOrders(ctx, c.Universe)
	if err != nil {
		return err
	}
	return c.applyOpenOrderReports(ctx, open)
}

func (c *Step2Context) applyOpenOrderReports(ctx context.Context, open []OrderStatusReport) error {
	for _, oo := range open {
		cid := ResolveWorkingClientOrderID(c.State, c.Registry, c.Realm, oo.ClientOrderID)
		oo.ClientOrderID = cid
		wo := c.collectOrderByCID(cid)
		if wo.ClientOrderID == "" || wo.Realm != c.Realm || isTerminalState(wo.State) {
			continue
		}
		if err := c.applyOrderStatusReport(ctx, wo, oo); err != nil {
			return err
		}
	}
	return nil
}
