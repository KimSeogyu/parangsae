package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestRealmIsolationLockDiskAndIPC(t *testing.T) {
	realm := mustRealm(t, "paper/KRX/acct1")
	root := t.TempDir()
	dir := RealmDir(root, realm)
	if err := EnsureRealmDirs(dir); err != nil {
		t.Fatalf("EnsureRealmDirs: %v", err)
	}
	if err := CheckHedgeGroupRefAbsent(dir); err != nil {
		t.Fatalf("CheckHedgeGroupRefAbsent: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hedge_group.ref"), []byte("hg1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckHedgeGroupRefAbsent(dir); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage when hedge_group.ref exists, got %v", err)
	}
	lock, err := AcquireRealmLock(dir)
	if err != nil {
		t.Fatalf("AcquireRealmLock: %v", err)
	}
	defer func() { _ = lock.Release() }()
	if _, err := AcquireRealmLock(dir); !errors.Is(err, forward.ErrFileLocked) {
		t.Fatalf("expected ErrFileLocked on concurrent acquire, got %v", err)
	}
	if err := CheckDiskFree(dir, 1024); err != nil {
		t.Fatalf("CheckDiskFree small minFree failed: %v", err)
	}
	if err := CheckDiskFree(dir, ^uint64(0)); !errors.Is(err, ErrDiskFull) {
		t.Fatalf("expected ErrDiskFull, got %v", err)
	}
}

func TestRealmIPCAndExitCodes(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "realm.sock")
	srv, err := StartRealmIPC(sock, func(req IPCFlattenRequest) IPCFlattenResponse {
		return IPCFlattenResponse{OK: true, FlattenedOrders: 2, RemainingPositions: map[string]int{"paper:KRX:acct1": 0}}
	})
	if err != nil {
		t.Fatalf("StartRealmIPC: %v", err)
	}
	defer func() { _ = srv.Close() }()
	resp, err := CallRealmIPC(context.Background(), sock, IPCFlattenRequest{Cmd: "EMERGENCY_FLATTEN", ReduceOnly: true})
	if err != nil || !resp.OK || resp.FlattenedOrders != 2 {
		t.Fatalf("CallRealmIPC failed: resp=%+v err=%v", resp, err)
	}
	badResp, err := CallRealmIPC(context.Background(), sock, IPCFlattenRequest{Cmd: "EMERGENCY_FLATTEN", ReduceOnly: false})
	if err != nil || badResp.Error == "" {
		t.Fatalf("expected non-reduce-only error, got resp=%+v err=%v", badResp, err)
	}
	if ExitCode(nil) != 0 || ExitCode(UsageError("x")) != 2 || ExitCode(errors.New("io")) != 1 {
		t.Fatalf("ExitCode mismatch")
	}
	sink := DefaultAlertSink("s1", spec.EnvPaper)
	_ = sink.NotifyAlert(context.Background(), AlertEvent{Code: "test", Message: "ok"})
}

func TestWALTruncationCorruptionAndC2Recovery(t *testing.T) {
	realm := mustRealm(t, "paper/BINANCE/main")
	dir := RealmDir(t.TempDir(), realm)
	_ = EnsureRealmDirs(dir)
	hdr := WALHeader{Env: spec.EnvPaper, Venue: spec.VenueIDBinance, Account: "main", StrategyID: "s1"}
	walPath := RealmActiveWALPath(dir)
	wal, err := CreateFramedLog(walPath, hdr)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		if _, err := wal.AppendAndSync(WALRecord{
			Kind: WALKindEvent, TsUtcUs: int64(i * 1000), PayloadJSON: json.RawMessage(fmt.Sprintf(`{"n":%d}`, i)),
		}); err != nil {
			t.Fatal(err)
		}
	}
	_ = wal.Close()
	if f, err := os.OpenFile(walPath, os.O_WRONLY|os.O_APPEND, 0o600); err != nil {
		t.Fatal(err)
	} else {
		_, _ = f.WriteString(`{"wal_seq":4,"incomplete`)
		_ = f.Close()
	}
	reopened, recs, err := OpenFramedLog(walPath)
	if err != nil || len(recs) != 3 {
		t.Fatalf("expected torn tail repaired to 3 records, got len=%d err=%v", len(recs), err)
	}
	_ = reopened.Close()

	corruptPath := filepath.Join(t.TempDir(), "corrupt.wal.jsonl")
	cw, _ := CreateFramedLog(corruptPath, hdr)
	_, _ = cw.AppendAndSync(WALRecord{Kind: WALKindEvent, PayloadJSON: json.RawMessage(`{"a":1}`)})
	_ = cw.Close()
	_ = os.WriteFile(corruptPath, []byte(func() string {
		b, _ := os.ReadFile(corruptPath)
		return string(b) + "{\"wal_seq\":2,\"crc32c\":123}\n" + "{\"wal_seq\":3,\"crc32c\":456}\n"
	}()), 0o600)
	if _, _, err := OpenFramedLog(corruptPath); !errors.Is(err, ErrCorruptWAL) {
		t.Fatalf("expected ErrCorruptWAL on mid-file corruption, got %v", err)
	}

	snap := RealmSnapshot{StrategyID: "s1", SnapshotWALSeq: 3}
	_ = SaveSnapshotAtomic(RealmSnapshotPath(dir), snap)
	_ = os.Rename(walPath, filepath.Join(RealmWALDir(dir), "realm.00000000000000000000.jsonl"))
	recovWAL, recovRecs, err := loadOrInitRealmWAL(dir, snap, hdr)
	if err != nil || recovWAL.BaseSeq() != 3 || len(recovRecs) != 0 {
		t.Fatalf("C2a->C2b recovery failed: base=%d recs=%d err=%v", recovWAL.BaseSeq(), len(recovRecs), err)
	}
	_ = recovWAL.Close()
}

func TestCompactionRetentionGzipAndOpenForensicParity(t *testing.T) {
	reg := loadTestRegistry(t)
	realm := mustRealm(t, "paper/KRX/acct1")
	dir := RealmDir(t.TempDir(), realm)
	_ = EnsureRealmDirs(dir)
	id := mustInst(t, "KRX:equity:005930")
	interner := spec.NewMutableInternerFrom(nil)
	key := interner.Intern(id, spec.BoardKOSPI)
	st, err := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: realm, DefaultSleeveID: "DEFAULT", ReportingCurrency: spec.AssetKRW,
	}, &intentScriptStrategy{specJSON: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	hdr := WALHeader{Env: spec.EnvPaper, Venue: spec.VenueIDKRX, Account: "acct1", StrategyID: "s1"}
	wal, _ := CreateFramedLog(RealmActiveWALPath(dir), hdr)
	baseUs := int64(1_770_000_000_000_000)
	for i := 1; i <= 5; i++ {
		ts := timeline.Timestamps{SourceEvent: baseUs + int64(i)*1_000_000, SourceAvailable: baseUs + int64(i)*1_000_000, LocalReceived: baseUs + int64(i)*1_000_000}
		f := timeline.NewBarFact(ts, key, timeline.BarPayload{
			Open: mustInt128(t, "70000"), High: mustInt128(t, "71000"), Low: mustInt128(t, "69500"),
			Close: mustInt128(t, "70500"), Volume: mustInt128(t, "100"),
		})
		rec, _ := EncodeFactWALRecord(f, WALTransition{Kind: WALKindFACT}, interner)
		_, _ = wal.AppendAndSync(rec)
		_, _ = runtime.Step(st, f)
	}
	snap := RealmSnapshot{StrategyID: "s1", SnapshotWALSeq: 0, InternedInstruments: interner.Entries()}
	_ = SaveSnapshotAtomic(RealmSnapshotPath(dir), snap)
	_ = wal.Close()

	src, err := OpenForensic(dir, "", nil)
	if err != nil {
		t.Fatalf("OpenForensic: %v", err)
	}
	res, err := runtime.Run(context.Background(), runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: spec.NewMutableInternerFrom(nil),
		DefaultRealm: realm, DefaultSleeveID: "DEFAULT", ReportingCurrency: spec.AssetKRW,
	}, src, &intentScriptStrategy{specJSON: "{}"})
	if err != nil {
		t.Fatalf("runtime.Run forensic: %v", err)
	}
	liveSnap, _ := st.Snapshot()
	if res.RollingHash != liveSnap.RollingHash {
		t.Fatalf("0-ULP forensic hash mismatch: replay=%x live=%x", res.RollingHash, liveSnap.RollingHash)
	}

	wal3, _, _ := OpenFramedLog(RealmActiveWALPath(dir))
	if !ShouldCompact(wal3, baseUs+40*24*3600*1_000_000, baseUs, CompactionConfig{MaxRecords: 5}) {
		t.Fatalf("expected ShouldCompact=true")
	}
	_ = wal3.Close()
	oldSeg := filepath.Join(RealmWALDir(dir), "realm.00000000000000000000.jsonl")
	oldHdr := hdr
	oldHdr.BaseSeq = 0
	ow, _ := CreateFramedLog(oldSeg, oldHdr)
	_ = ow.Close()
	oldTime := time.UnixMicro(baseUs).Add(-35 * 24 * time.Hour)
	_ = os.Chtimes(oldSeg, oldTime, oldTime)
	anchor0 := filepath.Join(dir, "snapshot.0.json")
	_ = SaveSnapshotAtomic(anchor0, RealmSnapshot{SnapshotWALSeq: 0})

	rot5 := filepath.Join(RealmWALDir(dir), "realm.00000000000000000005.jsonl")
	_ = os.Rename(RealmActiveWALPath(dir), rot5)
	hdr5 := hdr
	hdr5.BaseSeq = 5
	wal5, _ := CreateFramedLog(RealmActiveWALPath(dir), hdr5)

	compacted, err := CompactSingleRealm(CompactSingleRequest{
		RealmDir: dir, WAL: wal5, State: st, Interner: interner,
		Realm: realm, Header: hdr5, LastReconciledLedgerUs: map[spec.Realm]int64{realm: baseUs},
		Nonces: map[spec.VenueID]uint64{spec.VenueIDKRX: 7}, NowUs: baseUs + 6_000_000, RetentionDays: 30,
	})
	if err != nil {
		t.Fatalf("CompactSingleRealm: %v", err)
	}
	_ = compacted.Close()
	if _, err := os.Stat(oldSeg + ".gz"); err != nil {
		t.Fatalf("expected 30d old segment gzipped: %v", err)
	}
}

func TestWALReplayAndCompactionPerformance(t *testing.T) {
	reg := loadTestRegistry(t)
	realm := mustRealm(t, "paper/BINANCE/perf")
	dir := RealmDir(t.TempDir(), realm)
	_ = EnsureRealmDirs(dir)
	id := mustInst(t, "BINANCE:spot:BTCUSDT")
	interner := spec.NewMutableInternerFrom(nil)
	key := interner.Intern(id, spec.BoardSPOT)
	st, err := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: realm, DefaultSleeveID: "DEFAULT", ReportingCurrency: spec.AssetUSDT,
	}, &intentScriptStrategy{specJSON: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	hdr := WALHeader{Env: spec.EnvPaper, Venue: spec.VenueIDBinance, Account: "perf", StrategyID: "perf"}
	wal, _ := CreateFramedLog(RealmActiveWALPath(dir), hdr)
	baseUs := int64(1_770_000_000_000_000)
	barFact := timeline.NewBarFact(timeline.Timestamps{SourceEvent: baseUs, SourceAvailable: baseUs, LocalReceived: baseUs}, key, timeline.BarPayload{
		Open: mustInt128(t, "50000"), High: mustInt128(t, "50100"), Low: mustInt128(t, "49900"),
		Close: mustInt128(t, "50050"), Volume: fixed.ScaleInt128,
	})
	for i := 1; i <= 10_000; i++ {
		f := barFact
		ts := baseUs + int64(i)*1_000
		f.TS = timeline.Timestamps{SourceEvent: ts, SourceAvailable: ts, LocalReceived: ts}
		rec, _ := EncodeFactWALRecord(f, WALTransition{Kind: WALKindFACT}, interner)
		if _, err := wal.Append(rec); err != nil {
			t.Fatal(err)
		}
	}
	_ = wal.FlushAndSync()
	tCompact := time.Now()
	newWAL, err := CompactSingleRealm(CompactSingleRequest{
		RealmDir: dir, WAL: wal, State: st, Interner: interner,
		Realm: realm, Header: hdr, LastReconciledLedgerUs: map[spec.Realm]int64{},
		Nonces: map[spec.VenueID]uint64{}, NowUs: baseUs + 20_000_000, RetentionDays: 30,
	})
	compactElapsed := time.Since(tCompact)
	if err != nil {
		t.Fatalf("CompactSingleRealm: %v", err)
	}
	_ = newWAL.Close()
	compactSLA := 200 * time.Millisecond
	replaySLA := time.Second
	if isExecutionRaceBuild() {
		compactSLA = time.Second
		replaySLA = 5 * time.Second
	}
	if compactElapsed > compactSLA {
		t.Fatalf("compaction pause %v exceeded %v SLA", compactElapsed, compactSLA)
	}

	recs, err := readWALRecordsAfter(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	tReplay := time.Now()
	repSt, _ := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: realm, DefaultSleeveID: "DEFAULT", ReportingCurrency: spec.AssetUSDT,
	}, &intentScriptStrategy{specJSON: "{}"})
	if err := replaySingleRealmStep1(repSt, interner, recs); err != nil {
		t.Fatal(err)
	}
	replayElapsed := time.Since(tReplay)
	if len(recs) != 10_001 {
		t.Fatalf("expected 10001 replayed records (10000 + compaction_prune), got %d", len(recs))
	}
	if replayElapsed > replaySLA {
		t.Fatalf("10000 WAL replay took %v (> %v SLA)", replayElapsed, replaySLA)
	}
}

func isExecutionRaceBuild() bool {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return false
	}
	for _, s := range bi.Settings {
		if s.Key == "-race" && s.Value == "true" {
			return true
		}
	}
	return false
}
