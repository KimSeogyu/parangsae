package parquet

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type sliceRowReader struct {
	facts []timeline.Fact
	idx   int
}

func (r *sliceRowReader) next() (timeline.Fact, bool, error) {
	if r.idx >= len(r.facts) {
		return timeline.Fact{}, false, nil
	}
	f := r.facts[r.idx]
	r.idx++
	return f, true, nil
}
func (*sliceRowReader) close() error { return nil }

func factsDuplicate(a, b timeline.Fact, interner spec.InstrumentInterner) bool {
	return a.Kind == b.Kind && a.TS.SourceAvailable == b.TS.SourceAvailable && a.TS.SourceEvent == b.TS.SourceEvent &&
		instrumentIDString(a.InstrumentKey, interner) == instrumentIDString(b.InstrumentKey, interner) &&
		timeline.FactDiscriminator(a) == timeline.FactDiscriminator(b)
}

func applyHeader(f timeline.Fact, h rowHeader) (timeline.Fact, error) {
	if h.Flags > 0xffff {
		return timeline.Fact{}, errInvalidFactPayload
	}
	f.Flags = uint16(h.Flags)
	return f, nil
}

func barRowToFact(r barRow, _ spec.InstrumentInterner) (timeline.Fact, error) {
	if r.Flags > 0xffff {
		return timeline.Fact{}, errInvalidFactPayload
	}
	return timeline.NewBarFact(headerToTS(r.rowHeader), r.InstrumentKey, timeline.BarPayload{
		Open: fixed.Int128FromBytes16(r.Open), High: fixed.Int128FromBytes16(r.High), Low: fixed.Int128FromBytes16(r.Low),
		Close: fixed.Int128FromBytes16(r.Close), Volume: fixed.Int128FromBytes16(r.Volume), PrevClose: fixed.Int128FromBytes16(r.PrevClose), Flags: uint16(r.Flags),
	}), nil
}

func tradeTickRowToFact(r tradeTickRow, _ spec.InstrumentInterner) (timeline.Fact, error) {
	if r.AggressorSide > 0xff {
		return timeline.Fact{}, errInvalidFactPayload
	}
	return applyHeader(timeline.NewTradeTickFact(headerToTS(r.rowHeader), r.InstrumentKey, timeline.TradeTickPayload{
		Price: fixed.Int128FromBytes16(r.Price), Qty: fixed.Int128FromBytes16(r.Qty), AggressorSide: uint8(r.AggressorSide), Sequence: r.Sequence,
	}), r.rowHeader)
}

func quoteL1RowToFact(r quoteL1Row, _ spec.InstrumentInterner) (timeline.Fact, error) {
	return applyHeader(timeline.NewQuoteL1Fact(headerToTS(r.rowHeader), r.InstrumentKey, timeline.QuoteL1Payload{
		BidPrice: fixed.Int128FromBytes16(r.BidPrice), BidQty: fixed.Int128FromBytes16(r.BidQty),
		AskPrice: fixed.Int128FromBytes16(r.AskPrice), AskQty: fixed.Int128FromBytes16(r.AskQty),
	}), r.rowHeader)
}

func fundingRateRowToFact(r fundingRateRow, _ spec.InstrumentInterner) (timeline.Fact, error) {
	return applyHeader(timeline.NewFundingRateFact(headerToTS(r.rowHeader), r.InstrumentKey, fixed.Int128FromBytes16(r.Rate), fixed.Int128FromBytes16(r.SettledCashflowOverride)), r.rowHeader)
}

func markIndexRowToFact(r markIndexRow, _ spec.InstrumentInterner) (timeline.Fact, error) {
	return applyHeader(timeline.NewMarkIndexFact(headerToTS(r.rowHeader), r.InstrumentKey, timeline.MarkIndexPayload{
		Mark: fixed.Int128FromBytes16(r.Mark), Index: fixed.Int128FromBytes16(r.Index), UnderlyingRefClose: fixed.Int128FromBytes16(r.UnderlyingRefClose),
	}), r.rowHeader)
}

func fxRateRowToFact(r fxRateRow, _ spec.InstrumentInterner) (timeline.Fact, error) {
	if len(r.FromAsset) == 0 || len(r.ToAsset) == 0 {
		return timeline.Fact{}, fmt.Errorf("%w: empty fx asset", errInvalidFactPayload)
	}
	return applyHeader(timeline.NewFXRateFact(headerToTS(r.rowHeader), r.InstrumentKey, fixed.Int128FromBytes16(r.Rate)), r.rowHeader)
}

func universeStatusRowToFact(r universeStatusRow, _ spec.InstrumentInterner) (timeline.Fact, error) {
	if r.Status > 0xff {
		return timeline.Fact{}, errInvalidFactPayload
	}
	return applyHeader(timeline.NewUniverseStatusFact(headerToTS(r.rowHeader), r.InstrumentKey, uint8(r.Status)), r.rowHeader)
}

func seriesRowToFact(r seriesRow, interner spec.InstrumentInterner) (timeline.Fact, error) {
	if r.Unit > 0xff || len(r.SeriesName) == 0 {
		return timeline.Fact{}, errInvalidFactPayload
	}
	unit := timeline.MetricUnit(uint8(r.Unit))
	if !unit.Valid() {
		return timeline.Fact{}, errInvalidFactPayload
	}
	dt := timeline.DateFromUTCMicros(timeline.UtcMicros(r.SourceEventUs))
	if krxCal, err := spec.CalendarByName("KRX"); err == nil {
		kd := krxCal.TradingDateAt(r.SourceEventUs)
		if krxCal.DayStartMicros(kd) == r.SourceEventUs {
			dt = kd
		}
	}
	p := timeline.SeriesPayload{
		Date: dt, Series: string(r.SeriesName),
		Unit: unit, Value: fixed.Int128FromBytes16(r.Value), RevisionID: string(r.RevisionID), AvailableTs: r.SourceAvailUs,
	}
	if r.InstrumentKey > 0 && interner != nil {
		if id, ok := interner.InstrumentByKey(r.InstrumentKey); ok {
			p.Symbol = id.NativeSymbol
		}
	}
	return applyHeader(timeline.NewSeriesFact(headerToTS(r.rowHeader), r.InstrumentKey, p), r.rowHeader)
}

func watermarkRowToFact(r horizonWatermarkRow, _ spec.InstrumentInterner) (timeline.Fact, error) {
	return applyHeader(timeline.NewHorizonWatermarkFact(headerToTS(r.rowHeader), r.ClockOffsetUs, uint16(r.Flags)&timeline.FactFlagDecisionBarrier != 0), r.rowHeader)
}

func decodeBookLevels(src []bookLevelRow) []timeline.BookLevel {
	if len(src) == 0 {
		return nil
	}
	out := make([]timeline.BookLevel, len(src))
	for i, lv := range src {
		out[i] = timeline.BookLevel{Price: fixed.Int128FromBytes16(lv.Price), Qty: fixed.Int128FromBytes16(lv.Qty)}
	}
	return out
}

func bookL2RowToFact(kind timeline.FactKind, r bookL2Row) (timeline.Fact, error) {
	if len(r.Bids) > maxBookL2Levels || len(r.Asks) > maxBookL2Levels {
		return timeline.Fact{}, errBookDepthExceeded
	}
	payload := timeline.BookL2Payload{Bids: decodeBookLevels(r.Bids), Asks: decodeBookLevels(r.Asks)}
	if kind == timeline.FactBookL2Snapshot {
		return applyHeader(timeline.NewBookL2SnapshotFact(headerToTS(r.rowHeader), r.InstrumentKey, r.Sequence, payload), r.rowHeader)
	}
	return applyHeader(timeline.NewBookL2DeltaFact(headerToTS(r.rowHeader), r.InstrumentKey, r.Sequence, payload), r.rowHeader)
}

func disclosureRowToFact(r disclosureRow, _ spec.InstrumentInterner) (timeline.Fact, error) {
	if len(r.RceptNo) == 0 || len(r.PayloadJSON) == 0 || r.SubKind > 0xffff {
		return timeline.Fact{}, errInvalidFactPayload
	}
	return applyHeader(timeline.NewDisclosureFact(headerToTS(r.rowHeader), r.InstrumentKey, timeline.DisclosureMeta{
		RceptNo: string(r.RceptNo), Supersedes: string(r.Supersedes), SubKind: uint16(r.SubKind),
	}, r.PayloadJSON), r.rowHeader)
}

func corpActionRowToFact(r corpActionRow, _ spec.InstrumentInterner) (timeline.Fact, error) {
	var ca timeline.CorpActionPayload
	dec, trailing := json.NewDecoder(bytes.NewReader(r.PayloadJSON)), any(nil)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ca); err != nil || dec.Decode(&trailing) != io.EOF {
		return timeline.Fact{}, errInvalidFactPayload
	}
	if !ca.Kind.Valid() || uint32(ca.Kind) != r.SubKind {
		return timeline.Fact{}, errInvalidFactPayload
	}
	return applyHeader(timeline.NewCorpActionFact(headerToTS(r.rowHeader), r.InstrumentKey, ca), r.rowHeader)
}

type jsonlFactRecord struct {
	SourceEventUs int64           `json:"source_event_us"`
	SourceAvailUs int64           `json:"source_avail_us"`
	LocalRecvUs   int64           `json:"local_recv_us"`
	IngestSeq     uint64          `json:"ingest_seq"`
	InstrumentKey uint32          `json:"instrument_key"`
	InstrumentID  string          `json:"instrument_id,omitempty"`
	Kind          string          `json:"kind"`
	Flags         uint16          `json:"flags"`
	Payload       json.RawMessage `json:"payload"`
}

func ExportJSONLFile(manifestPath, outPath string, filter forward.RangeFilter) error {
	if _, name := filepath.Split(outPath); name == "" || name == "." || name == ".." {
		return fmt.Errorf("%w: invalid output path %q", forward.ErrInvalidEntry, outPath)
	}
	fac := NewFactIteratorFactory()
	defer func() { _ = fac.Close() }()
	it, meta, err := fac.Open(manifestPath, filter)
	if err != nil {
		return err
	}
	defer func() { _ = it.Close() }()
	return writeIteratorJSONLAtomic(outPath, it, meta.Interner)
}

func writeIteratorJSONLAtomic(outPath string, it forward.FactIterator, interner spec.InstrumentInterner) error {
	dir := filepath.Dir(outPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if err := streamJSONLLines(tmp, it, interner); err != nil {
		_ = errors.Join(tmp.Close(), os.Remove(tmpPath))
		return err
	}
	if err = errors.Join(tmp.Sync(), tmp.Chmod(0o600), tmp.Close()); err == nil {
		err = os.Rename(tmpPath, outPath)
	}
	if err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return forward.SyncDir(dir)
}

type stagedPartition struct {
	tmpPath, finalPath string
	entry              partitionEntry
}

func closeReaderSlice(readers []rowReader) {
	for _, r := range readers {
		_ = r.close()
	}
}

func cleanupStaged(staged []stagedPartition) {
	for _, st := range staged {
		_ = os.Remove(st.tmpPath)
	}
}

func streamJSONLLines(w io.Writer, it forward.FactIterator, interner spec.InstrumentInterner) error {
	bw := bufio.NewWriterSize(w, 64*1024)
	for f, ok := it.Next(); ok; f, ok = it.Next() {
		payload, err := encodeFactPayloadJSON(f, interner)
		if err != nil {
			return err
		}
		line, err := json.Marshal(jsonlFactRecord{
			f.TS.SourceEvent, f.TS.SourceAvailable, f.TS.LocalReceived, f.TS.IngestSeq,
			f.InstrumentKey, instrumentIDString(f.InstrumentKey, interner), f.Kind.String(), f.Flags, payload,
		})
		if err != nil {
			return err
		}
		if _, err := bw.Write(append(line, '\n')); err != nil {
			return err
		}
	}
	if err := it.Err(); err != nil {
		return err
	}
	return bw.Flush()
}

func encodeFactPayloadJSON(f timeline.Fact, interner spec.InstrumentInterner) (json.RawMessage, error) {
	switch f.Kind {
	case timeline.FactBar:
		b, _ := f.Bar()
		return json.Marshal(struct{ Open, High, Low, Close, Volume, PrevClose fixed.Int128 }{b.Open, b.High, b.Low, b.Close, b.Volume, b.PrevClose})
	case timeline.FactTradeTick:
		tt, _ := f.TradeTick()
		return json.Marshal(struct {
			Price, Qty    fixed.Int128
			AggressorSide uint8
			Sequence      uint64
		}{tt.Price, tt.Qty, tt.AggressorSide, tt.Sequence})
	case timeline.FactQuoteL1:
		q, _ := f.QuoteL1()
		return json.Marshal(struct{ BidPrice, BidQty, AskPrice, AskQty fixed.Int128 }{q.BidPrice, q.BidQty, q.AskPrice, q.AskQty})
	case timeline.FactFundingRate:
		rate, ov, _ := f.FundingRate()
		return json.Marshal(struct{ Rate, SettledCashflowOverride fixed.Int128 }{rate, ov})
	case timeline.FactMarkIndex:
		mi, _ := f.MarkIndex()
		return json.Marshal(struct{ Mark, Index, UnderlyingRefClose fixed.Int128 }{mi.Mark, mi.Index, mi.UnderlyingRefClose})
	case timeline.FactFXRate:
		rate, _ := f.FXRate()
		return json.Marshal(struct {
			Pair string
			Rate fixed.Int128
		}{instrumentIDString(f.InstrumentKey, interner), rate})
	case timeline.FactUniverseStatus:
		st, _ := f.UniverseStatus()
		return json.Marshal(struct{ Status uint8 }{st})
	case timeline.FactSeries:
		sm, _ := f.SeriesMeta()
		return json.Marshal(struct {
			Series, Unit string
			Value        fixed.Int128
			RevisionID   string
		}{sm.Series, sm.Unit.String(), sm.Value, sm.RevisionID})
	case timeline.FactHorizonWatermark:
		off, _ := f.ClockOffsetUs()
		return json.Marshal(struct{ ClockOffsetUs int64 }{off})
	case timeline.FactBookL2Snapshot, timeline.FactBookL2Delta:
		b, _ := f.BookL2()
		return json.Marshal(struct {
			Sequence   uint64
			Bids, Asks []timeline.BookLevel
		}{f.BookSequence(), b.Bids, b.Asks})
	case timeline.FactDisclosure:
		meta, _ := f.DisclosureMeta()
		raw, _ := f.DisclosureJSON()
		return json.Marshal(struct {
			RceptNo, Supersedes string
			SubKind             uint16
			Payload             json.RawMessage
		}{meta.RceptNo, meta.Supersedes, meta.SubKind, json.RawMessage(raw)})
	case timeline.FactCorpAction:
		ca, _ := f.CorpActionData()
		return json.Marshal(ca)
	default:
		return nil, fmt.Errorf("%w: %s", errUnsupportedFactKind, f.Kind.String())
	}
}
