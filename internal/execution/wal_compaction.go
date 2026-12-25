package execution

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type CompactionConfig struct {
	MaxRecords    int
	MaxBytes      int64
	MinByteGapUs  int64
	MaxAgeUs      int64
	RetentionDays int
}

func DefaultCompactionConfig() CompactionConfig {
	return CompactionConfig{
		MaxRecords:    defaultCompactRecords,
		MaxBytes:      defaultCompactBytes,
		MinByteGapUs:  defaultCompactMinGap,
		MaxAgeUs:      defaultCompactAgeUs,
		RetentionDays: defaultRetentionDays,
	}
}

func ShouldCompact(wal *FramedLog, nowUs, lastCompactUs int64, cfg CompactionConfig) bool {
	if wal == nil {
		return false
	}
	if cfg.MaxRecords > 0 && wal.RecordCount() >= cfg.MaxRecords {
		return true
	}
	if cfg.MaxBytes > 0 && wal.BytesSize() >= cfg.MaxBytes && nowUs-lastCompactUs >= cfg.MinByteGapUs {
		return true
	}
	if cfg.MaxAgeUs > 0 && lastCompactUs > 0 && nowUs-lastCompactUs >= cfg.MaxAgeUs && wal.LastSeq() > wal.BaseSeq() {
		return true
	}
	return false
}

type CompactSingleRequest struct {
	RealmDir               string
	WAL                    *FramedLog
	State                  *runtime.RuntimeState
	Interner               spec.InstrumentInterner
	Realm                  spec.Realm
	Header                 WALHeader
	LastReconciledLedgerUs map[spec.Realm]int64
	Nonces                 map[spec.VenueID]uint64
	ScheduleCancelDate     string
	ScheduleCancelCount    int
	NowUs                  int64
	RetentionDays          int
}

func CompactSingleRealm(req CompactSingleRequest) (*FramedLog, error) {
	if err := appendCompactionPruneFact(req); err != nil {
		return nil, err
	}
	stSnap, err := req.State.Snapshot()
	if err != nil {
		return nil, err
	}
	snap := buildCompactedSingleSnapshot(req, stSnap)
	if err := writeSnapshotAndAnchor(req.RealmDir, snap); err != nil {
		return nil, err
	}
	newWAL, err := rotateAndArchiveWAL(rotateWALReq{
		RealmDir: req.RealmDir, WAL: req.WAL, Header: req.Header,
		NextBaseSeq: snap.SnapshotWALSeq, RetentionDays: req.RetentionDays, NowUs: req.NowUs,
	})
	if err != nil {
		return nil, err
	}
	return newWAL, nil
}

func appendCompactionPruneFact(req CompactSingleRequest) error {
	watermarks := computePruneWatermarks(req.State, req.LastReconciledLedgerUs)
	raw, err := json.Marshal(runtime.CompactionPrunePayload{LedgerPruneWatermarkUs: watermarks})
	if err != nil {
		return err
	}
	ts := timeline.Timestamps{SourceEvent: req.NowUs, SourceAvailable: req.NowUs, LocalReceived: req.NowUs}
	f := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, ReasonCode: "compaction_prune",
		RealmKey: req.Realm.String(), RawJSON: raw,
	})
	rec, err := EncodeFactWALRecord(f, WALTransition{Kind: WALKindEvent}, req.Interner)
	if err != nil {
		return err
	}
	if _, err := req.WAL.AppendAndSync(rec); err != nil {
		return err
	}
	_, err = runtime.Step(req.State, f)
	return err
}

func computePruneWatermarks(st *runtime.RuntimeState, lastReconciled map[spec.Realm]int64) map[spec.Realm]int64 {
	out := make(map[spec.Realm]int64, len(lastReconciled))
	stSnap, err := st.Snapshot()
	if err == nil {
		for r, prev := range stSnap.LedgerPruneWatermarkUs {
			out[r] = prev
		}
	}
	for r, recUs := range lastReconciled {
		if cand := recUs - pruneWindowUs; cand > out[r] {
			out[r] = cand
		}
	}
	return out
}

func buildCompactedSingleSnapshot(req CompactSingleRequest, stSnap runtime.StateSnapshot) RealmSnapshot {
	pruneStateSnapshotMaps(&stSnap)
	snap := RealmSnapshot{
		SchemaVersion:          snapshotSchemaVersion,
		StrategyID:             req.Header.StrategyID,
		CanonicalSpecSHA256:    req.Header.CanonicalSpecSHA256,
		StrategyCodeSHA256:     req.Header.StrategyCodeSHA256,
		SnapshotWALSeq:         req.WAL.LastSeq(),
		SavedAtUtcUs:           req.NowUs,
		LastReconciledLedgerUs: req.LastReconciledLedgerUs,
		LastNonceByVenue:       req.Nonces,
		ScheduleCancelDate:     req.ScheduleCancelDate,
		ScheduleCancelCount:    req.ScheduleCancelCount,
	}
	applyRuntimeSnapshotToRealm(&snap, stSnap)
	ensureSnapshotNonNilMaps(&snap)
	return snap
}

func pruneStateSnapshotMaps(stSnap *runtime.StateSnapshot) {
	cutoff := stSnap.LastAvailUs - pruneWindowUs
	for cid, wo := range stSnap.RecentlyTerminalOrders {
		if wo.TerminalAtUs < cutoff {
			delete(stSnap.RecentlyTerminalOrders, cid)
			delete(stSnap.AppliedFillIDs, cid)
		}
	}
	for cid, rec := range stSnap.AppliedFillIDs {
		_, inWorking := stSnap.WorkingOrders[cid]
		_, inRecent := stSnap.RecentlyTerminalOrders[cid]
		if (!inWorking && !inRecent) || (!inWorking && rec.TerminalAtUs < cutoff) {
			delete(stSnap.AppliedFillIDs, cid)
		}
	}
	for r, evs := range stSnap.AppliedLedgerEventIDs {
		wm := stSnap.LedgerPruneWatermarkUs[r]
		for evID, ts := range evs {
			if ts < wm {
				delete(evs, evID)
			}
		}
	}
}

func writeSnapshotAndAnchor(realmDir string, snap RealmSnapshot) error {
	if err := SaveSnapshotAtomic(RealmSnapshotPath(realmDir), snap); err != nil {
		return err
	}
	anchorPath := filepath.Join(realmDir, fmt.Sprintf("snapshot.%d.json", snap.SnapshotWALSeq))
	return SaveSnapshotAtomic(anchorPath, snap)
}

type rotateWALReq struct {
	RealmDir      string
	Prefix        string
	WAL           *FramedLog
	Header        WALHeader
	NextBaseSeq   uint64
	RetentionDays int
	NowUs         int64
}

func rotateAndArchiveWAL(req rotateWALReq) (*FramedLog, error) {
	prefix := req.Prefix
	if prefix == "" {
		prefix = "realm"
	}
	walDir := RealmWALDir(req.RealmDir)
	rotPath := filepath.Join(walDir, fmt.Sprintf("%s.%020d.jsonl", prefix, req.WAL.BaseSeq()))
	activePath := req.WAL.Path()
	if err := req.WAL.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(activePath, rotPath); err != nil {
		return nil, err
	}
	if err := forward.SyncDir(walDir); err != nil {
		return nil, err
	}
	hdr := req.Header
	hdr.BaseSeq = req.NextBaseSeq
	newWAL, err := CreateFramedLog(activePath, hdr)
	if err != nil {
		return nil, err
	}
	if req.RetentionDays > 0 {
		if err := archiveOldSegments(req.RealmDir, prefix, req.RetentionDays, req.NowUs); err != nil {
			return newWAL, err
		}
	}
	return newWAL, nil
}

func archiveOldSegments(realmDir, prefix string, retentionDays int, nowUs int64) error {
	segs, err := ListRotatedSegments(RealmWALDir(realmDir), prefix)
	if err != nil || len(segs) <= 1 {
		return err
	}
	cutoffUs := nowUs - int64(retentionDays)*24*3600*1_000_000
	var keptOldest *uint64
	for i := range segs {
		archived, err := tryArchiveSegment(segs[i], i < len(segs)-1, cutoffUs)
		if err != nil {
			return err
		}
		if !archived && keptOldest == nil {
			v := segs[i].BaseSeq
			keptOldest = &v
		}
	}
	pruneUnusedAnchorSnapshots(realmDir, keptOldest)
	return nil
}

func tryArchiveSegment(seg RotatedSegment, notLatest bool, cutoffUs int64) (bool, error) {
	if !notLatest {
		return false, nil
	}
	info, err := os.Stat(seg.Path)
	if err != nil || info.ModTime().UnixMicro() >= cutoffUs {
		return false, nil
	}
	if !seg.Gzip {
		return true, gzipSegmentFile(seg.Path)
	}
	return true, nil
}

func gzipSegmentFile(srcPath string) error {
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	gzPath := srcPath + ".gz"
	tmpPath := gzPath + ".tmp"
	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	gw := gzip.NewWriter(out)
	_, copyErr := io.Copy(gw, in)
	closeErr := errors.Join(gw.Close(), out.Close())
	if copyErr != nil || closeErr != nil {
		_ = forward.RemoveFile(tmpPath)
		return errors.Join(copyErr, closeErr)
	}
	if err := os.Rename(tmpPath, gzPath); err != nil {
		_ = forward.RemoveFile(tmpPath)
		return err
	}
	if err := forward.SyncDir(filepath.Dir(gzPath)); err != nil {
		return err
	}
	return forward.RemoveFile(srcPath)
}

func pruneUnusedAnchorSnapshots(realmDir string, oldestKeptSeq *uint64) {
	if oldestKeptSeq == nil {
		return
	}
	entries, err := os.ReadDir(realmDir)
	if err != nil {
		return
	}
	keepName := fmt.Sprintf("snapshot.%d.json", *oldestKeptSeq)
	for _, e := range entries {
		name := e.Name()
		if len(name) > 9 && name[:9] == "snapshot." && name != "snapshot.json" && name != keepName {
			var seq uint64
			if n, err := fmt.Sscanf(name, "snapshot.%d.json", &seq); n == 1 && err == nil && seq < *oldestKeptSeq {
				_ = forward.RemoveFile(filepath.Join(realmDir, name))
			}
		}
	}
}

func jsonUnmarshalPayload(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}
