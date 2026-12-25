package execution

import (
	"errors"
	"fmt"
	"os"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type forensicFactSource struct {
	facts  []timeline.Fact
	idx    int
	err    error
	closed bool
}

func (s *forensicFactSource) Next() (timeline.Fact, bool) {
	if s.closed || s.err != nil || s.idx >= len(s.facts) {
		return timeline.Fact{}, false
	}
	f := s.facts[s.idx]
	s.idx++
	return f, true
}

func (s *forensicFactSource) Err() error   { return s.err }
func (s *forensicFactSource) Close() error { s.closed = true; return nil }

func OpenForensic(dir, baseSnapshotPath string, interner spec.MutableInterner) (runtime.FactSource, error) {
	if dir == "" {
		return nil, UsageError("forensic directory required")
	}
	if baseSnapshotPath == "" {
		baseSnapshotPath = RealmSnapshotPath(dir)
	}
	snap, err := LoadAndVerifySnapshot(baseSnapshotPath)
	if err != nil {
		return nil, err
	}
	if interner == nil {
		interner = spec.NewMutableInternerFrom(nil)
	}
	RestoreInternerFromEntries(interner, snap.InternedInstruments)
	recs, err := readWALRecordsAfter(dir, snap.SnapshotWALSeq)
	if err != nil {
		return nil, err
	}
	facts := make([]timeline.Fact, 0, len(recs))
	for _, rec := range recs {
		f, isFact, err := DecodeWALRecordToFact(rec, interner)
		if err != nil {
			return nil, err
		}
		if isFact {
			facts = append(facts, f)
		}
	}
	return &forensicFactSource{facts: facts}, nil
}

func RestoreInternerFromEntries(interner spec.MutableInterner, entries []spec.InternedInstrument) {
	if interner == nil {
		return
	}
	for _, e := range entries {
		interner.Intern(e.ID, e.Board)
	}
}

func readWALRecordsAfter(dir string, afterSeq uint64) ([]WALRecord, error) {
	return readWALRecordsAfterWithPrefix(dir, "realm", RealmActiveWALPath(dir), afterSeq)
}

func readWALRecordsAfterWithPrefix(dir, prefix, activePath string, afterSeq uint64) ([]WALRecord, error) {
	paths, err := collectOrderedWALPathsWithPrefix(dir, prefix, activePath)
	if err != nil {
		return nil, err
	}
	var out []WALRecord
	var prevTip uint64
	for i, path := range paths {
		hdr, recs, err := ReadFramedLogReadOnly(path)
		if err != nil {
			return nil, err
		}
		if err := checkWALSegmentContinuity(i, hdr.BaseSeq, afterSeq, prevTip); err != nil {
			return nil, err
		}
		tip := hdr.BaseSeq
		if len(recs) > 0 {
			tip = recs[len(recs)-1].WALSeq
		}
		prevTip = tip
		out = appendRecordsAfter(out, recs, afterSeq)
	}
	if prevTip < afterSeq {
		return nil, fmt.Errorf("%w: WAL tip %d < snapshot_wal_seq %d", ErrCorruptWAL, prevTip, afterSeq)
	}
	return out, nil
}

func collectOrderedWALPathsWithPrefix(dir, prefix, activePath string) ([]string, error) {
	walDir := RealmWALDir(dir)
	segs, err := ListRotatedSegments(walDir, prefix)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(segs)+1)
	for _, seg := range segs {
		paths = append(paths, seg.Path)
	}
	if _, statErr := os.Stat(activePath); statErr == nil {
		paths = append(paths, activePath)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, statErr
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("%w: no WAL files in %s", ErrCorruptWAL, walDir)
	}
	return paths, nil
}

func checkWALSegmentContinuity(idx int, baseSeq, afterSeq, prevTip uint64) error {
	if idx == 0 {
		if baseSeq > afterSeq {
			return fmt.Errorf("%w: WAL missing segment: base_seq %d > snapshot_wal_seq %d", ErrCorruptWAL, baseSeq, afterSeq)
		}
		return nil
	}
	if baseSeq != prevTip {
		return fmt.Errorf("%w: WAL segment gap: base_seq %d != prev tip %d", ErrCorruptWAL, baseSeq, prevTip)
	}
	return nil
}
