package parquet

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/parquet-go/parquet-go"

	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	rowGroupMaxRows = 16384
	maxBookL2Levels = 20
)

var (
	errUnsupportedFactKind = errors.New("parquet: unsupported fact kind")
	errInvalidFactPayload  = errors.New("parquet: invalid fact payload")
	errBookDepthExceeded   = errors.New("parquet: book l2 depth exceeds 20 levels")
	errUnknownInstrument   = errors.New("parquet: unknown instrument key")
)

type rowHeader struct {
	SourceEventUs int64  `parquet:"source_event_us"`
	SourceAvailUs int64  `parquet:"source_avail_us"`
	LocalRecvUs   int64  `parquet:"local_recv_us"`
	IngestSeq     uint64 `parquet:"ingest_seq"`
	InstrumentKey uint32 `parquet:"instrument_key"`
	Flags         uint32 `parquet:"flags"`
}

type barRow struct {
	rowHeader
	Open      [16]byte `parquet:"open"`
	High      [16]byte `parquet:"high"`
	Low       [16]byte `parquet:"low"`
	Close     [16]byte `parquet:"close"`
	Volume    [16]byte `parquet:"volume"`
	PrevClose [16]byte `parquet:"prev_close"`
}

type tradeTickRow struct {
	rowHeader
	Price         [16]byte `parquet:"price"`
	Qty           [16]byte `parquet:"qty"`
	AggressorSide uint32   `parquet:"aggressor_side"`
	Sequence      uint64   `parquet:"sequence"`
}

type quoteL1Row struct {
	rowHeader
	BidPrice [16]byte `parquet:"bid_price"`
	BidQty   [16]byte `parquet:"bid_qty"`
	AskPrice [16]byte `parquet:"ask_price"`
	AskQty   [16]byte `parquet:"ask_qty"`
}

type fundingRateRow struct {
	rowHeader
	Rate                    [16]byte `parquet:"rate"`
	SettledCashflowOverride [16]byte `parquet:"settled_cashflow_override"`
}

type markIndexRow struct {
	rowHeader
	Mark               [16]byte `parquet:"mark"`
	Index              [16]byte `parquet:"index"`
	UnderlyingRefClose [16]byte `parquet:"underlying_ref_close"`
}

type fxRateRow struct {
	rowHeader
	FromAsset []byte   `parquet:"from_asset"`
	ToAsset   []byte   `parquet:"to_asset"`
	Rate      [16]byte `parquet:"rate"`
}

type universeStatusRow struct {
	rowHeader
	Status uint32 `parquet:"status"`
}

type seriesRow struct {
	rowHeader
	Value      [16]byte `parquet:"value"`
	SeriesName []byte   `parquet:"series_name"`
	Unit       uint32   `parquet:"unit"`
	RevisionID []byte   `parquet:"revision_id"`
}

type horizonWatermarkRow struct {
	rowHeader
	ClockOffsetUs int64 `parquet:"clock_offset_us"`
}

type bookLevelRow struct {
	Price [16]byte `parquet:"price"`
	Qty   [16]byte `parquet:"qty"`
}

type bookL2Row struct {
	rowHeader
	Bids     []bookLevelRow `parquet:"bids,list"`
	Asks     []bookLevelRow `parquet:"asks,list"`
	Sequence uint64         `parquet:"sequence"`
}

type disclosureRow struct {
	rowHeader
	SubKind     uint32 `parquet:"sub_kind"`
	PayloadJSON []byte `parquet:"payload_json"`
	RceptNo     []byte `parquet:"rcept_no"`
	Supersedes  []byte `parquet:"supersedes"`
}

type corpActionRow struct {
	rowHeader
	SubKind     uint32 `parquet:"sub_kind"`
	PayloadJSON []byte `parquet:"payload_json"`
}

func isParquetFactKind(k timeline.FactKind) bool {
	return k >= timeline.FactUniverseStatus && k <= timeline.FactHorizonWatermark
}

func validateFactForParquet(f timeline.Fact, interner spec.InstrumentInterner) error {
	if !isParquetFactKind(f.Kind) {
		return fmt.Errorf("%w: %s", errUnsupportedFactKind, f.Kind.String())
	}
	if f.TS.SourceEvent <= 0 || f.TS.SourceAvailable <= 0 || f.TS.SourceAvailable < f.TS.SourceEvent {
		return fmt.Errorf("%w: invalid timestamps", errInvalidFactPayload)
	}
	if f.InstrumentKey > 0 {
		if interner == nil {
			return fmt.Errorf("%w: %d", errUnknownInstrument, f.InstrumentKey)
		}
		if _, ok := interner.InstrumentByKey(f.InstrumentKey); !ok {
			return fmt.Errorf("%w: %d", errUnknownInstrument, f.InstrumentKey)
		}
	}
	return nil
}

func makeHeader(f timeline.Fact) rowHeader {
	return rowHeader{f.TS.SourceEvent, f.TS.SourceAvailable, f.TS.LocalReceived, f.TS.IngestSeq, f.InstrumentKey, uint32(f.Flags)}
}
func headerToTS(h rowHeader) timeline.Timestamps {
	return timeline.Timestamps{SourceEvent: h.SourceEventUs, SourceAvailable: h.SourceAvailUs, LocalReceived: h.LocalRecvUs, IngestSeq: h.IngestSeq}
}

func factToBarRow(f timeline.Fact, _ spec.InstrumentInterner) (barRow, error) {
	b, _ := f.Bar()
	return barRow{makeHeader(f), b.Open.Bytes16(), b.High.Bytes16(), b.Low.Bytes16(), b.Close.Bytes16(), b.Volume.Bytes16(), b.PrevClose.Bytes16()}, nil
}

func factToTradeTickRow(f timeline.Fact, _ spec.InstrumentInterner) (tradeTickRow, error) {
	tt, _ := f.TradeTick()
	return tradeTickRow{makeHeader(f), tt.Price.Bytes16(), tt.Qty.Bytes16(), uint32(tt.AggressorSide), tt.Sequence}, nil
}

func factToQuoteL1Row(f timeline.Fact, _ spec.InstrumentInterner) (quoteL1Row, error) {
	q, _ := f.QuoteL1()
	return quoteL1Row{makeHeader(f), q.BidPrice.Bytes16(), q.BidQty.Bytes16(), q.AskPrice.Bytes16(), q.AskQty.Bytes16()}, nil
}

func factToFundingRateRow(f timeline.Fact, _ spec.InstrumentInterner) (fundingRateRow, error) {
	rate, ov, _ := f.FundingRate()
	return fundingRateRow{makeHeader(f), rate.Bytes16(), ov.Bytes16()}, nil
}

func factToMarkIndexRow(f timeline.Fact, _ spec.InstrumentInterner) (markIndexRow, error) {
	mi, _ := f.MarkIndex()
	return markIndexRow{makeHeader(f), mi.Mark.Bytes16(), mi.Index.Bytes16(), mi.UnderlyingRefClose.Bytes16()}, nil
}

func factToFXRateRow(f timeline.Fact, interner spec.InstrumentInterner) (fxRateRow, error) {
	rate, _ := f.FXRate()
	id, ok := interner.InstrumentByKey(f.InstrumentKey)
	if !ok {
		return fxRateRow{}, fmt.Errorf("%w: %d", errUnknownInstrument, f.InstrumentKey)
	}
	fromAsset, toAsset, cut := strings.Cut(id.NativeSymbol, "/")
	if !cut || fromAsset == "" || toAsset == "" {
		return fxRateRow{}, fmt.Errorf("%w: fx symbol %q", errInvalidFactPayload, id.NativeSymbol)
	}
	return fxRateRow{makeHeader(f), []byte(fromAsset), []byte(toAsset), rate.Bytes16()}, nil
}

func factToUniverseStatusRow(f timeline.Fact, _ spec.InstrumentInterner) (universeStatusRow, error) {
	st, _ := f.UniverseStatus()
	return universeStatusRow{makeHeader(f), uint32(st)}, nil
}

func factToSeriesRow(f timeline.Fact, _ spec.InstrumentInterner) (seriesRow, error) {
	sm, ok := f.SeriesMeta()
	if !ok || !sm.Unit.Valid() || sm.Series == "" {
		return seriesRow{}, errInvalidFactPayload
	}
	return seriesRow{makeHeader(f), sm.Value.Bytes16(), []byte(sm.Series), uint32(sm.Unit), []byte(sm.RevisionID)}, nil
}

func factToWatermarkRow(f timeline.Fact, _ spec.InstrumentInterner) (horizonWatermarkRow, error) {
	off, ok := f.ClockOffsetUs()
	if !ok {
		return horizonWatermarkRow{}, errInvalidFactPayload
	}
	return horizonWatermarkRow{makeHeader(f), off}, nil
}

func factToBookL2Row(f timeline.Fact, _ spec.InstrumentInterner) (bookL2Row, error) {
	b, ok := f.BookL2()
	if !ok || len(b.Bids) > maxBookL2Levels || len(b.Asks) > maxBookL2Levels {
		return bookL2Row{}, errBookDepthExceeded
	}
	bids, asks := make([]bookLevelRow, len(b.Bids)), make([]bookLevelRow, len(b.Asks))
	for i, lv := range b.Bids {
		bids[i] = bookLevelRow{lv.Price.Bytes16(), lv.Qty.Bytes16()}
	}
	for i, lv := range b.Asks {
		asks[i] = bookLevelRow{lv.Price.Bytes16(), lv.Qty.Bytes16()}
	}
	return bookL2Row{makeHeader(f), bids, asks, f.BookSequence()}, nil
}

func factToDisclosureRow(f timeline.Fact, _ spec.InstrumentInterner) (disclosureRow, error) {
	meta, ok := f.DisclosureMeta()
	raw, okJSON := f.DisclosureJSON()
	if !ok || !okJSON || meta.RceptNo == "" {
		return disclosureRow{}, errInvalidFactPayload
	}
	return disclosureRow{makeHeader(f), uint32(meta.SubKind), raw, []byte(meta.RceptNo), []byte(meta.Supersedes)}, nil
}

func factToCorpActionRow(f timeline.Fact, _ spec.InstrumentInterner) (corpActionRow, error) {
	ca, ok := f.CorpActionData()
	if !ok || !ca.Kind.Valid() {
		return corpActionRow{}, errInvalidFactPayload
	}
	raw, err := json.Marshal(ca)
	return corpActionRow{makeHeader(f), uint32(ca.Kind), raw}, err
}

type rowWriter interface {
	writeFact(f timeline.Fact, interner spec.InstrumentInterner) error
	close() error
}

type typedRowWriter[T any] struct {
	w     *parquet.GenericWriter[T]
	toRow func(timeline.Fact, spec.InstrumentInterner) (T, error)
	buf   []T
}

func newTypedRowWriter[T any](out io.Writer, toRow func(timeline.Fact, spec.InstrumentInterner) (T, error)) rowWriter {
	return &typedRowWriter[T]{w: parquet.NewGenericWriter[T](out, parquet.MaxRowsPerRowGroup(rowGroupMaxRows)), toRow: toRow, buf: make([]T, 0, 1024)}
}

func (w *typedRowWriter[T]) writeFact(f timeline.Fact, interner spec.InstrumentInterner) error {
	row, err := w.toRow(f, interner)
	if err != nil {
		return err
	}
	w.buf = append(w.buf, row)
	if len(w.buf) < rowGroupMaxRows {
		return nil
	}
	_, err = w.w.Write(w.buf)
	w.buf = w.buf[:0]
	return err
}

func (w *typedRowWriter[T]) close() error {
	var err error
	if len(w.buf) > 0 {
		_, err = w.w.Write(w.buf)
	}
	w.buf = nil
	return errors.Join(err, w.w.Close())
}

func newRowWriter(kind timeline.FactKind, out io.Writer) (rowWriter, error) {
	switch kind {
	case timeline.FactUniverseStatus:
		return newTypedRowWriter(out, factToUniverseStatusRow), nil
	case timeline.FactCorpAction:
		return newTypedRowWriter(out, factToCorpActionRow), nil
	case timeline.FactFXRate:
		return newTypedRowWriter(out, factToFXRateRow), nil
	case timeline.FactMarkIndex:
		return newTypedRowWriter(out, factToMarkIndexRow), nil
	case timeline.FactFundingRate:
		return newTypedRowWriter(out, factToFundingRateRow), nil
	case timeline.FactBar:
		return newTypedRowWriter(out, factToBarRow), nil
	case timeline.FactQuoteL1:
		return newTypedRowWriter(out, factToQuoteL1Row), nil
	case timeline.FactTradeTick:
		return newTypedRowWriter(out, factToTradeTickRow), nil
	case timeline.FactBookL2Snapshot, timeline.FactBookL2Delta:
		return newTypedRowWriter(out, factToBookL2Row), nil
	case timeline.FactSeries:
		return newTypedRowWriter(out, factToSeriesRow), nil
	case timeline.FactDisclosure:
		return newTypedRowWriter(out, factToDisclosureRow), nil
	case timeline.FactHorizonWatermark:
		return newTypedRowWriter(out, factToWatermarkRow), nil
	default:
		return nil, fmt.Errorf("%w: %s", errUnsupportedFactKind, kind.String())
	}
}

func sortAndCheckSlice(facts []timeline.Fact, interner spec.InstrumentInterner) error {
	slices.SortStableFunc(facts, func(a, b timeline.Fact) int { return compareFacts(a, b, interner) })
	for i := 1; i < len(facts); i++ {
		if factsDuplicate(facts[i-1], facts[i], interner) {
			return ErrDuplicateFact
		}
	}
	return nil
}

func writeSpillRun(spillDir string, kind timeline.FactKind, facts []timeline.Fact, interner spec.InstrumentInterner) (string, error) {
	f, err := os.CreateTemp(spillDir, "run-*.parquet")
	if err != nil {
		return "", err
	}
	rw, err := newRowWriter(kind, f)
	for i := 0; err == nil && i < len(facts); i++ {
		err = rw.writeFact(facts[i], interner)
	}
	if rw != nil {
		err = errors.Join(err, rw.close())
	}
	return f.Name(), errors.Join(err, f.Close())
}
