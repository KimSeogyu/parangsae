package execution

import (
	"context"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (c *Step2Context) applyOrderStatusReport(ctx context.Context, wo runtime.WorkingOrderView, rep OrderStatusReport) error {
	key := c.Interner.Intern(wo.InstrumentID, "")
	if rep.VenueOrderID != "" {
		wo.VenueOrderID = rep.VenueOrderID
	}
	if len(rep.Fills) > 0 {
		if err := c.applyReportFills(ctx, &wo, key, rep); err != nil {
			return err
		}
	} else if rep.FilledQty.Cmp(wo.FilledQty) > 0 {
		if err := c.applyAggregateFillDelta(ctx, &wo, key, rep); err != nil {
			return err
		}
	}
	return c.applyTerminalOrWorkingReport(ctx, wo, key, rep)
}

func (c *Step2Context) applyReportFills(ctx context.Context, wo *runtime.WorkingOrderView, key uint32, rep OrderStatusReport) error {
	priorNotional := wo.CumFillNotional
	for _, fill := range rep.Fills {
		if c.hasAppliedFill(wo.SleeveID, wo.ClientOrderID, fill.VenueFillID) {
			continue
		}
		if fill.Qty.Sign() <= 0 || isFillQtyOverflow(wo.FilledQty, fill.Qty, wo.Qty) {
			return c.recordProtocolAnomaly(ctx, *wo, "invalid reconcile fill quantity")
		}
		fee, tax, feeAsset := c.resolveFillCosts(wo, fill, &priorNotional)
		ts := timeline.Timestamps{SourceEvent: fill.ExecutedAtUs, SourceAvailable: fill.ExecutedAtUs, LocalReceived: c.nowUs()}
		if ts.SourceEvent <= 0 {
			nowUs := c.nowUs()
			ts = timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
		}
		f := timeline.NewControlFact(ts, timeline.FactOrderFill, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID,
			ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID, VenueFillID: fill.VenueFillID,
			FeeAsset: string(feeAsset), Qty: fill.Qty, Price: fill.Price, Fee: fee, Tax: tax,
		})
		wo.FilledQty, _ = wo.FilledQty.Add(fill.Qty)
		nextState := spec.StatePartialFill
		if wo.FilledQty.Cmp(wo.Qty) >= 0 {
			nextState = spec.StateFilled
		}
		if err := c.commitAndStepControl(f, WALKindFill, nextState); err != nil {
			return err
		}
		if cur, ok := c.lookupOrder(wo.SleeveID, wo.ClientOrderID); ok {
			*wo = cur
		}
	}
	return nil
}

func (c *Step2Context) applyAggregateFillDelta(ctx context.Context, wo *runtime.WorkingOrderView, key uint32, rep OrderStatusReport) error {
	deltaQty, _ := rep.FilledQty.Sub(wo.FilledQty)
	if deltaQty.Sign() <= 0 || isFillQtyOverflow(wo.FilledQty, deltaQty, wo.Qty) {
		return c.recordProtocolAnomaly(ctx, *wo, "invalid aggregate fill delta")
	}
	deltaPx := rep.AvgFillPrice
	if rep.AvgFillPrice.Sign() > 0 && wo.FilledQty.Sign() > 0 {
		cumNotional, _ := rep.FilledQty.MulDivFloor(rep.AvgFillPrice, fixed.ScaleInt128)
		if deltaNotional, err := cumNotional.Sub(wo.CumFillNotional); err == nil && deltaNotional.Sign() > 0 {
			if px, err := deltaNotional.MulDivFloor(fixed.ScaleInt128, deltaQty); err == nil && px.Sign() > 0 {
				deltaPx = px
			}
		}
	}
	fee, _ := rep.Fee.Sub(wo.CumFee)
	tax, _ := rep.Tax.Sub(wo.CumTax)
	if fee.Sign() < 0 {
		fee = fixed.Int128{}
	}
	if tax.Sign() < 0 {
		tax = fixed.Int128{}
	}
	fill := FillReport{Qty: deltaQty, Price: deltaPx, Fee: fee, Tax: tax, FeeAsset: rep.FeeAsset, ExecutedAtUs: rep.UpdatedAtUs}
	prior := wo.CumFillNotional
	resolvedFee, resolvedTax, feeAsset := c.resolveFillCosts(wo, fill, &prior)
	tsUs := rep.UpdatedAtUs
	if tsUs <= 0 {
		tsUs = c.nowUs()
	}
	ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: c.nowUs()}
	f := timeline.NewControlFact(ts, timeline.FactOrderFill, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID,
		ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID, FeeAsset: string(feeAsset),
		Qty: deltaQty, Price: deltaPx, Fee: resolvedFee, Tax: resolvedTax,
	})
	wo.FilledQty = rep.FilledQty
	nextState := spec.StatePartialFill
	if wo.FilledQty.Cmp(wo.Qty) >= 0 {
		nextState = spec.StateFilled
	}
	return c.commitAndStepControl(f, WALKindFill, nextState)
}

func (c *Step2Context) applyTerminalOrWorkingReport(ctx context.Context, wo runtime.WorkingOrderView, key uint32, rep OrderStatusReport) error {
	cur, ok := c.lookupOrder(wo.SleeveID, wo.ClientOrderID)
	if ok {
		wo = cur
	}
	if wo.State == spec.StateFilled || wo.State == spec.StateCanceled || wo.State == spec.StateRejected {
		return nil
	}
	tsUs := rep.UpdatedAtUs
	if tsUs <= 0 {
		tsUs = c.nowUs()
	}
	ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: c.nowUs()}
	switch rep.State {
	case spec.StateAcked, spec.StatePartialFill:
		next := spec.StateAcked
		if wo.FilledQty.Sign() > 0 {
			next = spec.StatePartialFill
		}
		f := timeline.NewControlFact(ts, timeline.FactOrderAck, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID,
			ClientOrderID: wo.ClientOrderID, VenueOrderID: rep.VenueOrderID,
		})
		return c.commitAndStepControl(f, WALKindEvent, next)
	case spec.StateCanceled:
		f := timeline.NewControlFact(ts, timeline.FactOrderCancel, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID,
			ClientOrderID: wo.ClientOrderID, VenueOrderID: rep.VenueOrderID, ReasonCode: rep.CancelReason,
		})
		return c.commitAndStepControl(f, WALKindEvent, spec.StateCanceled)
	case spec.StateRejected:
		f := timeline.NewControlFact(ts, timeline.FactOrderReject, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID,
			ClientOrderID: wo.ClientOrderID, VenueOrderID: rep.VenueOrderID, ReasonCode: rep.CancelReason,
		})
		return c.commitAndStepControl(f, WALKindEvent, spec.StateRejected)
	case spec.StateFilled:
		return nil
	default:
		return c.latchManualHalt(ctx, "reconcile_unexpected_state", fmt.Sprintf("unexpected venue state %s for %s", rep.State, wo.ClientOrderID))
	}
}

func (c *Step2Context) resolveFillCosts(wo *runtime.WorkingOrderView, fill FillReport, priorNotional *fixed.Int128) (fixed.Int128, fixed.Int128, spec.AssetID) {
	fee, tax, feeAsset := fill.Fee, fill.Tax, fill.FeeAsset
	if c.Realm.VenueID != spec.VenueIDKRX || (!fee.IsZero() && (wo.Side == spec.SideBuy || !tax.IsZero())) {
		return fee, tax, feeAsset
	}
	board, _ := c.Interner.BoardFor(wo.InstrumentID)
	listing, err := c.Registry.ListingAt(wo.InstrumentID, board, c.nowUs())
	if err != nil {
		return fee, tax, feeAsset
	}
	if feeAsset == "" {
		feeAsset = listing.QuoteAsset
	}
	fillNotional, _ := fill.Qty.MulDivFloor(fill.Price, fixed.ScaleInt128)
	cumNotional, _ := priorNotional.Add(fillNotional)
	if fee.IsZero() {
		fee = floorWholeKRWDelta(*priorNotional, cumNotional, listing.TakerFeeBps)
	}
	if tax.IsZero() && wo.Side == spec.SideSell {
		cal, calErr := spec.CalendarByName("KRX")
		if calErr == nil {
			taxBps := effectiveSellTaxBps(listing, board, cal, c.nowUs())
			tax = floorWholeKRWDelta(*priorNotional, cumNotional, taxBps)
		}
	}
	*priorNotional = cumNotional
	return fee, tax, feeAsset
}

func floorWholeKRWDelta(prior, cum fixed.Int128, bps fixed.Bps) fixed.Int128 {
	a := floorWholeKRW(cum, bps)
	b := floorWholeKRW(prior, bps)
	d, err := a.Sub(b)
	if err != nil || d.Sign() <= 0 {
		return fixed.Int128{}
	}
	return d
}

func floorWholeKRW(notional fixed.Int128, bps fixed.Bps) fixed.Int128 {
	if notional.Sign() <= 0 || bps.Int64() <= 0 {
		return fixed.Int128{}
	}
	scaled, err := notional.ScaleBpsFloor(bps)
	if err != nil {
		return fixed.Int128{}
	}
	won, err := scaled.WholeInt64()
	if err != nil || won <= 0 {
		return fixed.Int128{}
	}
	res, err := fixed.Int128FromInt(won)
	if err != nil {
		return fixed.Int128{}
	}
	return res
}

func (c *Step2Context) hasAppliedFill(sleeveID, cid, fillID string) bool {
	if fillID == "" {
		return false
	}
	if c.Sleeves != nil {
		if sl, ok := c.Sleeves.Sleeves[sleeveID]; ok {
			return sl.State.HasAppliedFill(cid, fillID)
		}
		return false
	}
	return c.State.HasAppliedFill(cid, fillID)
}

func (c *Step2Context) recordProtocolAnomaly(ctx context.Context, wo runtime.WorkingOrderView, msg string) error {
	nowUs := c.nowUs()
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, ReasonCode: "venue_protocol_anomaly",
		RealmKey: wo.Realm.String(), SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID,
	})
	if err := c.commitAndStepControl(f, WALKindHalt, spec.StateNone); err != nil {
		return err
	}
	_ = c.dropMultiQueueOnHalt(nowUs)
	sendAlert(ctx, c.AlertSink, AlertEvent{
		Severity: "ERROR", Code: "venue_protocol_anomaly", Message: msg,
		Realm: wo.Realm, AvailUs: nowUs,
		Correlation: spec.CorrelationEnvelope{Realm: wo.Realm, SleeveID: wo.SleeveID, ClientOrderID: wo.ClientOrderID},
	})
	return nil
}

func isFillQtyOverflow(filled, delta, orderQty fixed.Int128) bool {
	if orderQty.IsZero() {
		return false
	}
	sum, err := filled.Add(delta)
	return err != nil || sum.Cmp(orderQty) > 0
}
