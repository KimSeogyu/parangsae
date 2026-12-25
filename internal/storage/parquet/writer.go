package parquet

import (
	"cmp"
	"container/heap"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type bucketKey struct {
	kind  timeline.FactKind
	month string
}

type bucketData struct {
	mem    []timeline.Fact
	spills []string
}

func WriteDatasetStream(outDir, manifestPath string, meta WriteMeta, src forward.FactIterator) (forward.ManifestMeta, error) {
	bw, err := NewBucketWriter(outDir, manifestPath, meta, false)
	return runBucketIterator(bw, err, src)
}

func AppendAndMergeStream(outDir, manifestPath string, meta WriteMeta, incoming forward.FactIterator) (forward.ManifestMeta, error) {
	bw, err := NewBucketWriter(outDir, manifestPath, meta, true)
	return runBucketIterator(bw, err, incoming)
}

func runBucketIterator(bw *BucketWriter, err error, it forward.FactIterator) (forward.ManifestMeta, error) {
	if err != nil {
		return forward.ManifestMeta{}, err
	}
	defer func() { _ = bw.Close() }()
	if it == nil {
		return forward.ManifestMeta{}, fmt.Errorf("%w: nil fact iterator", forward.ErrInvalidEntry)
	}
	for f, ok := it.Next(); ok; f, ok = it.Next() {
		if err := bw.Add(f); err != nil {
			return forward.ManifestMeta{}, err
		}
	}
	if err := it.Err(); err != nil {
		return forward.ManifestMeta{}, err
	}
	return bw.Commit()
}

type BucketWriter struct {
	outDir, manifestPath, existingDir, spillDir string
	meta                                        WriteMeta
	closed                                      bool
	existingParts                               map[bucketKey]partitionEntry
	interner                                    spec.MutableInterner
	inInterner                                  spec.InstrumentInterner
	buckets                                     map[bucketKey]*bucketData
	inMemCount, maxInMem                        int
	summary                                     summaryTracker
}

func NewBucketWriter(outDir, manifestPath string, meta WriteMeta, appendMode bool) (*BucketWriter, error) {
	if err := validateWriteMeta(meta); err != nil {
		return nil, err
	}
	bw := &BucketWriter{
		outDir: outDir, manifestPath: manifestPath, meta: meta, existingParts: map[bucketKey]partitionEntry{},
		inInterner: meta.Interner, buckets: map[bucketKey]*bucketData{}, maxInMem: maxInMemoryFacts, summary: newSummaryTracker(),
	}
	if !appendMode {
		bw.interner = spec.NewMutableInternerFrom(meta.Interner)
	} else if err := bw.initAppend(manifestPath, meta); err != nil {
		return nil, err
	}
	if bw.inInterner == nil {
		bw.inInterner = bw.interner
	}
	return bw, nil
}

func (w *BucketWriter) initAppend(manifestPath string, meta WriteMeta) error {
	doc, existingMeta, err := readAndValidateManifest(manifestPath)
	if err != nil {
		return err
	}
	if doc.Split != meta.Split || doc.AssetClass != meta.AssetClass || doc.BarInterval != meta.BarInterval ||
		doc.HoldoutStart != meta.HoldoutStart || doc.HoldoutEnd != meta.HoldoutEnd {
		return ErrManifestMetaMismatch
	}
	w.existingDir, w.interner = filepath.Dir(manifestPath), spec.NewMutableInternerFrom(existingMeta.Interner)
	w.summary.seedFromManifest(doc, existingMeta.PresentKinds)
	for _, p := range doc.Partitions {
		k, _ := timeline.ParseFactKind(p.Kind)
		w.existingParts[bucketKey{k, p.Month}] = p
	}
	w.meta.QuarantinedDisclosures = mergeQuarantined(doc.QuarantinedDisclosures, meta.QuarantinedDisclosures)
	return nil
}

func (w *BucketWriter) Add(f timeline.Fact) error {
	if w.closed {
		return errFactoryClosed
	}
	if err := validateFactForParquet(f, w.inInterner); err != nil {
		return err
	}
	if f.InstrumentKey > 0 {
		id, _ := w.inInterner.InstrumentByKey(f.InstrumentKey)
		board, _ := w.inInterner.BoardFor(id)
		if eb, ok := w.interner.BoardFor(id); ok && board != "" && eb != board {
			return fmt.Errorf("%w: board mismatch for %s", ErrManifestMetaMismatch, id)
		}
		f.InstrumentKey = w.interner.Intern(id, board)
	}
	w.summary.record(f, w.interner)
	key := bucketKey{f.Kind, time.UnixMicro(f.TS.SourceAvailable).UTC().Format("2006-01")}
	if w.buckets[key] == nil {
		w.buckets[key] = &bucketData{}
	}
	w.buckets[key].mem = append(w.buckets[key].mem, f)
	w.inMemCount++
	if w.inMemCount >= w.maxInMem {
		return w.spillAll()
	}
	return nil
}

func (w *BucketWriter) spillAll() error {
	if w.spillDir == "" {
		var err error
		if err = os.MkdirAll(w.outDir, 0o755); err == nil {
			w.spillDir, err = os.MkdirTemp(w.outDir, ".spill-*")
		}
		if err != nil {
			return err
		}
	}
	for key, bd := range w.buckets {
		if len(bd.mem) == 0 {
			continue
		}
		if err := sortAndCheckSlice(bd.mem, w.interner); err != nil {
			return err
		}
		path, err := writeSpillRun(w.spillDir, key.kind, bd.mem, w.interner)
		if err != nil {
			return err
		}
		bd.spills, bd.mem = append(bd.spills, path), nil
	}
	w.inMemCount = 0
	return nil
}

func (w *BucketWriter) Commit() (forward.ManifestMeta, error) {
	if w.closed {
		return forward.ManifestMeta{}, errFactoryClosed
	}
	keys := slices.SortedFunc(maps.Keys(w.buckets), func(a, b bucketKey) int {
		return cmp.Or(cmp.Compare(a.month, b.month), cmp.Compare(timeline.FactKindPriority(a.kind), timeline.FactKindPriority(b.kind)))
	})
	staged := make([]stagedPartition, 0, len(keys))
	for _, k := range keys {
		st, err := w.mergeBucket(k, w.buckets[k])
		if err != nil {
			cleanupStaged(staged)
			return forward.ManifestMeta{}, err
		}
		staged = append(staged, st)
	}
	if err := w.publishStaged(staged); err != nil {
		cleanupStaged(staged)
		return forward.ManifestMeta{}, err
	}
	_, outMeta, err := readAndValidateManifest(w.manifestPath)
	return outMeta, err
}

func (w *BucketWriter) publishStaged(staged []stagedPartition) error {
	parts := make([]partitionEntry, 0, len(staged)+len(w.existingParts))
	for k, p := range w.existingParts {
		if w.buckets[k] == nil {
			parts = append(parts, p)
		}
	}
	syncDirs := map[string]bool{}
	for _, st := range staged {
		if err := os.Rename(st.tmpPath, st.finalPath); err != nil {
			return err
		}
		syncDirs[filepath.Dir(st.finalPath)], parts = true, append(parts, st.entry)
	}
	for dir := range syncDirs {
		if err := forward.SyncDir(dir); err != nil {
			return err
		}
	}
	raw, err := json.MarshalIndent(w.summary.buildDoc(w.meta, w.interner, parts), "", "  ")
	if err == nil {
		err = forward.WriteFileAtomic(w.manifestPath, append(raw, '\n'), 0o600, 0o755)
	}
	return err
}

func (w *BucketWriter) Close() error {
	dir := w.spillDir
	w.closed, w.buckets, w.inMemCount, w.spillDir = true, nil, 0, ""
	if dir == "" {
		return nil
	}
	return os.RemoveAll(dir)
}

func (w *BucketWriter) mergeBucket(k bucketKey, bd *bucketData) (stagedPartition, error) {
	readers, err := w.openBucketReaders(k, bd)
	defer closeReaderSlice(readers)
	if err != nil {
		return stagedPartition{}, err
	}
	dir := filepath.Join(w.outDir, "partitions", k.kind.String())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return stagedPartition{}, err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return stagedPartition{}, err
	}
	tmpPath, h := f.Name(), sha256.New()
	var entry partitionEntry
	var rw rowWriter
	if rw, err = newRowWriter(k.kind, io.MultiWriter(f, h)); err == nil {
		entry, err = writeMergedHeap(rw, readers, w.interner)
		err = errors.Join(err, rw.close())
	}
	if err = errors.Join(err, f.Sync(), f.Chmod(0o600), f.Close()); err != nil {
		_ = os.Remove(tmpPath)
		return stagedPartition{}, err
	}
	rel := "partitions/" + k.kind.String() + "/" + k.month + ".parquet"
	entry.Kind, entry.Month, entry.Path, entry.SHA256 = k.kind.String(), k.month, rel, hex.EncodeToString(h.Sum(nil))
	return stagedPartition{tmpPath, filepath.Join(w.outDir, filepath.FromSlash(rel)), entry}, nil
}

func (w *BucketWriter) openBucketReaders(k bucketKey, bd *bucketData) ([]rowReader, error) {
	var readers []rowReader
	if len(bd.mem) > 0 {
		if err := sortAndCheckSlice(bd.mem, w.interner); err != nil {
			return readers, err
		}
		readers = append(readers, &sliceRowReader{facts: bd.mem})
	}
	for _, sp := range bd.spills {
		rr, err := openFileRowReader(k.kind, sp, "", w.interner)
		if err != nil {
			return readers, err
		}
		readers = append(readers, rr)
	}
	if prev, ok := w.existingParts[k]; ok {
		if err := checkNoSymlinkSubdirs(w.existingDir, prev.Path); err != nil {
			return readers, err
		}
		rr, err := openFileRowReader(k.kind, filepath.Join(w.existingDir, filepath.FromSlash(prev.Path)), prev.SHA256, w.interner)
		if err != nil {
			return readers, err
		}
		readers = append(readers, rr)
	}
	return readers, nil
}

func writeMergedHeap(rw rowWriter, readers []rowReader, interner spec.InstrumentInterner) (partitionEntry, error) {
	h := factHeap{interner: interner}
	for _, r := range readers {
		if err := pushNextReader(&h, r); err != nil {
			return partitionEntry{}, err
		}
	}
	var out partitionEntry
	var prev timeline.Fact
	for h.Len() > 0 {
		item := heap.Pop(&h).(heapItem)
		if out.RowCount > 0 && factsDuplicate(prev, item.fact, interner) {
			return partitionEntry{}, ErrDuplicateFact
		}
		if err := rw.writeFact(item.fact, interner); err != nil {
			return partitionEntry{}, err
		}
		if out.RowCount == 0 {
			out.MinAvailUs = item.fact.TS.SourceAvailable
		}
		out.RowCount, out.MaxAvailUs, prev = out.RowCount+1, item.fact.TS.SourceAvailable, item.fact
		if err := pushNextReader(&h, item.reader); err != nil {
			return partitionEntry{}, err
		}
	}
	return out, nil
}

func pushNextReader(h *factHeap, r rowReader) error {
	f, ok, err := r.next()
	if err != nil || !ok {
		return err
	}
	heap.Push(h, heapItem{f, r})
	return nil
}
