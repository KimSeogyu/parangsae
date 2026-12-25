package execution

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	defaultClockMarginMs = int64(10_000)
	defaultRecvWindowMs  = int64(5_000)
	defaultHTTPTimeoutMs = int64(10_000)
)

type Step2Context struct {
	Realm                  spec.Realm
	State                  *runtime.RuntimeState
	WAL                    *FramedLog
	Interner               spec.MutableInterner
	Registry               *spec.Registry
	Exec                   ExecutionPort
	Signed                 SignedOrderPort
	OnChain                *OnChainCLOBTracker
	AlertSink              AlertSink
	Universe               []spec.InstrumentID
	CashTolerance          map[spec.AssetID]fixed.Int128
	LastReconciledLedgerUs map[spec.Realm]int64
	PollTimeout            time.Duration
	ClockOffsetUs          int64
	NowFn                  func() int64
	PositionRules          []spec.PositionRiskRule
	Sleeves                *MultiSleeveHost
	OnLedgerFact           func(timeline.Fact)
}

func (c *Step2Context) nowUs() int64 {
	if c.NowFn != nil {
		return c.NowFn()
	}
	return time.Now().UTC().UnixMicro()
}

func RunStep2Reconcile(ctx context.Context, c *Step2Context) error {
	if err := c.syncStep2ClockOffset(ctx); err != nil {
		return err
	}
	if err := c.promoteInflightToUnknown(); err != nil {
		return err
	}
	bal, _, err := c.Exec.QueryAccountState(ctx, c.Universe)
	if err != nil {
		return err
	}
	if err := c.commitReconcileMarks(bal); err != nil {
		return err
	}
	if err := c.reconcileUnknownOrders(ctx); err != nil {
		return err
	}
	if err := c.reconcileOpenOrdersCloid(ctx); err != nil {
		return err
	}
	if err := c.reconcileDowntimeLedger(ctx, bal); err != nil {
		return err
	}
	var positions []VenuePositionReport
	bal, positions, err = c.Exec.QueryAccountState(ctx, c.Universe)
	if err != nil {
		return err
	}
	if err := c.verifyBalancesAndPositions(ctx, bal, positions); err != nil {
		return err
	}
	if err := c.clearReconcileUnknownIfReady(ctx); err != nil {
		return err
	}
	if err := c.dispatchSurvivingCancels(ctx); err != nil {
		return err
	}
	return c.evaluatePositionRiskRules(ctx, bal, positions)
}

type unknownPromote struct {
	fact  timeline.Fact
	state spec.OrderState
}

func (c *Step2Context) promoteInflightToUnknown() error {
	orders := c.collectAllWorkingOrders()
	var unknowns []unknownPromote
	nowUs := c.nowUs()
	for _, wo := range orders {
		action, nextState, ok := classifyInflightOrder(wo.State)
		if !ok {
			continue
		}
		key := c.Interner.Intern(wo.InstrumentID, "")
		ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
		f := timeline.NewControlFact(ts, timeline.FactOrderUnknown, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, OrderAction: action,
			RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
		})
		unknowns = append(unknowns, unknownPromote{fact: f, state: nextState})
	}
	if len(unknowns) == 0 {
		return nil
	}
	for _, u := range unknowns {
		if err := c.commitAndStepControl(u.fact, WALKindEvent, u.state); err != nil {
			return err
		}
	}
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	haltFact := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, ReasonCode: "halt_triggered",
		HaltReasonMask: uint16(runtime.HaltReconcileUnknown), RealmKey: c.Realm.String(),
	})
	if err := c.commitAndStepControl(haltFact, WALKindHalt, spec.StateNone); err != nil {
		return err
	}
	return c.dropMultiQueueOnHalt(nowUs)
}

func (c *Step2Context) commitReconcileMarks(bal AccountBalanceReport) error {
	nowUs := c.nowUs()
	marks := make(map[spec.InstrumentID]runtime.MarkSnapshot, len(bal.Marks))
	for id, m := range bal.Marks {
		ts := m.TsUtcUs
		if ts == 0 {
			ts = nowUs
		}
		marks[id] = runtime.MarkSnapshot{
			Price: m.Price, BidPrice: m.BidPrice, AskPrice: m.AskPrice,
			IndexPrice: m.IndexPrice, UnderlyingRefClose: m.UnderlyingRefClose,
			TsUtcUs: ts, BidTsUtcUs: ts, AskTsUtcUs: ts, HasBid: m.HasBid, HasAsk: m.HasAsk,
		}
	}
	fxMap := make(map[string]runtime.FXSnapshot, len(bal.FX))
	for pair, r := range bal.FX {
		ts := r.TsUtcUs
		if ts == 0 {
			ts = nowUs
		}
		fxMap[pair] = runtime.FXSnapshot{Rate: r.Rate, TsUtcUs: ts}
	}
	raw, err := json.Marshal(runtime.ReconcileMarksPayload{Marks: marks, FX: fxMap})
	if err != nil {
		return err
	}
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, ReasonCode: "reconcile_mark_snapshot",
		RealmKey: c.Realm.String(), RawJSON: raw,
	})
	return c.commitAndStepControl(f, WALKindEvent, spec.StateNone)
}

func (c *Step2Context) collectAllWorkingOrders() []runtime.WorkingOrderView {
	var raw []runtime.WorkingOrderView
	if c.Sleeves != nil {
		for _, sid := range c.Sleeves.SortedSleeveIDs() {
			raw = append(raw, c.Sleeves.Sleeves[sid].State.WorkingOrders()...)
		}
	} else {
		raw = c.State.WorkingOrders()
	}
	return filterWorkingOrdersRealm(raw, c.Realm)
}

func (c *Step2Context) lookupOrder(sleeveID, clientOrderID string) (runtime.WorkingOrderView, bool) {
	if c.Sleeves != nil {
		if sl, ok := c.Sleeves.Sleeves[sleeveID]; ok {
			return sl.State.OrderIncludingTerminal(clientOrderID)
		}
		return runtime.WorkingOrderView{}, false
	}
	return c.State.OrderIncludingTerminal(clientOrderID)
}

func (c *Step2Context) countUnknownOrders() int {
	n := 0
	for _, wo := range c.collectAllWorkingOrders() {
		if wo.State == spec.StateUnknownSubmit || wo.State == spec.StateUnknownCancel {
			n++
		}
	}
	return n
}

func (c *Step2Context) clearReconcileUnknownIfReady(_ context.Context) error {
	if c.countUnknownOrders() > 0 {
		return nil
	}
	hasUnknownHalt := false
	if c.Sleeves != nil {
		for _, sid := range c.Sleeves.SortedSleeveIDs() {
			if c.Sleeves.Sleeves[sid].State.HaltReasons(c.Realm)&runtime.HaltReconcileUnknown != 0 {
				hasUnknownHalt = true
			}
		}
	} else {
		hasUnknownHalt = c.State.HaltReasons(c.Realm)&runtime.HaltReconcileUnknown != 0
	}
	if !hasUnknownHalt {
		return nil
	}
	nowUs := c.nowUs()
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, ReasonCode: "halt_cleared",
		RealmKey: c.Realm.String(),
	})
	return c.commitAndStepControl(f, WALKindHalt, spec.StateNone)
}

func (c *Step2Context) dispatchSurvivingCancels(ctx context.Context) error {
	onchain := c.Signed != nil && IsOnChainCLOBVenue(c.Registry, c.Realm.VenueID) && c.OnChain != nil
	for _, wo := range c.collectAllWorkingOrders() {
		if !wo.CancelRequested || (wo.State != spec.StateAcked && wo.State != spec.StatePartialFill) {
			continue
		}
		nowUs := c.nowUs()
		if onchain {
			if err := c.dispatchSignedSurvivingCancel(ctx, wo, nowUs); err != nil {
				return err
			}
			continue
		}
		key := c.Interner.Intern(wo.InstrumentID, "")
		ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
		f := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, OrderAction: timeline.OrderActionCancel,
			CancelStage: timeline.CancelStageDispatched, CancelSticky: wo.CancelSticky,
			RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
		})
		if err := c.commitAndStepControl(f, WALKindPreSubmit, spec.StateCancelPending); err != nil {
			return err
		}
		if err := c.Exec.CancelOrder(ctx, CancelOrderReq{
			Realm: c.Realm, InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
		}); err != nil {
			_ = c.handleCancelError(wo, err)
		}
	}
	return nil
}

func (c *Step2Context) handleCancelError(wo runtime.WorkingOrderView, err error) error {
	nowUs := c.nowUs()
	key := c.Interner.Intern(wo.InstrumentID, "")
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	if errors.Is(err, ErrCancelRejected) {
		f := timeline.NewControlFact(ts, timeline.FactOrderCancelReject, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID,
			ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID, ReasonCode: err.Error(),
		})
		return c.commitAndStepControl(f, WALKindEvent, spec.StateAcked)
	}
	f := timeline.NewControlFact(ts, timeline.FactOrderUnknown, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, OrderAction: timeline.OrderActionCancel,
		RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID,
	})
	return c.commitAndStepControl(f, WALKindEvent, spec.StateUnknownCancel)
}

func (c *Step2Context) latchManualHalt(ctx context.Context, code, msg string) error {
	nowUs := c.nowUs()
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, ReasonCode: "halt_triggered",
		HaltReasonMask: uint16(runtime.HaltManual), RealmKey: c.Realm.String(),
	})
	if err := c.commitAndStepControl(f, WALKindHalt, spec.StateNone); err != nil {
		return err
	}
	if err := c.dropMultiQueueOnHalt(nowUs); err != nil {
		return err
	}
	sendAlert(ctx, c.AlertSink, AlertEvent{
		Severity: "ERROR", Code: code, Message: msg, Realm: c.Realm, AvailUs: nowUs,
		Correlation: spec.CorrelationEnvelope{Realm: c.Realm},
	})
	return nil
}

func (c *Step2Context) commitAndStepControl(f timeline.Fact, walKind string, stateAfter spec.OrderState) error {
	if c.Sleeves != nil {
		return c.Sleeves.CommitAndStepControl(c.WAL, f, walKind, stateAfter)
	}
	meta, _ := f.ControlMeta()
	var stateBefore spec.OrderState
	if meta.ClientOrderID != "" {
		if wo, ok := c.State.OrderIncludingTerminal(meta.ClientOrderID); ok {
			stateBefore = wo.State
		}
	}
	rec, err := EncodeFactWALRecord(f, WALTransition{Kind: walKind, Before: stateBefore, After: stateAfter}, c.Interner)
	if err != nil {
		return err
	}
	if _, err := c.WAL.AppendAndSync(rec); err != nil {
		return err
	}
	if _, err = runtime.Step(c.State, f); err != nil {
		return err
	}
	if c.OnLedgerFact != nil {
		c.OnLedgerFact(f)
	}
	return nil
}
