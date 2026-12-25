package execution

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (c *Step2Context) reconcileUnknownOrders(ctx context.Context) error {
	orders := c.collectAllWorkingOrders()
	for _, wo := range orders {
		if wo.State != spec.StateUnknownSubmit && wo.State != spec.StateUnknownCancel {
			continue
		}
		if err := c.reconcileOneUnknown(ctx, wo); err != nil {
			return err
		}
	}
	return nil
}

func (c *Step2Context) reconcileOneUnknown(ctx context.Context, wo runtime.WorkingOrderView) error {
	rep, err := c.Exec.QueryOrder(ctx, QueryOrderReq{
		InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
		VenueOrderID: wo.VenueOrderID, SubmittedAtUs: wo.SubmittedAtUs,
	})
	if err == nil {
		return c.applyOrderStatusReport(ctx, wo, rep)
	}
	if !errors.Is(err, ErrOrderNotFound) {
		return err
	}
	if c.Realm.VenueID == spec.VenueIDKRX && wo.VenueOrderID == "" && wo.State == spec.StateUnknownSubmit {
		return c.reconcileKISUnattributed(ctx, wo)
	}
	return c.handleQueryNotFound(ctx, wo)
}

func (c *Step2Context) reconcileKISUnattributed(ctx context.Context, wo runtime.WorkingOrderView) error {
	cands, err := c.Exec.QueryUnattributedOrders(ctx, wo.SubmittedAtUs-10_000_000, wo.SubmittedAtUs+60_000_000)
	if err != nil {
		return err
	}
	attributed := c.collectAttributedVenueOrderIDs()
	var matches []OrderStatusReport
	for _, cand := range cands {
		if cand.VenueOrderID != "" && attributed[cand.VenueOrderID] {
			continue
		}
		if cand.ClientOrderID == "" && cand.InstrumentID == wo.InstrumentID &&
			cand.Side == wo.Side && cand.Qty.Cmp(wo.Qty) == 0 && cand.LimitPrice.Cmp(wo.LimitPrice) == 0 {
			matches = append(matches, cand)
		}
	}
	if len(matches) >= 2 {
		return c.latchManualHalt(ctx, "kis_unattributed_ambiguous", fmt.Sprintf("multiple unattributed candidates (%d) for %s", len(matches), wo.ClientOrderID))
	}
	if len(matches) == 1 {
		return c.applyOrderStatusReport(ctx, wo, matches[0])
	}
	return c.handleQueryNotFound(ctx, wo)
}

func (c *Step2Context) collectAttributedVenueOrderIDs() map[string]bool {
	out := make(map[string]bool)
	if c.Sleeves != nil {
		for _, ss := range c.Sleeves.Sleeves {
			if snap, err := ss.State.Snapshot(); err == nil {
				addAttributedIDsFromSnap(out, snap)
			}
		}
		return out
	}
	if snap, err := c.State.Snapshot(); err == nil {
		addAttributedIDsFromSnap(out, snap)
	}
	return out
}

func addAttributedIDsFromSnap(out map[string]bool, snap runtime.StateSnapshot) {
	for _, wo := range snap.WorkingOrders {
		if wo.VenueOrderID != "" {
			out[wo.VenueOrderID] = true
		}
	}
	for _, wo := range snap.RecentlyTerminalOrders {
		if wo.VenueOrderID != "" {
			out[wo.VenueOrderID] = true
		}
	}
	for _, rec := range snap.AppliedFillIDs {
		if rec.VenueOrderID != "" {
			out[rec.VenueOrderID] = true
		}
	}
}

func (c *Step2Context) handleQueryNotFound(ctx context.Context, wo runtime.WorkingOrderView) error {
	if wo.State == spec.StateUnknownCancel {
		return c.latchManualHalt(ctx, "unknown_cancel_not_found", fmt.Sprintf("unknown cancel %s not found", wo.ClientOrderID))
	}
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			resolved, err := c.retryQueryAfterDelay(ctx, wo)
			if resolved || err != nil {
				return err
			}
		}
		elapsed := c.isWindowElapsed(wo)
		if err := c.commitQueryNotFound(wo, elapsed); err != nil {
			return err
		}
		cur, ok := c.lookupOrder(wo.SleeveID, wo.ClientOrderID)
		if !ok || cur.State != spec.StateUnknownSubmit {
			return nil
		}
		wo = cur
	}
	return nil
}

func (c *Step2Context) retryQueryAfterDelay(ctx context.Context, wo runtime.WorkingOrderView) (bool, error) {
	if err := sleepWithContext(ctx, 2*time.Second); err != nil {
		return false, err
	}
	rep, err := c.Exec.QueryOrder(ctx, QueryOrderReq{
		InstrumentID: wo.InstrumentID, ClientOrderID: wo.ClientOrderID,
		VenueOrderID: wo.VenueOrderID, SubmittedAtUs: wo.SubmittedAtUs,
	})
	if err == nil {
		return true, c.applyOrderStatusReport(ctx, wo, rep)
	}
	if !errors.Is(err, ErrOrderNotFound) {
		return false, err
	}
	return false, nil
}

func (c *Step2Context) isWindowElapsed(wo runtime.WorkingOrderView) bool {
	nowMs := c.nowUs() / 1000
	if wo.ExpiresAfterMs > 0 {
		estServerMs := nowMs + c.ClockOffsetUs/1000
		return estServerMs > int64(wo.ExpiresAfterMs)+defaultClockMarginMs
	}
	subMs := wo.SubmittedAtUs / 1000
	if c.Realm.VenueID == spec.VenueIDKRX {
		timeoutMs := defaultHTTPTimeoutMs
		if c.PollTimeout > 0 {
			timeoutMs = c.PollTimeout.Milliseconds()
		}
		return nowMs > subMs+timeoutMs+10_000
	}
	return nowMs > subMs+defaultRecvWindowMs+defaultClockMarginMs
}

func (c *Step2Context) commitQueryNotFound(wo runtime.WorkingOrderView, elapsed bool) error {
	nowUs := c.nowUs()
	key := c.Interner.Intern(wo.InstrumentID, "")
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactOrderReject, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, ReasonCode: "query_not_found",
		RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID,
		WindowElapsed: elapsed,
	})
	nextState := spec.StateUnknownSubmit
	if wo.NotFoundCount+1 >= 2 && elapsed {
		nextState = spec.StateRejected
	}
	return c.commitAndStepControl(f, WALKindEvent, nextState)
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
