package execution

import (
	"encoding/json"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type PendingDispatchQueue struct {
	items []PendingDispatchItem
}

func NewPendingDispatchQueue() *PendingDispatchQueue {
	return &PendingDispatchQueue{}
}

func (q *PendingDispatchQueue) Len() int {
	if q == nil {
		return 0
	}
	return len(q.items)
}

func (q *PendingDispatchQueue) Items() []PendingDispatchItem {
	if q == nil {
		return nil
	}
	out := make([]PendingDispatchItem, len(q.items))
	copy(out, q.items)
	return out
}

func (q *PendingDispatchQueue) Enqueue(wal *FramedLog, item PendingDispatchItem, nowUs int64) error {
	if err := appendQueueWAL(wal, SleeveQueueWALPayload{Op: "enqueue", Item: &item}, item.BoundIntent, nowUs); err != nil {
		return err
	}
	q.items = append(q.items, item)
	return nil
}

func (q *PendingDispatchQueue) DropOppositeSide(wal *FramedLog, host *MultiSleeveHost, req dropOppositeReq) error {
	if q == nil || len(q.items) == 0 {
		return nil
	}
	kept := make([]PendingDispatchItem, 0, len(q.items))
	var dropped []PendingDispatchItem
	for _, it := range q.items {
		if it.BoundIntent.Intent.InstrumentID == req.id && it.BoundIntent.Intent.Side != req.side {
			dropped = append(dropped, it)
			continue
		}
		kept = append(kept, it)
	}
	q.items = kept
	for _, it := range dropped {
		if err := appendQueueWAL(wal, SleeveQueueWALPayload{
			Op: "drop", ClientOrderID: it.BoundIntent.ClientOrderID, Reason: "opposite_side_dropped",
		}, it.BoundIntent, req.nowUs); err != nil {
			return err
		}
		if err := host.emitQueueReject(wal, it.BoundIntent, req.nowUs, "opposite_side_dropped"); err != nil {
			return err
		}
	}
	return nil
}

type dropOppositeReq struct {
	id    spec.InstrumentID
	side  spec.Side
	nowUs int64
}

func (q *PendingDispatchQueue) ReplayRecord(rec WALRecord) error {
	var p SleeveQueueWALPayload
	if err := json.Unmarshal(rec.PayloadJSON, &p); err != nil {
		return err
	}
	switch p.Op {
	case "enqueue":
		if p.Item != nil {
			q.items = append(q.items, *p.Item)
		}
	case "pop":
		if len(q.items) > 0 && q.items[0].BoundIntent.ClientOrderID == p.ClientOrderID {
			q.items = q.items[1:]
		} else {
			q.removeByCID(p.ClientOrderID)
		}
	case "drop":
		q.removeByCID(p.ClientOrderID)
	}
	return nil
}

func (q *PendingDispatchQueue) removeByCID(cid string) {
	kept := q.items[:0]
	for _, it := range q.items {
		if it.BoundIntent.ClientOrderID != cid {
			kept = append(kept, it)
		}
	}
	q.items = kept
}

func (q *PendingDispatchQueue) HasPendingForSleeve(sleeveID string) bool {
	if q == nil {
		return false
	}
	for _, it := range q.items {
		if it.BoundIntent.Intent.SleeveID == sleeveID {
			return true
		}
	}
	return false
}

func HasUnassignedODNO(host *MultiSleeveHost, sleeveID string) bool {
	if host == nil {
		return false
	}
	sl, ok := host.Sleeves[sleeveID]
	if !ok {
		return false
	}
	for _, wo := range sl.State.WorkingOrders() {
		if wo.State == spec.StateDispatching || wo.State == spec.StateSigned ||
			((wo.State == spec.StateSubmitted || wo.State == spec.StateUnknownSubmit) && wo.VenueOrderID == "") {
			return true
		}
	}
	return false
}

func AnyUnassignedODNO(host *MultiSleeveHost) bool {
	if host == nil {
		return false
	}
	for _, sid := range host.SortedSleeveIDs() {
		if HasUnassignedODNO(host, sid) {
			return true
		}
	}
	return false
}

func ShouldSuppressBarrierForSleeve(host *MultiSleeveHost, sleeveID string) bool {
	if host == nil {
		return false
	}
	return HasUnassignedODNO(host, sleeveID) || host.Queue.HasPendingForSleeve(sleeveID)
}

func (q *PendingDispatchQueue) DropAll(wal *FramedLog, host *MultiSleeveHost, reason string, nowUs int64) error {
	if q == nil || len(q.items) == 0 {
		return nil
	}
	items := q.items
	q.items = nil
	for _, it := range items {
		if err := appendQueueWAL(wal, SleeveQueueWALPayload{
			Op: "drop", ClientOrderID: it.BoundIntent.ClientOrderID, Reason: reason,
		}, it.BoundIntent, nowUs); err != nil {
			return err
		}
		if err := host.emitQueueReject(wal, it.BoundIntent, nowUs, reason); err != nil {
			return err
		}
	}
	return nil
}

func (q *PendingDispatchQueue) PopHeadIfReady(wal *FramedLog, host *MultiSleeveHost, nowUs int64) (*PendingDispatchItem, bool, error) {
	if q == nil || len(q.items) == 0 || AnyUnassignedODNO(host) {
		return nil, false, nil
	}
	head := q.items[0]
	q.items = q.items[1:]
	if err := appendQueueWAL(wal, SleeveQueueWALPayload{
		Op: "pop", ClientOrderID: head.BoundIntent.ClientOrderID,
	}, head.BoundIntent, nowUs); err != nil {
		return nil, false, err
	}
	sl, ok := host.Sleeves[head.BoundIntent.Intent.SleeveID]
	if !ok {
		return nil, false, nil
	}
	if sl.State.IsHalted(host.Realm) || sl.State.HaltEpoch() != head.DispatchHaltEpoch {
		return nil, false, host.emitQueueReject(wal, head.BoundIntent, nowUs, "halted_before_send")
	}
	if okGuard, reason := CheckSleeveGuard(host, head.BoundIntent); !okGuard {
		return nil, false, host.EmitSleeveGuardReject(wal, head.BoundIntent, nowUs, reason)
	}
	if okFunds, reason := CheckSleeveDispatchFunds(host, sl, head.BoundIntent, nowUs); !okFunds {
		return nil, false, host.emitQueueReject(wal, head.BoundIntent, nowUs, reason)
	}
	return &head, true, nil
}

func (h *MultiSleeveHost) emitQueueReject(wal *FramedLog, bi runtime.BoundIntent, nowUs int64, reason string) error {
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	key := h.Interner.Intern(bi.Intent.InstrumentID, "")
	rf := timeline.NewControlFact(ts, timeline.FactOrderReject, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceSleeveGuard, ReasonCode: reason,
		RealmKey: h.Realm.String(), SleeveID: bi.Intent.SleeveID,
		IntentID: bi.Intent.IntentID, ClientOrderID: bi.ClientOrderID,
	})
	return h.CommitAndStepControl(wal, rf, WALKindEvent, spec.StateRejected)
}

func appendQueueWAL(wal *FramedLog, p SleeveQueueWALPayload, bi runtime.BoundIntent, nowUs int64) error {
	if wal == nil {
		return nil
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = wal.AppendAndSync(WALRecord{
		TsUtcUs:     nowUs,
		Kind:        WALKindSleeveQueue,
		Correlation: spec.CorrelationEnvelope{Realm: bi.Intent.Realm, SleeveID: bi.Intent.SleeveID, InstrumentID: bi.Intent.InstrumentID, IntentID: bi.Intent.IntentID, ClientOrderID: bi.ClientOrderID},
		PayloadJSON: raw,
	})
	return err
}
