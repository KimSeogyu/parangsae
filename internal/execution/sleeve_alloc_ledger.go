package execution

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (h *MultiSleeveHost) applyBorrowFeeMultiSleeve(f timeline.Fact, meta timeline.ControlMeta) error {
	var p runtime.BorrowFeeOverridePayload
	if err := json.Unmarshal(meta.RawJSON, &p); err != nil {
		return err
	}
	id := p.InstrumentID
	if id.IsZero() && f.InstrumentKey != 0 {
		id, _ = h.Interner.InstrumentByKey(f.InstrumentKey)
	}
	weights, totalW := h.shortBorrowWeights(id)
	if totalW.Sign() <= 0 {
		h.latchBorrowFeeNoShorts(f.TS.SourceAvailable, id)
		return UsageError(fmt.Sprintf("borrow_fee_settled for %s with no short positions", id))
	}
	allocs, sysAmt := allocateProRataFloor(p.Amount, weights, totalW, h.SortedSleeveIDs())
	for _, sid := range h.SortedSleeveIDs() {
		amt := allocs[sid]
		if amt.IsZero() {
			continue
		}
		if _, err := h.PhysicalGL.ApplyBorrowFee(ledger.BorrowFeePosting{
			AvailUs: f.TS.SourceAvailable, SleeveID: sid, InstrumentID: id, SettledOverride: &amt,
			Correlation: spec.CorrelationEnvelope{Realm: h.Realm, SleeveID: sid, JournalEntryID: meta.VenueEventID},
		}); err != nil {
			return err
		}
		raw, _ := json.Marshal(runtime.BorrowFeeOverridePayload{SleeveID: sid, InstrumentID: id, Amount: amt})
		sf := timeline.NewControlFact(f.TS, timeline.FactRiskControlEvent, f.InstrumentKey, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, ReasonCode: "borrow_fee_settled",
			RealmKey: h.Realm.String(), SleeveID: sid, VenueEventID: meta.VenueEventID + ":" + sid, RawJSON: raw,
		})
		if _, err := runtime.Step(h.Sleeves[sid].State, sf); err != nil {
			return err
		}
	}
	if !sysAmt.IsZero() {
		if _, err := h.PhysicalGL.ApplyBorrowFee(ledger.BorrowFeePosting{
			AvailUs: f.TS.SourceAvailable, SleeveID: SystemSleeveID, InstrumentID: id, SettledOverride: &sysAmt,
			Correlation: spec.CorrelationEnvelope{Realm: h.Realm, SleeveID: SystemSleeveID, JournalEntryID: meta.VenueEventID},
		}); err != nil {
			return err
		}
	}
	return nil
}

func (h *MultiSleeveHost) shortBorrowWeights(id spec.InstrumentID) (map[string]fixed.Int128, fixed.Int128) {
	w := make(map[string]fixed.Int128)
	var total fixed.Int128
	for _, sid := range h.SortedSleeveIDs() {
		val := h.sleeveShortWeight(sid, id)
		if val.Sign() > 0 {
			w[sid] = val
			total, _ = total.Add(val)
		}
	}
	sysVal := h.sleeveShortWeight(SystemSleeveID, id)
	if sysVal.Sign() > 0 {
		total, _ = total.Add(sysVal)
	}
	return w, total
}

func (h *MultiSleeveHost) sleeveShortWeight(sid string, id spec.InstrumentID) fixed.Int128 {
	liab := glInstrumentBucketSum(h.PhysicalGL, ledger.CoAKey{Realm: h.Realm, SleeveID: sid, Bucket: ledger.BucketShortLiability, InstrumentID: id})
	qty := glInstrumentBucketSum(h.PhysicalGL, ledger.CoAKey{Realm: h.Realm, SleeveID: sid, Bucket: ledger.BucketShortInventory, InstrumentID: id})
	var mv fixed.Int128
	if qty.Sign() > 0 {
		if sl, ok := h.Sleeves[sid]; ok {
			if m, okM := sl.State.LastMarks()[id]; okM && m.Price.Sign() > 0 {
				mv, _ = qty.MulDivFloor(m.Price, fixed.ScaleInt128)
			}
		}
		if mv.IsZero() {
			mv = qty
		}
	}
	if mv.Cmp(liab) > 0 {
		return mv
	}
	return liab
}

func (h *MultiSleeveHost) latchBorrowFeeNoShorts(nowUs int64, id spec.InstrumentID) {
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	hf := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, ReasonCode: "halt_triggered",
		HaltReasonMask: uint16(runtime.HaltManual), RealmKey: h.Realm.String(),
	})
	for _, sid := range h.SortedSleeveIDs() {
		_, _ = runtime.Step(h.Sleeves[sid].State, hf)
	}
	sendAlert(context.Background(), h.AlertSink, AlertEvent{
		Severity: "ERROR", Code: "borrow_fee_no_shorts",
		Message:     fmt.Sprintf("borrow_fee_settled on %s with zero short positions", id),
		Realm:       h.Realm,
		AvailUs:     nowUs,
		Correlation: spec.CorrelationEnvelope{Realm: h.Realm, InstrumentID: id},
	})
}

func (h *MultiSleeveHost) applyInterestMultiSleeve(f timeline.Fact, meta timeline.ControlMeta) error {
	var p runtime.InterestOverridePayload
	if err := json.Unmarshal(meta.RawJSON, &p); err != nil {
		return err
	}
	weights, totalW := h.cashWeights(p.Asset, p.Amount.Sign() < 0)
	allocs, sysAmt := allocateProRataFloor(p.Amount, weights, totalW, h.SortedSleeveIDs())
	for _, sid := range h.SortedSleeveIDs() {
		amt := allocs[sid]
		if amt.IsZero() {
			continue
		}
		if _, err := h.PhysicalGL.ApplyInterest(ledger.InterestPosting{
			AvailUs: f.TS.SourceAvailable, SleeveID: sid, Asset: p.Asset, FX: h.FX, SettledOverride: &amt,
			Correlation: spec.CorrelationEnvelope{Realm: h.Realm, SleeveID: sid, JournalEntryID: meta.VenueEventID},
		}); err != nil {
			return err
		}
		raw, _ := json.Marshal(runtime.InterestOverridePayload{SleeveID: sid, Asset: p.Asset, Amount: amt})
		sf := timeline.NewControlFact(f.TS, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, ReasonCode: "interest_settled",
			RealmKey: h.Realm.String(), SleeveID: sid, VenueEventID: meta.VenueEventID + ":" + sid, RawJSON: raw,
		})
		if _, err := runtime.Step(h.Sleeves[sid].State, sf); err != nil {
			return err
		}
	}
	if !sysAmt.IsZero() {
		if _, err := h.PhysicalGL.ApplyInterest(ledger.InterestPosting{
			AvailUs: f.TS.SourceAvailable, SleeveID: SystemSleeveID, Asset: p.Asset, FX: h.FX, SettledOverride: &sysAmt,
			Correlation: spec.CorrelationEnvelope{Realm: h.Realm, SleeveID: SystemSleeveID, JournalEntryID: meta.VenueEventID},
		}); err != nil {
			return err
		}
	}
	return nil
}

func (h *MultiSleeveHost) ApplyVenueLedgerEvent(wal *FramedLog, ev DowntimeLedgerEvent) error {
	if _, seen := h.AppliedEventIDs[ev.VenueEventID]; seen {
		return nil
	}
	ts := timeline.Timestamps{SourceEvent: ev.AvailUs, SourceAvailable: ev.AvailUs, LocalReceived: ev.AvailUs}
	var key uint32
	if !ev.InstrumentID.IsZero() && h.Interner != nil {
		key = h.Interner.Intern(ev.InstrumentID, "")
	}
	f, err := buildAccountDowntimeFact(h.Realm, ts, key, ev)
	if err != nil {
		return err
	}
	if wal != nil {
		rec, err := EncodeFactWALRecord(f, WALTransition{Kind: WALKindLedgerEvent}, h.Interner)
		if err != nil {
			return err
		}
		if _, err := wal.AppendAndSync(rec); err != nil {
			return err
		}
	}
	return h.stepFactIntoAccount(f)
}

func buildAccountDowntimeFact(realm spec.Realm, ts timeline.Timestamps, key uint32, ev DowntimeLedgerEvent) (timeline.Fact, error) {
	meta := timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: realm.String(),
		VenueEventID: ev.VenueEventID, ReasonCode: ev.EventKind, RawJSON: ev.PayloadJSON,
	}
	if ev.EventKind == "corp_action" {
		var ca timeline.CorpActionPayload
		if len(ev.PayloadJSON) > 0 {
			if err := json.Unmarshal(ev.PayloadJSON, &ca); err != nil {
				return timeline.Fact{}, err
			}
		}
		return timeline.NewSettledCorpActionFact(ts, key, ca, meta), nil
	}
	return timeline.NewControlFact(ts, timeline.FactRiskControlEvent, key, meta), nil
}
