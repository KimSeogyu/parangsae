package forward

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestAppendIdempotentManifestWriteParity(t *testing.T) {
	dir := t.TempDir()
	lp := filepath.Join(dir, "forward_ledger.jsonl")
	sp := filepath.Join(dir, "latest_allocation_2026_12_20.json")

	if _, err := AppendIdempotent(lp, LedgerEntry{Date: "   ", Strategy: "s1"}); !errors.Is(err, ErrInvalidEntry) {
		t.Fatalf("expected ErrInvalidEntry on blank date, got %v", err)
	}
	if _, err := AppendIdempotent(lp, LedgerEntry{Date: "2026-12-20", Strategy: ""}); !errors.Is(err, ErrInvalidEntry) {
		t.Fatalf("expected ErrInvalidEntry on blank strategy, got %v", err)
	}
	if _, err := AppendIdempotent(lp, LedgerEntry{
		Date:     "2026-12-20",
		Strategy: "s1",
		Payload:  json.RawMessage(`{"broken":`),
	}); !errors.Is(err, ErrInvalidEntry) {
		t.Fatalf("expected ErrInvalidEntry on invalid JSON payload, got %v", err)
	}
	if _, err := os.Stat(lp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rejected entries must not create ledger file, stat err=%v", err)
	}

	base := LedgerEntry{
		Date:         "2026-12-20",
		Strategy:     "tender_v1",
		PreregSHA256: "prereg_sha_1",
		EquityTicks:  100_000_000,
		CashTicks:    25_000_000,
		Payload:      json.RawMessage(`{"z":2,"a":10000000000000001,"nested":{"y":true,"x":"ok"}}`),
	}
	appended, err := AppendIdempotent(lp, base)
	if err != nil || !appended {
		t.Fatalf("insert failed: appended=%v err=%v", appended, err)
	}
	if err := WriteSnapshotIfAppended(sp, []byte(`{"day":1}`), appended); err != nil {
		t.Fatal(err)
	}
	storedBytes, err := os.ReadFile(lp)
	if err != nil {
		t.Fatal(err)
	}

	sameEntry := base
	sameEntry.Payload = json.RawMessage(`{ "nested": { "x": "ok", "y": true }, "a": 10000000000000001, "z": 2 }`)
	appendedSame, err := AppendIdempotent(lp, sameEntry)
	if err != nil || appendedSame {
		t.Fatalf("same entry must return (false, nil): appended=%v err=%v", appendedSame, err)
	}
	afterSame, err := os.ReadFile(lp)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(storedBytes, afterSame) {
		t.Fatalf("same entry modified stored file")
	}

	clashes := []LedgerEntry{
		{
			Date:         base.Date,
			Strategy:     base.Strategy,
			PreregSHA256: base.PreregSHA256,
			EquityTicks:  999,
			CashTicks:    base.CashTicks,
			Payload:      base.Payload,
		},
		{
			Date:         base.Date,
			Strategy:     base.Strategy,
			PreregSHA256: base.PreregSHA256,
			EquityTicks:  base.EquityTicks,
			CashTicks:    999,
			Payload:      base.Payload,
		},
		{
			Date:         base.Date,
			Strategy:     base.Strategy,
			PreregSHA256: "different_prereg",
			EquityTicks:  base.EquityTicks,
			CashTicks:    base.CashTicks,
			Payload:      base.Payload,
		},
		{
			Date:         base.Date,
			Strategy:     base.Strategy,
			PreregSHA256: base.PreregSHA256,
			EquityTicks:  base.EquityTicks,
			CashTicks:    base.CashTicks,
			Payload:      json.RawMessage(`{"z":2,"a":10000000000000002,"nested":{"y":true,"x":"ok"}}`),
		},
		{
			Date:         base.Date,
			Strategy:     base.Strategy,
			PreregSHA256: base.PreregSHA256,
			EquityTicks:  base.EquityTicks,
			CashTicks:    base.CashTicks,
		},
	}
	for idx, clash := range clashes {
		appendedClash, err := AppendIdempotent(lp, clash)
		if appendedClash || !errors.Is(err, ErrDuplicateDate) {
			t.Fatalf("clash %d expected (false, ErrDuplicateDate), got appended=%v err=%v", idx, appendedClash, err)
		}
		if err := WriteSnapshotIfAppended(sp, []byte(`{"day":999}`), appendedClash); err != nil {
			t.Fatal(err)
		}
		afterClash, err := os.ReadFile(lp)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(storedBytes, afterClash) {
			t.Fatalf("clash %d mutated stored ledger file", idx)
		}
	}

	gotSnap, err := os.ReadFile(sp)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotSnap) != `{"day":1}` {
		t.Fatalf("snapshot overwritten on clash: %s", string(gotSnap))
	}

	appendedSameAfterClash, err := AppendIdempotent(lp, sameEntry)
	if err != nil || appendedSameAfterClash {
		t.Fatalf("same after clash must remain idempotent: appended=%v err=%v", appendedSameAfterClash, err)
	}

	appendedNext, err := AppendIdempotent(lp, LedgerEntry{
		Date:         "2026-12-21",
		Strategy:     "tender_v1",
		PreregSHA256: "prereg_sha_1",
		EquityTicks:  105_000_000,
		CashTicks:    30_000_000,
	})
	if err != nil || !appendedNext {
		t.Fatalf("distinct date insert failed: appended=%v err=%v", appendedNext, err)
	}
	rows, err := ReadLedger(lp)
	if err != nil || len(rows) != 2 {
		t.Fatalf("expected 2 ledger rows, got len=%d err=%v", len(rows), err)
	}
}

func TestAppendIdempotentConcurrentSameWinner(t *testing.T) {
	lp := filepath.Join(t.TempDir(), "concurrent_ledger.jsonl")
	entry := LedgerEntry{
		Date:         "2026-12-20",
		Strategy:     "rights_v1",
		PreregSHA256: "sha_r1",
		EquityTicks:  500,
		CashTicks:    200,
		Payload:      json.RawMessage(`{"k":1}`),
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	var inserted atomic.Int32
	var noops atomic.Int32
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ok, err := AppendIdempotent(lp, entry)
			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}
			if ok {
				inserted.Add(1)
			} else {
				noops.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if inserted.Load() != 1 || noops.Load() != 31 {
		t.Fatalf("expected 1 insert and 31 no-ops, got inserted=%d noops=%d", inserted.Load(), noops.Load())
	}
	rows, err := ReadLedger(lp)
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected 1 persisted row, got len=%d err=%v", len(rows), err)
	}
}

func TestWriteFileAtomicNoConcurrentRace(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "shared_cache.json")
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			payload := []byte(fmt.Sprintf(`{"worker":%d}`, id))
			if err := WriteFileAtomic(target, payload, 0o600); err != nil {
				t.Errorf("atomic write %d: %v", id, err)
			}
		}(i)
	}
	wg.Wait()
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("target missing after concurrent atomic writes: %v", err)
	}
	if !json.Valid(raw) {
		t.Fatalf("corrupt final JSON after concurrent atomic writes: %s", string(raw))
	}
}

func TestTrialLogMonotonicAndHoldoutSeal(t *testing.T) {
	tp := filepath.Join(t.TempDir(), "trials.jsonl")

	if _, err := RecordTrial(tp, TrialRecord{HypothesisID: "  "}); !errors.Is(err, ErrEmptyHypothesis) {
		t.Fatalf("expected ErrEmptyHypothesis, got %v", err)
	}
	if _, err := RecordTrial(tp, TrialRecord{
		HypothesisID:    "H1",
		HoldoutUnlocked: true,
		PreregSHA256:    "   ",
	}); !errors.Is(err, ErrInvalidEntry) {
		t.Fatalf("expected ErrInvalidEntry on unlocked holdout without prereg, got %v", err)
	}

	m1, err := RecordTrial(tp, TrialRecord{HypothesisID: "H1", PreregSHA256: "sha1", Status: "DEV"})
	if err != nil || m1 != 1 {
		t.Fatalf("got m1=%d err=%v", m1, err)
	}
	m2, err := RecordTrial(tp, TrialRecord{
		HypothesisID:    "H1",
		PreregSHA256:    "sha1",
		HoldoutSHA256:   "holdout_sha_1",
		HoldoutUnlocked: true,
		Status:          "HOLDOUT_RUNNING",
	})
	if err != nil || m2 != 2 {
		t.Fatalf("first holdout unlock failed: m2=%d err=%v", m2, err)
	}
	snapAfterHoldout, err := os.ReadFile(tp)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := RecordTrial(tp, TrialRecord{
		HypothesisID:    "H1",
		PreregSHA256:    "sha_different",
		HoldoutUnlocked: true,
		Status:          "HOLDOUT_RUNNING",
	}); !errors.Is(err, ErrHoldoutAlreadyUsed) {
		t.Fatalf("expected ErrHoldoutAlreadyUsed for reused hypothesis, got %v", err)
	}
	if _, err := RecordTrial(tp, TrialRecord{
		HypothesisID:    "H_different",
		PreregSHA256:    "sha1",
		HoldoutUnlocked: true,
		Status:          "HOLDOUT_RUNNING",
	}); !errors.Is(err, ErrHoldoutAlreadyUsed) {
		t.Fatalf("expected ErrHoldoutAlreadyUsed for reused prereg, got %v", err)
	}
	afterRejects, err := os.ReadFile(tp)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(snapAfterHoldout, afterRejects) {
		t.Fatalf("rejected holdout trial mutated trials.jsonl")
	}

	m3, err := RecordTrial(tp, TrialRecord{
		HypothesisID: "H_legacy",
		PreregSHA256: "sha_legacy",
		Status:       "HOLDOUT_LEGACY",
	})
	if err != nil || m3 != 3 {
		t.Fatalf("got m3=%d err=%v", m3, err)
	}
	if _, err := RecordTrial(tp, TrialRecord{
		HypothesisID:    "H_legacy",
		PreregSHA256:    "sha_legacy_2",
		HoldoutUnlocked: true,
		Status:          "HOLDOUT_RUNNING",
	}); !errors.Is(err, ErrHoldoutAlreadyUsed) {
		t.Fatalf("expected legacy HOLDOUT status to seal hypothesis, got %v", err)
	}
}

func TestRecordTrialConcurrentGoroutines(t *testing.T) {
	dir := t.TempDir()
	holdoutPath := filepath.Join(dir, "holdout_trials.jsonl")
	startHoldout := make(chan struct{})
	var wg sync.WaitGroup
	var winners atomic.Int32
	var used atomic.Int32

	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-startHoldout
			seq, err := RecordTrial(holdoutPath, TrialRecord{
				HypothesisID:    "H_CONC",
				PreregSHA256:    "prereg_conc",
				HoldoutSHA256:   "holdout_conc",
				HoldoutUnlocked: true,
				Status:          fmt.Sprintf("HOLDOUT_%d", id),
			})
			if err == nil {
				if seq != 1 {
					t.Errorf("winner expected seq=1, got %d", seq)
				}
				winners.Add(1)
				return
			}
			if errors.Is(err, ErrHoldoutAlreadyUsed) {
				used.Add(1)
				return
			}
			t.Errorf("unexpected error in worker %d: %v", id, err)
		}(i)
	}
	close(startHoldout)
	wg.Wait()
	if winners.Load() != 1 || used.Load() != 31 {
		t.Fatalf("expected 1 holdout winner and 31 rejects, got winners=%d used=%d", winners.Load(), used.Load())
	}

	devPath := filepath.Join(dir, "dev_trials.jsonl")
	startDev := make(chan struct{})
	seqs := make([]int, 32)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-startDev
			seq, err := RecordTrial(devPath, TrialRecord{
				HypothesisID: fmt.Sprintf("H_DEV_%d", id),
				PreregSHA256: fmt.Sprintf("prereg_%d", id),
				Status:       "DEV",
			})
			if err != nil {
				t.Errorf("dev worker %d failed: %v", id, err)
				return
			}
			seqs[id] = seq
		}(i)
	}
	close(startDev)
	wg.Wait()

	seen := make(map[int]bool, 32)
	for _, s := range seqs {
		if s < 1 || s > 32 || seen[s] {
			t.Fatalf("invalid or duplicate TrialSeq %d in %v", s, seqs)
		}
		seen[s] = true
	}
	persisted, err := ReadTrials(devPath)
	if err != nil || len(persisted) != 32 {
		t.Fatalf("expected 32 persisted trials, got len=%d err=%v", len(persisted), err)
	}
	for i, r := range persisted {
		if r.TrialSeq != i+1 {
			t.Fatalf("non-monotonic persisted TrialSeq at %d: got %d", i, r.TrialSeq)
		}
	}
}

func TestMultiProcessRecordTrialHelper(t *testing.T) {
	if os.Getenv("PARANGSAE_FORWARD_MP_HELPER") != "1" {
		return
	}
	tp := os.Getenv("PARANGSAE_FORWARD_MP_PATH")
	mode := os.Getenv("PARANGSAE_FORWARD_MP_MODE")
	worker := os.Getenv("PARANGSAE_FORWARD_MP_WORKER")

	switch mode {
	case "holdout":
		seq, err := RecordTrial(tp, TrialRecord{
			HypothesisID:    "H_MP",
			PreregSHA256:    "prereg_mp",
			HoldoutSHA256:   "holdout_mp",
			HoldoutUnlocked: true,
			Status:          "HOLDOUT_" + worker,
		})
		if err == nil {
			fmt.Printf("RESULT:WIN:%d\n", seq)
			return
		}
		if errors.Is(err, ErrHoldoutAlreadyUsed) {
			fmt.Println("RESULT:USED")
			return
		}
		t.Fatalf("unexpected holdout error: %v", err)
	case "dev":
		seq, err := RecordTrial(tp, TrialRecord{
			HypothesisID: "H_MP_DEV_" + worker,
			PreregSHA256: "prereg_mp_" + worker,
			Status:       "DEV",
		})
		if err != nil {
			t.Fatalf("unexpected dev error: %v", err)
		}
		fmt.Printf("RESULT:SEQ:%d\n", seq)
	default:
		t.Fatalf("unknown mode: %s", mode)
	}
}

func TestRecordTrialConcurrentMultiProcess(t *testing.T) {
	const procs = 12
	dir := t.TempDir()

	holdoutPath := filepath.Join(dir, "mp_holdout.jsonl")
	type procOut struct {
		out string
		err error
	}
	holdoutRes := make([]procOut, procs)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < procs; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestMultiProcessRecordTrialHelper$")
			cmd.Env = append(os.Environ(),
				"PARANGSAE_FORWARD_MP_HELPER=1",
				"PARANGSAE_FORWARD_MP_PATH="+holdoutPath,
				"PARANGSAE_FORWARD_MP_MODE=holdout",
				fmt.Sprintf("PARANGSAE_FORWARD_MP_WORKER=%d", id),
			)
			<-start
			b, err := cmd.CombinedOutput()
			holdoutRes[id] = procOut{out: string(b), err: err}
		}(i)
	}
	close(start)
	wg.Wait()

	wins := 0
	used := 0
	for i, r := range holdoutRes {
		if r.err != nil {
			t.Fatalf("holdout child %d failed: %v\n%s", i, r.err, r.out)
		}
		if strings.Contains(r.out, "RESULT:WIN:1") {
			wins++
		} else if strings.Contains(r.out, "RESULT:USED") {
			used++
		} else {
			t.Fatalf("unexpected child %d output: %s", i, r.out)
		}
	}
	if wins != 1 || used != procs-1 {
		t.Fatalf("multi-process holdout expected 1 win and %d used, got wins=%d used=%d", procs-1, wins, used)
	}
	hRows, err := ReadTrials(holdoutPath)
	if err != nil || len(hRows) != 1 || hRows[0].TrialSeq != 1 || !hRows[0].HoldoutUnlocked {
		t.Fatalf("unexpected persisted multi-process holdout rows: %+v err=%v", hRows, err)
	}

	devPath := filepath.Join(dir, "mp_dev.jsonl")
	devRes := make([]procOut, procs)
	startDev := make(chan struct{})
	for i := 0; i < procs; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestMultiProcessRecordTrialHelper$")
			cmd.Env = append(os.Environ(),
				"PARANGSAE_FORWARD_MP_HELPER=1",
				"PARANGSAE_FORWARD_MP_PATH="+devPath,
				"PARANGSAE_FORWARD_MP_MODE=dev",
				fmt.Sprintf("PARANGSAE_FORWARD_MP_WORKER=%d", id),
			)
			<-startDev
			b, err := cmd.CombinedOutput()
			devRes[id] = procOut{out: string(b), err: err}
		}(i)
	}
	close(startDev)
	wg.Wait()

	seenSeq := make(map[int]bool, procs)
	for i, r := range devRes {
		if r.err != nil {
			t.Fatalf("dev child %d failed: %v\n%s", i, r.err, r.out)
		}
		var found int
		for _, line := range strings.Split(r.out, "\n") {
			if strings.HasPrefix(line, "RESULT:SEQ:") {
				n, err := strconv.Atoi(strings.TrimPrefix(line, "RESULT:SEQ:"))
				if err != nil {
					t.Fatalf("parse seq from %q: %v", line, err)
				}
				found = n
			}
		}
		if found < 1 || found > procs || seenSeq[found] {
			t.Fatalf("duplicate or out-of-range multi-process TrialSeq %d (out=%s)", found, r.out)
		}
		seenSeq[found] = true
	}
	dRows, err := ReadTrials(devPath)
	if err != nil || len(dRows) != procs {
		t.Fatalf("expected %d multi-process dev rows, got len=%d err=%v", procs, len(dRows), err)
	}
	for i, r := range dRows {
		if r.TrialSeq != i+1 {
			t.Fatalf("persisted TrialSeq mismatch at %d: %d", i, r.TrialSeq)
		}
	}
}

func TestLargeJSONLLinesAndTornTailCorruption(t *testing.T) {
	dir := t.TempDir()
	blob := strings.Repeat("A", 256*1024)

	lp := filepath.Join(dir, "large_ledger.jsonl")
	bigPayload := json.RawMessage(fmt.Sprintf(`{"blob":%q}`, blob))
	appended, err := AppendIdempotent(lp, LedgerEntry{
		Date:         "2026-12-20",
		Strategy:     "large_v1",
		PreregSHA256: "sha_large",
		EquityTicks:  42,
		Payload:      bigPayload,
	})
	if err != nil || !appended {
		t.Fatalf("large ledger append failed: appended=%v err=%v", appended, err)
	}
	lRows, err := ReadLedger(lp)
	if err != nil || len(lRows) != 1 || !canonicalJSONEqual(lRows[0].Payload, bigPayload) {
		t.Fatalf("large ledger read mismatch: len=%d err=%v", len(lRows), err)
	}

	tp := filepath.Join(dir, "large_trials.jsonl")
	seq, err := RecordTrial(tp, TrialRecord{
		HypothesisID: "H_LARGE",
		PreregSHA256: "sha_large",
		DataSHA256:   blob,
		Status:       "DEV",
	})
	if err != nil || seq != 1 {
		t.Fatalf("large trial record failed: seq=%d err=%v", seq, err)
	}
	tRows, err := ReadTrials(tp)
	if err != nil || len(tRows) != 1 || tRows[0].DataSHA256 != blob {
		t.Fatalf("large trial read mismatch: len=%d err=%v", len(tRows), err)
	}

	tornLedger := filepath.Join(dir, "torn_ledger.jsonl")
	if err := os.WriteFile(tornLedger, []byte(`{"date":"2026-12-20","strategy":"s1","prereg_sha256":"p","equity_ticks":1,"cash_ticks":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadLedger(tornLedger); !errors.Is(err, ErrCorruptLedger) {
		t.Fatalf("ReadLedger expected ErrCorruptLedger on torn non-newline tail, got %v", err)
	}
	if _, err := AppendIdempotent(tornLedger, LedgerEntry{Date: "2026-12-21", Strategy: "s1"}); !errors.Is(err, ErrCorruptLedger) {
		t.Fatalf("AppendIdempotent expected ErrCorruptLedger on torn non-newline tail, got %v", err)
	}

	tornTrials := filepath.Join(dir, "torn_trials.jsonl")
	if err := os.WriteFile(tornTrials, []byte(`{"trial_seq":1,"hypothesis_id":"H1","prereg_sha256":"p","status":"DEV"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTrials(tornTrials); !errors.Is(err, ErrCorruptLedger) {
		t.Fatalf("ReadTrials expected ErrCorruptLedger on torn non-newline tail, got %v", err)
	}
	if _, err := RecordTrial(tornTrials, TrialRecord{HypothesisID: "H2", PreregSHA256: "p2"}); !errors.Is(err, ErrCorruptLedger) {
		t.Fatalf("RecordTrial expected ErrCorruptLedger on torn non-newline tail, got %v", err)
	}
}

func TestComputeFreezeManifestRepoRelativeAndPathGuards(t *testing.T) {
	outer := t.TempDir()
	repoRoot := filepath.Join(outer, "repo")
	f1Path := filepath.Join(repoRoot, "internal", "sleeves", "f1pension", "engine.go")
	lftPath := filepath.Join(repoRoot, "internal", "sleeves", "lftqvqm", "engine.go")
	preregPath := filepath.Join(repoRoot, "prereg.json")
	ledgerPath := filepath.Join(repoRoot, "forward_ledger.jsonl")
	snapPath := filepath.Join(repoRoot, "snapshot.json")
	outsidePath := filepath.Join(outer, "outside.go")

	for p, content := range map[string]string{
		f1Path:      "package f1pension\n",
		lftPath:     "package lftqvqm\n",
		preregPath:  `{"v":1}` + "\n",
		ledgerPath:  `{"date":"2026-12-20","strategy":"f1"}` + "\n",
		snapPath:    `{"alloc":1}` + "\n",
		outsidePath: "package outside\n",
	} {
		if err := WriteFileAtomic(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	manifest, err := ComputeFreezeManifest(repoRoot, preregPath, ledgerPath, snapPath, []string{lftPath, f1Path})
	if err != nil {
		t.Fatalf("ComputeFreezeManifest failed: %v", err)
	}
	if len(manifest.SourceHashes) != 2 {
		t.Fatalf("expected 2 distinct source hashes, got %v", manifest.SourceHashes)
	}
	if got := manifest.SourceHashes["internal/sleeves/f1pension/engine.go"]; got != SHA256Bytes([]byte("package f1pension\n")) {
		t.Fatalf("unexpected f1pension hash: %s", got)
	}
	if got := manifest.SourceHashes["internal/sleeves/lftqvqm/engine.go"]; got != SHA256Bytes([]byte("package lftqvqm\n")) {
		t.Fatalf("unexpected lftqvqm hash: %s", got)
	}

	if _, err := ComputeFreezeManifest(repoRoot, preregPath, ledgerPath, snapPath, []string{outsidePath}); !errors.Is(err, ErrPathOutsideRoot) {
		t.Fatalf("expected ErrPathOutsideRoot for outside file, got %v", err)
	}
	if _, err := ComputeFreezeManifest(repoRoot, preregPath, ledgerPath, snapPath, []string{filepath.Join(repoRoot, "..", "outside.go")}); !errors.Is(err, ErrPathOutsideRoot) {
		t.Fatalf("expected ErrPathOutsideRoot for .. traversal, got %v", err)
	}

	symlinkEscape := filepath.Join(repoRoot, "internal", "escape.go")
	if err := os.Symlink(outsidePath, symlinkEscape); err == nil {
		if _, err := ComputeFreezeManifest(repoRoot, preregPath, ledgerPath, snapPath, []string{symlinkEscape}); !errors.Is(err, ErrPathOutsideRoot) {
			t.Fatalf("expected ErrPathOutsideRoot for symlink escaping repoRoot, got %v", err)
		}
	}

	dupAlias := filepath.Join(repoRoot, "internal", "sleeves", "..", "sleeves", "f1pension", "engine.go")
	if _, err := ComputeFreezeManifest(repoRoot, preregPath, ledgerPath, snapPath, []string{f1Path, dupAlias}); !errors.Is(err, ErrDuplicateSource) {
		t.Fatalf("expected ErrDuplicateSource, got %v", err)
	}
}
