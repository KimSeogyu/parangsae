package parquet

import (
	"cmp"
	"container/heap"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/parquet-go/parquet-go"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const readBatchSize = 1024

type rowReader interface {
	next() (timeline.Fact, bool, error)
	close() error
}

func openFileRowReader(kind timeline.FactKind, path, wantSHA string, interner spec.InstrumentInterner) (rowReader, error) {
	file, info, err := openRegularNoFollow(path)
	if err != nil {
		return nil, err
	}
	if wantSHA != "" {
		h := sha256.New()
		if _, err := io.Copy(h, io.NewSectionReader(file, 0, info.Size())); err != nil || hex.EncodeToString(h.Sum(nil)) != wantSHA {
			_ = file.Close()
			return nil, errors.Join(err, fmt.Errorf("%w: partition %s", forward.ErrHashMismatch, path))
		}
	}
	pf, err := parquet.OpenFile(io.NewSectionReader(file, 0, info.Size()), info.Size(), parquet.SkipBloomFilters(true))
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return newRowReader(kind, pf, interner, &fdLease{file: file, size: info.Size()})
}

type typedRowReader[T any] struct {
	reader   *parquet.GenericReader[T]
	buf      []T
	pos, n   int
	eof      bool
	interner spec.InstrumentInterner
	toFact   func(T, spec.InstrumentInterner) (timeline.Fact, error)
	lease    *fdLease
}

func newTypedRowReader[T any](pf *parquet.File, interner spec.InstrumentInterner, toFact func(T, spec.InstrumentInterner) (timeline.Fact, error), lease *fdLease) (rowReader, error) {
	if _, err := parquet.Convert(parquet.SchemaOf(new(T)), pf.Schema()); err != nil {
		if lease != nil {
			_ = lease.release()
		}
		return nil, fmt.Errorf("%w: schema mismatch: %w", errInvalidManifest, err)
	}
	return &typedRowReader[T]{reader: parquet.NewGenericReader[T](pf), buf: make([]T, readBatchSize), interner: interner, toFact: toFact, lease: lease}, nil
}

func (r *typedRowReader[T]) next() (timeline.Fact, bool, error) {
	for r.pos >= r.n {
		if r.eof {
			return timeline.Fact{}, false, nil
		}
		n, err := r.reader.Read(r.buf)
		r.eof = errors.Is(err, io.EOF)
		if err != nil && !r.eof {
			return timeline.Fact{}, false, err
		}
		if n == 0 {
			return timeline.Fact{}, false, nil
		}
		r.pos, r.n = 0, n
	}
	row := r.buf[r.pos]
	r.pos++
	f, err := r.toFact(row, r.interner)
	return f, err == nil, err
}

func (r *typedRowReader[T]) close() error {
	var err error
	if r.reader != nil {
		err = r.reader.Close()
	}
	if r.lease != nil {
		err = errors.Join(err, r.lease.release())
	}
	r.reader, r.lease = nil, nil
	return err
}

func newRowReader(kind timeline.FactKind, pf *parquet.File, interner spec.InstrumentInterner, lease *fdLease) (rowReader, error) {
	switch kind {
	case timeline.FactUniverseStatus:
		return newTypedRowReader(pf, interner, universeStatusRowToFact, lease)
	case timeline.FactCorpAction:
		return newTypedRowReader(pf, interner, corpActionRowToFact, lease)
	case timeline.FactFXRate:
		return newTypedRowReader(pf, interner, fxRateRowToFact, lease)
	case timeline.FactMarkIndex:
		return newTypedRowReader(pf, interner, markIndexRowToFact, lease)
	case timeline.FactFundingRate:
		return newTypedRowReader(pf, interner, fundingRateRowToFact, lease)
	case timeline.FactBar:
		return newTypedRowReader(pf, interner, barRowToFact, lease)
	case timeline.FactQuoteL1:
		return newTypedRowReader(pf, interner, quoteL1RowToFact, lease)
	case timeline.FactTradeTick:
		return newTypedRowReader(pf, interner, tradeTickRowToFact, lease)
	case timeline.FactBookL2Snapshot, timeline.FactBookL2Delta:
		return newTypedRowReader(pf, interner, func(r bookL2Row, _ spec.InstrumentInterner) (timeline.Fact, error) { return bookL2RowToFact(kind, r) }, lease)
	case timeline.FactSeries:
		return newTypedRowReader(pf, interner, seriesRowToFact, lease)
	case timeline.FactDisclosure:
		return newTypedRowReader(pf, interner, disclosureRowToFact, lease)
	case timeline.FactHorizonWatermark:
		return newTypedRowReader(pf, interner, watermarkRowToFact, lease)
	default:
		if lease != nil {
			_ = lease.release()
		}
		return nil, fmt.Errorf("%w: %s", errUnsupportedFactKind, kind.String())
	}
}

func instrumentIDString(key uint32, interner spec.InstrumentInterner) string {
	if key == 0 || interner == nil {
		return ""
	}
	id, _ := interner.InstrumentByKey(key)
	return id.String()
}

func compareFacts(a, b timeline.Fact, interner spec.InstrumentInterner) int {
	return cmp.Or(
		cmp.Compare(a.TS.SourceAvailable, b.TS.SourceAvailable),
		cmp.Compare(timeline.FactKindPriority(a.Kind), timeline.FactKindPriority(b.Kind)),
		cmp.Compare(a.TS.SourceEvent, b.TS.SourceEvent),
		strings.Compare(instrumentIDString(a.InstrumentKey, interner), instrumentIDString(b.InstrumentKey, interner)),
		strings.Compare(timeline.FactDiscriminator(a), timeline.FactDiscriminator(b)),
		cmp.Compare(a.TS.IngestSeq, b.TS.IngestSeq),
	)
}

type heapItem struct {
	fact   timeline.Fact
	reader rowReader
}

type factHeap struct {
	items    []heapItem
	interner spec.InstrumentInterner
}

func (h *factHeap) Len() int      { return len(h.items) }
func (h *factHeap) Swap(i, j int) { h.items[i], h.items[j] = h.items[j], h.items[i] }
func (h *factHeap) Push(x any)    { h.items = append(h.items, x.(heapItem)) }
func (h *factHeap) Less(i, j int) bool {
	return compareFacts(h.items[i].fact, h.items[j].fact, h.interner) < 0
}
func (h *factHeap) Pop() any {
	n := len(h.items) - 1
	item := h.items[n]
	h.items[n], h.items = heapItem{}, h.items[:n]
	return item
}

type kwayIterator struct {
	fac      *parquetFactory
	baseDir  string
	meta     forward.ManifestMeta
	filter   forward.RangeFilter
	instSet  map[uint32]bool
	months   []string
	byMonth  map[string][]partitionEntry
	monthIdx int
	heap     factHeap
	readers  []rowReader
	err      error
	closed   bool
}

func (f *parquetFactory) openPlanned(manifestPath string, meta forward.ManifestMeta, doc manifestDoc, filter forward.RangeFilter) (forward.FactIterator, forward.ManifestMeta, error) {
	if filter.MaxAvailUs > 0 && filter.MinAvailUs > 0 && filter.MaxAvailUs < filter.MinAvailUs {
		return nil, forward.ManifestMeta{}, fmt.Errorf("%w: reversed range filter", forward.ErrInvalidEntry)
	}
	baseDir, byMonth, kindSet := filepath.Dir(manifestPath), map[string][]partitionEntry{}, makeSet(filter.Kinds)
	for _, p := range doc.Partitions {
		k, _ := timeline.ParseFactKind(p.Kind)
		if (len(kindSet) > 0 && !kindSet[k]) || (filter.MinAvailUs > 0 && p.MaxAvailUs < filter.MinAvailUs) || (filter.MaxAvailUs > 0 && p.MinAvailUs > filter.MaxAvailUs) {
			continue
		}
		if err := f.verifyPartitionSHA(baseDir, p); err != nil {
			return nil, forward.ManifestMeta{}, err
		}
		byMonth[p.Month] = append(byMonth[p.Month], p)
	}
	months := make([]string, 0, len(byMonth))
	for m := range byMonth {
		months = append(months, m)
	}
	slices.Sort(months)
	return &kwayIterator{fac: f, baseDir: baseDir, meta: meta, filter: filter, instSet: makeSet(filter.InstrumentKeys), months: months, byMonth: byMonth, heap: factHeap{interner: meta.Interner}}, meta, nil
}

func makeSet[K comparable](items []K) map[K]bool {
	if len(items) == 0 {
		return nil
	}
	m := make(map[K]bool, len(items))
	addSet(m, items)
	return m
}

func (it *kwayIterator) Next() (timeline.Fact, bool) {
	for !it.closed && it.err == nil {
		if it.heap.Len() == 0 {
			if !it.advanceMonth() {
				return timeline.Fact{}, false
			}
			continue
		}
		item := heap.Pop(&it.heap).(heapItem)
		if nf, ok, err := it.nextFiltered(item.reader); err != nil {
			it.err = err
			_ = it.Close()
			return timeline.Fact{}, false
		} else if ok {
			heap.Push(&it.heap, heapItem{nf, item.reader})
		} else {
			_ = item.reader.close()
		}
		return item.fact, true
	}
	return timeline.Fact{}, false
}

func (it *kwayIterator) Err() error { return it.err }
func (it *kwayIterator) Close() error {
	it.closed = true
	var firstErr error
	for _, r := range it.readers {
		firstErr = errors.Join(firstErr, r.close())
	}
	it.readers, it.heap.items = nil, nil
	return firstErr
}

func (it *kwayIterator) advanceMonth() bool {
	if err := it.Close(); err != nil {
		it.err = err
		return false
	}
	it.closed = false
	for it.monthIdx < len(it.months) {
		m := it.months[it.monthIdx]
		it.monthIdx++
		for _, p := range it.byMonth[m] {
			if item, ok, err := it.openMonthPartition(p); err != nil {
				it.err = err
				_ = it.Close()
				return false
			} else if ok {
				it.readers = append(it.readers, item.reader)
				heap.Push(&it.heap, item)
			}
		}
		if it.heap.Len() > 0 {
			return true
		}
	}
	return false
}

func (it *kwayIterator) openMonthPartition(p partitionEntry) (heapItem, bool, error) {
	kind, err := timeline.ParseFactKind(p.Kind)
	if err != nil {
		return heapItem{}, false, err
	}
	lease, err := it.fac.acquireLease(it.baseDir, p)
	if err != nil {
		return heapItem{}, false, err
	}
	pf, err := parquet.OpenFile(io.NewSectionReader(lease.file, 0, lease.size), lease.size, parquet.SkipBloomFilters(true))
	if err != nil {
		_ = lease.release()
		return heapItem{}, false, err
	}
	rr, err := newRowReader(kind, pf, it.meta.Interner, lease)
	if err != nil {
		return heapItem{}, false, err
	}
	f, ok, err := it.nextFiltered(rr)
	if err != nil || !ok {
		_ = rr.close()
		return heapItem{}, false, err
	}
	return heapItem{f, rr}, true, nil
}

func (it *kwayIterator) nextFiltered(rr rowReader) (timeline.Fact, bool, error) {
	for {
		f, ok, err := rr.next()
		if !ok || err != nil || (it.filter.MaxAvailUs > 0 && f.TS.SourceAvailable > it.filter.MaxAvailUs) {
			return timeline.Fact{}, false, err
		}
		if (it.filter.MinAvailUs > 0 && f.TS.SourceAvailable < it.filter.MinAvailUs) || (it.instSet != nil && !it.instSet[f.InstrumentKey]) {
			continue
		}
		return f, true, nil
	}
}
