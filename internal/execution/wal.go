package execution

import (
	"encoding/json"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func isValidLedgerEventKind(kind string) bool {
	switch kind {
	case "funding", "corp_action", "settlement_matured", "daily_rollover", "bootstrap",
		"external_cashflow", "baseline_cashflow_adjust", "interest_settled", "borrow_fee_settled",
		"isolated_collateral_adjusted", "insurance_clearance", "liquidation_or_adl":
		return true
	default:
		return false
	}
}

func isVenueDowntimeLedgerKind(kind string) bool {
	return isValidLedgerEventKind(kind) && kind != "baseline_cashflow_adjust"
}

func encodeControlFactPayload(f timeline.Fact, interner spec.InstrumentInterner) ([]byte, error) {
	meta, _ := f.ControlMeta()
	idStr, board := resolveInstAndBoard(f.InstrumentKey, interner)
	p := walControlPayload{
		InstrumentID: idStr, Board: board, Kind: f.Kind,
		SourceEvent: f.TS.SourceEvent, SourceAvail: f.TS.SourceAvailable,
		LocalRecv: f.TS.LocalReceived, IngestSeq: f.TS.IngestSeq, Flags: f.Flags,
		ControlSource: meta.ControlSource, OrderAction: meta.OrderAction, CancelStage: meta.CancelStage,
		CancelSticky: meta.CancelSticky, HaltReasonMask: meta.HaltReasonMask,
		HasPostFillIsolatedLocked: meta.HasPostFillIsolatedLocked, PostFillIsolatedLocked: meta.PostFillIsolatedLocked,
		WindowElapsed: meta.WindowElapsed, ReasonCode: meta.ReasonCode, RealmKey: meta.RealmKey,
		SleeveID: meta.SleeveID, IntentID: meta.IntentID, ClientOrderID: meta.ClientOrderID,
		VenueOrderID: meta.VenueOrderID, VenueFillID: meta.VenueFillID, VenueEventID: meta.VenueEventID,
		FeeAsset: meta.FeeAsset, LocateID: meta.LocateID, DecisionTimeUs: meta.DecisionTimeUs,
		SubmittedAtUs: meta.SubmittedAtUs, Nonce: meta.Nonce, ExpiresAfterMs: meta.ExpiresAfterMs,
		Side: meta.Side, OrderType: meta.OrderType, TIF: meta.TIF, ReduceOnly: meta.ReduceOnly,
		Qty: meta.Qty, CumFilledQty: meta.CumFilledQty, Price: meta.Price,
		LimitPrice: meta.LimitPrice, StopPrice: meta.StopPrice, Fee: meta.Fee, Tax: meta.Tax,
		InsuranceCredit: meta.InsuranceCredit, RawJSON: json.RawMessage(meta.RawJSON),
	}
	return json.Marshal(p)
}

func decodeControlFactPayload(raw []byte, interner spec.MutableInterner) (timeline.Fact, error) {
	var p walControlPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return timeline.Fact{}, err
	}
	key, err := internPayloadInst(p.InstrumentID, p.Board, interner)
	if err != nil {
		return timeline.Fact{}, err
	}
	ts := timeline.Timestamps{
		SourceEvent: p.SourceEvent, SourceAvailable: p.SourceAvail,
		LocalReceived: p.LocalRecv, IngestSeq: p.IngestSeq,
	}
	meta := timeline.ControlMeta{
		ControlSource: p.ControlSource, OrderAction: p.OrderAction, CancelStage: p.CancelStage,
		CancelSticky: p.CancelSticky, HaltReasonMask: p.HaltReasonMask,
		HasPostFillIsolatedLocked: p.HasPostFillIsolatedLocked, PostFillIsolatedLocked: p.PostFillIsolatedLocked,
		WindowElapsed: p.WindowElapsed, ReasonCode: p.ReasonCode, RealmKey: p.RealmKey,
		SleeveID: p.SleeveID, IntentID: p.IntentID, ClientOrderID: p.ClientOrderID,
		VenueOrderID: p.VenueOrderID, VenueFillID: p.VenueFillID, VenueEventID: p.VenueEventID,
		FeeAsset: p.FeeAsset, LocateID: p.LocateID, DecisionTimeUs: p.DecisionTimeUs,
		SubmittedAtUs: p.SubmittedAtUs, Nonce: p.Nonce, ExpiresAfterMs: p.ExpiresAfterMs,
		Side: p.Side, OrderType: p.OrderType, TIF: p.TIF, ReduceOnly: p.ReduceOnly,
		Qty: p.Qty, CumFilledQty: p.CumFilledQty, Price: p.Price,
		LimitPrice: p.LimitPrice, StopPrice: p.StopPrice, Fee: p.Fee, Tax: p.Tax,
		InsuranceCredit: p.InsuranceCredit, RawJSON: p.RawJSON,
	}
	f := timeline.NewControlFact(ts, p.Kind, key, meta)
	f.Flags = p.Flags
	return f, nil
}

func encodeLedgerEventPayload(f timeline.Fact, evKind string, interner spec.InstrumentInterner) ([]byte, error) {
	if !isValidLedgerEventKind(evKind) {
		return nil, fmt.Errorf("%w: invalid ledger event kind %q", ErrCorruptWAL, evKind)
	}
	idStr, board := resolveInstAndBoard(f.InstrumentKey, interner)
	meta, _ := f.ControlMeta()
	p := walLedgerPayload{
		EventKind: evKind, InstrumentID: idStr, Board: board,
		SourceEvent: f.TS.SourceEvent, SourceAvail: f.TS.SourceAvailable,
		LocalRecv: f.TS.LocalReceived, IngestSeq: f.TS.IngestSeq,
		RealmKey: meta.RealmKey, SleeveID: meta.SleeveID, VenueEventID: meta.VenueEventID,
		ControlSource: meta.ControlSource, HaltReasonMask: meta.HaltReasonMask,
		FeeAsset: meta.FeeAsset, Qty: meta.Qty, Price: meta.Price, Fee: meta.Fee,
		InsuranceCredit: meta.InsuranceCredit, HasPostFillIsolatedLocked: meta.HasPostFillIsolatedLocked,
		PostFillIsolatedLocked: meta.PostFillIsolatedLocked, RawJSON: json.RawMessage(meta.RawJSON),
	}
	if f.Kind == timeline.FactFundingRate {
		_, settled, _ := f.FundingRate()
		p.SettledCashflow = settled
	}
	if f.Kind == timeline.FactCorpAction {
		ca, _ := f.CorpActionData()
		p.CorpAction = &ca
	}
	return json.Marshal(p)
}

func decodeLedgerEventPayload(raw []byte, interner spec.MutableInterner) (timeline.Fact, error) {
	var p walLedgerPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return timeline.Fact{}, err
	}
	if !isValidLedgerEventKind(p.EventKind) {
		return timeline.Fact{}, fmt.Errorf("%w: unknown ledger event_kind %q", ErrCorruptWAL, p.EventKind)
	}
	key, err := internPayloadInst(p.InstrumentID, p.Board, interner)
	if err != nil {
		return timeline.Fact{}, err
	}
	ts := timeline.Timestamps{
		SourceEvent: p.SourceEvent, SourceAvailable: p.SourceAvail,
		LocalReceived: p.LocalRecv, IngestSeq: p.IngestSeq,
	}
	return buildLedgerFact(ts, key, p), nil
}

func buildLedgerFact(ts timeline.Timestamps, key uint32, p walLedgerPayload) timeline.Fact {
	meta := timeline.ControlMeta{
		ControlSource: p.ControlSource, HaltReasonMask: p.HaltReasonMask,
		RealmKey: p.RealmKey, SleeveID: p.SleeveID, VenueEventID: p.VenueEventID,
		ReasonCode: p.EventKind, RawJSON: p.RawJSON,
	}
	switch p.EventKind {
	case "funding":
		return timeline.NewSettledFundingRateFact(ts, key, p.SettledCashflow, meta)
	case "corp_action":
		return timeline.NewSettledCorpActionFact(ts, key, derefOrZero(p.CorpAction), meta)
	case "liquidation_or_adl":
		meta.ReasonCode = ""
		meta.FeeAsset, meta.Qty, meta.Price, meta.Fee = p.FeeAsset, p.Qty, p.Price, p.Fee
		meta.InsuranceCredit = p.InsuranceCredit
		meta.HasPostFillIsolatedLocked, meta.PostFillIsolatedLocked = p.HasPostFillIsolatedLocked, p.PostFillIsolatedLocked
		return timeline.NewControlFact(ts, timeline.FactLiquidationOrADL, key, meta)
	default:
		return timeline.NewControlFact(ts, timeline.FactRiskControlEvent, key, meta)
	}
}

type WALTransition struct {
	Kind   string
	Before spec.OrderState
	After  spec.OrderState
}

func EncodeFactWALRecord(f timeline.Fact, tr WALTransition, interner spec.InstrumentInterner) (WALRecord, error) {
	var payload []byte
	var err error
	var corr spec.CorrelationEnvelope
	switch tr.Kind {
	case WALKindFACT:
		payload, err = encodeMarketFactPayload(f, interner)
	case WALKindPreSubmit, WALKindEvent, WALKindFill, WALKindHalt:
		payload, err = encodeControlFactPayload(f, interner)
		corr = correlationFromFact(f, interner)
	case WALKindLedgerEvent:
		evKind := ledgerEventKindFromFact(f)
		payload, err = encodeLedgerEventPayload(f, evKind, interner)
		corr = correlationFromFact(f, interner)
	default:
		return WALRecord{}, fmt.Errorf("execution: invalid fact WAL kind %q", tr.Kind)
	}
	if err != nil {
		return WALRecord{}, err
	}
	return WALRecord{
		IngestSeq: f.TS.IngestSeq, TsUtcUs: f.TS.SourceAvailable, Kind: tr.Kind,
		Correlation: corr, StateBefore: tr.Before.String(), StateAfter: tr.After.String(), PayloadJSON: payload,
	}, nil
}

func ledgerEventKindFromFact(f timeline.Fact) string {
	if f.Kind == timeline.FactFundingRate {
		return "funding"
	}
	if f.Kind == timeline.FactCorpAction {
		return "corp_action"
	}
	if f.Kind == timeline.FactLiquidationOrADL {
		return "liquidation_or_adl"
	}
	meta, _ := f.ControlMeta()
	return meta.ReasonCode
}

func correlationFromFact(f timeline.Fact, interner spec.InstrumentInterner) spec.CorrelationEnvelope {
	meta, _ := f.ControlMeta()
	realm, _ := spec.ParseRealm(meta.RealmKey)
	var id spec.InstrumentID
	if f.InstrumentKey != 0 && interner != nil {
		id, _ = interner.InstrumentByKey(f.InstrumentKey)
	}
	return spec.CorrelationEnvelope{
		Realm: realm, SleeveID: meta.SleeveID, InstrumentID: id,
		DecisionTimeUs: meta.DecisionTimeUs, IntentID: meta.IntentID, ClientOrderID: meta.ClientOrderID,
		VenueOrderID: meta.VenueOrderID, VenueFillID: meta.VenueFillID,
	}
}

func DecodeWALRecordToFact(rec WALRecord, interner spec.MutableInterner) (timeline.Fact, bool, error) {
	switch rec.Kind {
	case WALKindFACT:
		f, err := decodeMarketFactPayload(rec.PayloadJSON, interner)
		return f, err == nil, err
	case WALKindPreSubmit, WALKindEvent, WALKindFill, WALKindHalt:
		f, err := decodeControlFactPayload(rec.PayloadJSON, interner)
		return f, err == nil, err
	case WALKindLedgerEvent:
		f, err := decodeLedgerEventPayload(rec.PayloadJSON, interner)
		return f, err == nil, err
	case WALKindSleeveQueue, WALKindCoord:
		return timeline.Fact{}, false, nil
	default:
		return timeline.Fact{}, false, fmt.Errorf("%w: unknown WAL record kind %q", ErrCorruptWAL, rec.Kind)
	}
}
