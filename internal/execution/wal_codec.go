package execution

import (
	"encoding/json"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	WALKindFACT        = "FACT"
	WALKindPreSubmit   = "PRE_SUBMIT"
	WALKindEvent       = "EVENT"
	WALKindFill        = "FILL"
	WALKindLedgerEvent = "LEDGER_EVENT"
	WALKindHalt        = "HALT"
	WALKindCoord       = "COORD"
	WALKindSleeveQueue = "SLEEVE_QUEUE"
)

type walFactPayload struct {
	InstrumentID string                      `json:"instrument_id"`
	Board        spec.Board                  `json:"board,omitempty"`
	Kind         timeline.FactKind           `json:"fact_kind"`
	SourceEvent  int64                       `json:"source_event"`
	SourceAvail  int64                       `json:"source_available"`
	LocalRecv    int64                       `json:"local_received"`
	IngestSeq    uint64                      `json:"ingest_seq"`
	Flags        uint16                      `json:"flags,omitempty"`
	Bar          *timeline.BarPayload        `json:"bar,omitempty"`
	TradeTick    *timeline.TradeTickPayload  `json:"trade_tick,omitempty"`
	QuoteL1      *timeline.QuoteL1Payload    `json:"quote_l1,omitempty"`
	MarkIndex    *timeline.MarkIndexPayload  `json:"mark_index,omitempty"`
	FXRate       *fixed.Int128               `json:"fx_rate,omitempty"`
	FundingRate  *fixed.Int128               `json:"funding_rate,omitempty"`
	FundingOver  *fixed.Int128               `json:"funding_override,omitempty"`
	UniStatus    *uint8                      `json:"universe_status,omitempty"`
	Series       *timeline.SeriesPayload     `json:"series,omitempty"`
	BookSeq      uint64                      `json:"book_seq,omitempty"`
	BookL2       *timeline.BookL2Payload     `json:"book_l2,omitempty"`
	DiscMeta     *timeline.DisclosureMeta    `json:"disclosure_meta,omitempty"`
	DiscJSON     json.RawMessage             `json:"disclosure_json,omitempty"`
	CorpAction   *timeline.CorpActionPayload `json:"corp_action,omitempty"`
	ClockOffset  int64                       `json:"clock_offset_us,omitempty"`
}

type walControlPayload struct {
	InstrumentID              string            `json:"instrument_id"`
	Board                     spec.Board        `json:"board,omitempty"`
	Kind                      timeline.FactKind `json:"fact_kind"`
	SourceEvent               int64             `json:"source_event"`
	SourceAvail               int64             `json:"source_available"`
	LocalRecv                 int64             `json:"local_received"`
	IngestSeq                 uint64            `json:"ingest_seq"`
	Flags                     uint16            `json:"flags,omitempty"`
	ControlSource             uint8             `json:"control_source,omitempty"`
	OrderAction               uint8             `json:"order_action,omitempty"`
	CancelStage               uint8             `json:"cancel_stage,omitempty"`
	CancelSticky              bool              `json:"cancel_sticky,omitempty"`
	HaltReasonMask            uint16            `json:"halt_reason_mask,omitempty"`
	HasPostFillIsolatedLocked bool              `json:"has_post_fill_isolated_locked,omitempty"`
	PostFillIsolatedLocked    fixed.Int128      `json:"post_fill_isolated_locked,omitempty"`
	WindowElapsed             bool              `json:"window_elapsed,omitempty"`
	ReasonCode                string            `json:"reason_code,omitempty"`
	RealmKey                  string            `json:"realm_key,omitempty"`
	SleeveID                  string            `json:"sleeve_id,omitempty"`
	IntentID                  string            `json:"intent_id,omitempty"`
	ClientOrderID             string            `json:"client_order_id,omitempty"`
	VenueOrderID              string            `json:"venue_order_id,omitempty"`
	VenueFillID               string            `json:"venue_fill_id,omitempty"`
	VenueEventID              string            `json:"venue_event_id,omitempty"`
	FeeAsset                  string            `json:"fee_asset,omitempty"`
	LocateID                  string            `json:"locate_id,omitempty"`
	DecisionTimeUs            int64             `json:"decision_time_us,omitempty"`
	SubmittedAtUs             int64             `json:"submitted_at_us,omitempty"`
	Nonce                     uint64            `json:"nonce,omitempty"`
	ExpiresAfterMs            uint64            `json:"expires_after_ms,omitempty"`
	Side                      uint8             `json:"side,omitempty"`
	OrderType                 uint8             `json:"order_type,omitempty"`
	TIF                       uint8             `json:"tif,omitempty"`
	ReduceOnly                bool              `json:"reduce_only,omitempty"`
	Qty                       fixed.Int128      `json:"qty,omitempty"`
	CumFilledQty              fixed.Int128      `json:"cum_filled_qty,omitempty"`
	Price                     fixed.Int128      `json:"price,omitempty"`
	LimitPrice                fixed.Int128      `json:"limit_price,omitempty"`
	StopPrice                 fixed.Int128      `json:"stop_price,omitempty"`
	Fee                       fixed.Int128      `json:"fee,omitempty"`
	Tax                       fixed.Int128      `json:"tax,omitempty"`
	InsuranceCredit           fixed.Int128      `json:"insurance_credit,omitempty"`
	RawJSON                   json.RawMessage   `json:"raw_json,omitempty"`
}

type walLedgerPayload struct {
	EventKind                 string                      `json:"event_kind"`
	InstrumentID              string                      `json:"instrument_id,omitempty"`
	Board                     spec.Board                  `json:"board,omitempty"`
	SourceEvent               int64                       `json:"source_event"`
	SourceAvail               int64                       `json:"source_available"`
	LocalRecv                 int64                       `json:"local_received"`
	IngestSeq                 uint64                      `json:"ingest_seq"`
	RealmKey                  string                      `json:"realm_key,omitempty"`
	SleeveID                  string                      `json:"sleeve_id,omitempty"`
	VenueEventID              string                      `json:"venue_event_id,omitempty"`
	ControlSource             uint8                       `json:"control_source,omitempty"`
	HaltReasonMask            uint16                      `json:"halt_reason_mask,omitempty"`
	SettledCashflow           fixed.Int128                `json:"settled_cashflow,omitempty"`
	CorpAction                *timeline.CorpActionPayload `json:"corp_action,omitempty"`
	FeeAsset                  string                      `json:"fee_asset,omitempty"`
	Qty                       fixed.Int128                `json:"qty,omitempty"`
	Price                     fixed.Int128                `json:"price,omitempty"`
	Fee                       fixed.Int128                `json:"fee,omitempty"`
	InsuranceCredit           fixed.Int128                `json:"insurance_credit,omitempty"`
	HasPostFillIsolatedLocked bool                        `json:"has_post_fill_isolated_locked,omitempty"`
	PostFillIsolatedLocked    fixed.Int128                `json:"post_fill_isolated_locked,omitempty"`
	RawJSON                   json.RawMessage             `json:"raw_json,omitempty"`
}

func encodeMarketFactPayload(f timeline.Fact, interner spec.InstrumentInterner) ([]byte, error) {
	idStr, board := resolveInstAndBoard(f.InstrumentKey, interner)
	p := walFactPayload{
		InstrumentID: idStr, Board: board, Kind: f.Kind,
		SourceEvent: f.TS.SourceEvent, SourceAvail: f.TS.SourceAvailable,
		LocalRecv: f.TS.LocalReceived, IngestSeq: f.TS.IngestSeq, Flags: f.Flags,
	}
	populateMarketFields(&p, f)
	return json.Marshal(p)
}

func populateMarketFields(p *walFactPayload, f timeline.Fact) {
	switch f.Kind {
	case timeline.FactBar:
		v, _ := f.Bar()
		p.Bar = &v
	case timeline.FactTradeTick:
		v, _ := f.TradeTick()
		p.TradeTick = &v
	case timeline.FactQuoteL1:
		v, _ := f.QuoteL1()
		p.QuoteL1 = &v
	case timeline.FactMarkIndex:
		v, _ := f.MarkIndex()
		p.MarkIndex = &v
	case timeline.FactFXRate:
		v, _ := f.FXRate()
		p.FXRate = &v
	case timeline.FactFundingRate:
		r, o, _ := f.FundingRate()
		p.FundingRate, p.FundingOver = &r, &o
	case timeline.FactUniverseStatus:
		v, _ := f.UniverseStatus()
		p.UniStatus = &v
	case timeline.FactSeries:
		v, _ := f.SeriesMeta()
		p.Series = &v
	case timeline.FactBookL2Snapshot, timeline.FactBookL2Delta:
		v, _ := f.BookL2()
		p.BookSeq, p.BookL2 = f.BookSequence(), &v
	case timeline.FactDisclosure:
		m, _ := f.DisclosureMeta()
		j, _ := f.DisclosureJSON()
		p.DiscMeta, p.DiscJSON = &m, json.RawMessage(j)
	case timeline.FactCorpAction:
		v, _ := f.CorpActionData()
		p.CorpAction = &v
	case timeline.FactHorizonWatermark:
		p.ClockOffset, _ = f.ClockOffsetUs()
	}
}

func decodeMarketFactPayload(raw []byte, interner spec.MutableInterner) (timeline.Fact, error) {
	return decodeMarketFactPayloadCached(raw, interner, nil)
}

type instBoardCacheKey struct {
	idStr string
	board spec.Board
}

func decodeMarketFactPayloadCached(raw []byte, interner spec.MutableInterner, cache map[instBoardCacheKey]uint32) (timeline.Fact, error) {
	var p walFactPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return timeline.Fact{}, err
	}
	var key uint32
	if p.InstrumentID != "" {
		ck := instBoardCacheKey{idStr: p.InstrumentID, board: p.Board}
		if cached, ok := cache[ck]; ok {
			key = cached
		} else {
			var err error
			key, err = internPayloadInst(p.InstrumentID, p.Board, interner)
			if err != nil {
				return timeline.Fact{}, err
			}
			if cache != nil {
				cache[ck] = key
			}
		}
	}
	ts := timeline.Timestamps{
		SourceEvent: p.SourceEvent, SourceAvailable: p.SourceAvail,
		LocalReceived: p.LocalRecv, IngestSeq: p.IngestSeq,
	}
	return buildMarketFactFromPayload(ts, key, p)
}

func buildMarketFactFromPayload(ts timeline.Timestamps, key uint32, p walFactPayload) (timeline.Fact, error) {
	var f timeline.Fact
	switch p.Kind {
	case timeline.FactBar:
		f = timeline.NewBarFact(ts, key, derefOrZero(p.Bar))
	case timeline.FactTradeTick:
		f = timeline.NewTradeTickFact(ts, key, derefOrZero(p.TradeTick))
	case timeline.FactQuoteL1:
		f = timeline.NewQuoteL1Fact(ts, key, derefOrZero(p.QuoteL1))
	case timeline.FactMarkIndex:
		f = timeline.NewMarkIndexFact(ts, key, derefOrZero(p.MarkIndex))
	case timeline.FactFXRate:
		f = timeline.NewFXRateFact(ts, key, derefOrZero(p.FXRate))
	case timeline.FactFundingRate:
		f = timeline.NewFundingRateFact(ts, key, derefOrZero(p.FundingRate), derefOrZero(p.FundingOver))
	case timeline.FactUniverseStatus:
		f = timeline.NewUniverseStatusFact(ts, key, derefOrZero(p.UniStatus))
	case timeline.FactSeries:
		f = timeline.NewSeriesFact(ts, key, derefOrZero(p.Series))
	case timeline.FactBookL2Snapshot:
		f = timeline.NewBookL2SnapshotFact(ts, key, p.BookSeq, derefOrZero(p.BookL2))
	case timeline.FactBookL2Delta:
		f = timeline.NewBookL2DeltaFact(ts, key, p.BookSeq, derefOrZero(p.BookL2))
	case timeline.FactDisclosure:
		f = timeline.NewDisclosureFact(ts, key, derefOrZero(p.DiscMeta), p.DiscJSON)
	case timeline.FactCorpAction:
		f = timeline.NewCorpActionFact(ts, key, derefOrZero(p.CorpAction))
	case timeline.FactHorizonWatermark:
		f = timeline.NewHorizonWatermarkFact(ts, p.ClockOffset, p.Flags&timeline.FactFlagDecisionBarrier != 0)
	default:
		return timeline.Fact{}, fmt.Errorf("%w: unsupported market fact kind %v", ErrCorruptWAL, p.Kind)
	}
	f.Flags = p.Flags
	return f, nil
}

func resolveInstAndBoard(key uint32, interner spec.InstrumentInterner) (string, spec.Board) {
	if key == 0 || interner == nil {
		return "", ""
	}
	id, ok := interner.InstrumentByKey(key)
	if !ok || id.IsZero() {
		return "", ""
	}
	board, _ := interner.BoardFor(id)
	return id.String(), board
}

func internPayloadInst(idStr string, board spec.Board, interner spec.MutableInterner) (uint32, error) {
	if idStr == "" {
		return 0, nil
	}
	id, err := spec.ParseInstrumentID(idStr)
	if err != nil {
		return 0, err
	}
	if interner == nil {
		return 0, nil
	}
	return interner.Intern(id, board), nil
}

func derefOrZero[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
