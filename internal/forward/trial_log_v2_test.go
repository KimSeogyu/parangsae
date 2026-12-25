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

	"github.com/KimSeogyu/parangsae/internal/spec"
)

func TestWriteFileAtomicNoConcurrentRace(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "shared_cache.json")
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			payload := []byte(fmt.Sprintf(`{"worker":%d}`, id))
			if err := WriteFileAtomic(target, payload, 0o600, 0o755); err != nil {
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

func TestHoldoutDateRangesOverlapAndAssetClassSplit(t *testing.T) {
	if !holdoutDateRangesOverlap("2025-01-01", "2025-12-31", "2025-12-31", "2026-06-30") {
		t.Fatalf("boundary day overlap must be detected")
	}
	if holdoutDateRangesOverlap("2025-01-01", "2025-12-31", "2026-01-01", "2026-12-31") {
		t.Fatalf("disjoint adjacent dates must not overlap")
	}
	if holdoutDateRangesOverlap("", "2025-12-31", "2025-01-01", "2025-12-31") {
		t.Fatalf("empty range bound must return false")
	}

	tp := filepath.Join(t.TempDir(), "trials.jsonl")
	if _, err := RecordTrialV2(tp, TrialRecordV2{
		AssetClass:            spec.AssetKRXEquity,
		HypothesisID:          "H_KRX_1",
		PreregSHA256:          strings.Repeat("1", 64),
		HoldoutManifestSHA256: strings.Repeat("a", 64),
		HoldoutStart:          "2026-01-01",
		HoldoutEnd:            "2026-06-30",
		HoldoutUnlocked:       true,
		Status:                "HOLDOUT_UNLOCKED",
	}, true); err != nil {
		t.Fatal(err)
	}

	if _, err := RecordTrialV2(tp, TrialRecordV2{
		AssetClass:            spec.AssetKRXEquity,
		HypothesisID:          "H_KRX_2",
		PreregSHA256:          strings.Repeat("2", 64),
		HoldoutManifestSHA256: strings.Repeat("b", 64),
		HoldoutStart:          "2026-06-30",
		HoldoutEnd:            "2026-12-24",
		HoldoutUnlocked:       true,
		Status:                "HOLDOUT_UNLOCKED",
	}, true); !errors.Is(err, ErrHoldoutAlreadyUsed) {
		t.Fatalf("same asset_class overlapping window must be rejected, got %v", err)
	}

	if anchor, err := RecordTrialV2(tp, TrialRecordV2{
		AssetClass:            spec.AssetCryptoSpotPerp,
		HypothesisID:          "H_CRYPTO_1",
		PreregSHA256:          strings.Repeat("3", 64),
		HoldoutManifestSHA256: strings.Repeat("c", 64),
		HoldoutStart:          "2026-01-01",
		HoldoutEnd:            "2026-06-30",
		HoldoutUnlocked:       true,
		Status:                "HOLDOUT_UNLOCKED",
	}, true); err != nil || anchor.TrialSeq != 2 {
		t.Fatalf("different asset_class with same date range must succeed, got %+v err=%v", anchor, err)
	}

	if _, err := RecordTrialV2(tp, TrialRecordV2{
		AssetClass:            spec.AssetTokenizedEquity,
		HypothesisID:          "H_CRYPTO_1",
		PreregSHA256:          strings.Repeat("4", 64),
		HoldoutManifestSHA256: strings.Repeat("d", 64),
		HoldoutStart:          "2026-07-01",
		HoldoutEnd:            "2026-12-24",
		HoldoutUnlocked:       true,
		Status:                "HOLDOUT_UNLOCKED",
	}, true); !errors.Is(err, ErrHoldoutAlreadyUsed) {
		t.Fatalf("global hypothesis reuse across asset classes must fail, got %v", err)
	}

	if _, err := RecordTrialV2(tp, TrialRecordV2{
		AssetClass:            spec.AssetUSEquity,
		HypothesisID:          "H_US_FORBIDDEN",
		PreregSHA256:          strings.Repeat("5", 64),
		HoldoutManifestSHA256: strings.Repeat("e", 64),
		HoldoutStart:          "2026-07-01",
		HoldoutEnd:            "2026-12-24",
		HoldoutUnlocked:       true,
		Status:                "HOLDOUT_UNLOCKED",
	}, true); !errors.Is(err, ErrInvalidEntry) {
		t.Fatalf("US_EQUITY holdout unlock must be rejected, got %v", err)
	}
}

func TestTrialLogV2ValidationAndStatsHelpers(t *testing.T) {
	tp := filepath.Join(t.TempDir(), "trials.jsonl")
	if _, err := RecordTrialV2(tp, TrialRecordV2{HypothesisID: "  ", AssetClass: spec.AssetKRXEquity, Status: "DEV_PASS"}, true); !errors.Is(err, ErrEmptyHypothesis) {
		t.Fatalf("expected ErrEmptyHypothesis, got %v", err)
	}
	if _, err := RecordTrialV2(tp, TrialRecordV2{
		AssetClass:      spec.AssetKRXEquity,
		HypothesisID:    "H_MISSING_PREREG",
		HoldoutUnlocked: true,
		Status:          "HOLDOUT_UNLOCKED",
	}, true); !errors.Is(err, ErrMissingPrereg) {
		t.Fatalf("expected ErrMissingPrereg, got %v", err)
	}
	if _, err := RecordTrialV2(tp, TrialRecordV2{
		AssetClass:      spec.AssetKRXEquity,
		HypothesisID:    "H_MISSING_MANIFEST",
		PreregSHA256:    strings.Repeat("a", 64),
		HoldoutUnlocked: true,
		Status:          "HOLDOUT_UNLOCKED",
	}, true); !errors.Is(err, ErrMissingHoldoutManifest) {
		t.Fatalf("expected ErrMissingHoldoutManifest, got %v", err)
	}

	if _, err := RecordTrialV2(tp, TrialRecordV2{
		AssetClass:   spec.AssetKRXEquity,
		HypothesisID: "H_DEV_1",
		DevSRAnnual:  "1.25",
		Status:       "DEV_PASS",
	}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordTrialV2(tp, TrialRecordV2{
		AssetClass:   spec.AssetKRXEquity,
		HypothesisID: "H_AUDIT_1",
		DevSRAnnual:  "9.99",
		Status:       "AUDIT_PASS",
	}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordTrialV2(tp, TrialRecordV2{
		AssetClass:   spec.AssetKRXEquity,
		HypothesisID: "H_DEV_EMPTY_SR",
		DevSRAnnual:  "",
		Status:       "DEV_REFUTED",
	}, true); err != nil {
		t.Fatal(err)
	}
	log, err := ReadTrialLog(tp)
	if err != nil {
		t.Fatal(err)
	}
	if got := CountByAssetClass(log, spec.AssetKRXEquity, 3); got != 2 {
		t.Fatalf("CountByAssetClass=%d want 2 (excluding AUDIT_PASS)", got)
	}
	srs := ValidDevSRStrings(log, spec.AssetKRXEquity, 3)
	if len(srs) != 1 || srs[0] != "1.25" {
		t.Fatalf("ValidDevSRStrings=%v want [1.25]", srs)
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
		go func() {
			defer wg.Done()
			<-startHoldout
			anchor, err := RecordTrialV2(holdoutPath, TrialRecordV2{
				AssetClass:            spec.AssetKRXEquity,
				HypothesisID:          "H_CONC",
				PreregSHA256:          strings.Repeat("a", 64),
				HoldoutManifestSHA256: strings.Repeat("b", 64),
				HoldoutStart:          "2026-01-01",
				HoldoutEnd:            "2026-12-24",
				HoldoutUnlocked:       true,
				Status:                "HOLDOUT_UNLOCKED",
			}, true)
			if err == nil {
				if anchor.TrialSeq != 1 {
					t.Errorf("winner expected seq=1, got %d", anchor.TrialSeq)
				}
				winners.Add(1)
				return
			}
			if errors.Is(err, ErrHoldoutAlreadyUsed) {
				used.Add(1)
				return
			}
			t.Errorf("unexpected error in worker: %v", err)
		}()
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
			anchor, err := RecordTrialV2(devPath, TrialRecordV2{
				AssetClass:   spec.AssetKRXEquity,
				HypothesisID: fmt.Sprintf("H_DEV_%d", id),
				PreregSHA256: fmt.Sprintf("%064x", id+1),
				Status:       "DEV_PASS",
			}, true)
			if err != nil {
				t.Errorf("dev worker %d failed: %v", id, err)
				return
			}
			seqs[id] = anchor.TrialSeq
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
	log, err := ReadTrialLog(devPath)
	if err != nil || len(log.TrialsV2) != 32 {
		t.Fatalf("expected 32 persisted trials, got len=%d err=%v", len(log.TrialsV2), err)
	}
	for i, r := range log.TrialsV2 {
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
		anchor, err := RecordTrialV2(tp, TrialRecordV2{
			AssetClass:            spec.AssetKRXEquity,
			HypothesisID:          "H_MP",
			PreregSHA256:          strings.Repeat("a", 64),
			HoldoutManifestSHA256: strings.Repeat("b", 64),
			HoldoutStart:          "2026-01-01",
			HoldoutEnd:            "2026-12-24",
			HoldoutUnlocked:       true,
			Status:                "HOLDOUT_UNLOCKED",
		}, true)
		if err == nil {
			fmt.Printf("RESULT:WIN:%d\n", anchor.TrialSeq)
			return
		}
		if errors.Is(err, ErrHoldoutAlreadyUsed) {
			fmt.Println("RESULT:USED")
			return
		}
		t.Fatalf("unexpected holdout error: %v", err)
	case "dev":
		anchor, err := RecordTrialV2(tp, TrialRecordV2{
			AssetClass:   spec.AssetKRXEquity,
			HypothesisID: "H_MP_DEV_" + worker,
			PreregSHA256: strings.Repeat("c", 64),
			Status:       "DEV_PASS",
		}, true)
		if err != nil {
			t.Fatalf("unexpected dev error: %v", err)
		}
		fmt.Printf("RESULT:SEQ:%d\n", anchor.TrialSeq)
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
	hLog, err := ReadTrialLog(holdoutPath)
	if err != nil || len(hLog.TrialsV2) != 1 || hLog.TrialsV2[0].TrialSeq != 1 || !hLog.TrialsV2[0].HoldoutUnlocked {
		t.Fatalf("unexpected persisted multi-process holdout rows: %+v err=%v", hLog.TrialsV2, err)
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
	dLog, err := ReadTrialLog(devPath)
	if err != nil || len(dLog.TrialsV2) != procs {
		t.Fatalf("expected %d multi-process dev rows, got len=%d err=%v", procs, len(dLog.TrialsV2), err)
	}
	for i, r := range dLog.TrialsV2 {
		if r.TrialSeq != i+1 {
			t.Fatalf("persisted TrialSeq mismatch at %d: %d", i, r.TrialSeq)
		}
	}
}

func TestLargeJSONLLinesTornTailAndCanonicalJSON(t *testing.T) {
	dir := t.TempDir()
	blob := strings.Repeat("a", 256*1024)

	tp := filepath.Join(dir, "large_trials.jsonl")
	anchor, err := RecordTrialV2(tp, TrialRecordV2{
		AssetClass:        spec.AssetKRXEquity,
		HypothesisID:      "H_LARGE",
		StrategyID:        blob,
		PreregSHA256:      strings.Repeat("b", 64),
		DevManifestSHA256: strings.Repeat("c", 64),
		Status:            "DEV_PASS",
	}, true)
	if err != nil || anchor.TrialSeq != 1 {
		t.Fatalf("large trial record failed: anchor=%+v err=%v", anchor, err)
	}
	tLog, err := ReadTrialLog(tp)
	if err != nil || len(tLog.TrialsV2) != 1 || tLog.TrialsV2[0].StrategyID != blob {
		t.Fatalf("large trial read mismatch: len=%d err=%v", len(tLog.TrialsV2), err)
	}

	tornTrials := filepath.Join(dir, "torn_trials.jsonl")
	if err := os.WriteFile(tornTrials, []byte(`{"schema_version":2,"record_kind":"TRIAL","trial_seq":1,"hypothesis_id":"H1","status":"DEV_PASS"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTrialLog(tornTrials); !errors.Is(err, ErrCorruptLedger) {
		t.Fatalf("ReadTrialLog expected ErrCorruptLedger on torn non-newline tail, got %v", err)
	}
	if _, err := RecordTrialV2(tornTrials, TrialRecordV2{AssetClass: spec.AssetKRXEquity, HypothesisID: "H2", Status: "DEV_PASS"}, true); !errors.Is(err, ErrCorruptLedger) {
		t.Fatalf("RecordTrialV2 expected ErrCorruptLedger on torn non-newline tail, got %v", err)
	}

	a := json.RawMessage(`{"z":150,"y":0,"x":1,"huge":1.500e5000,"frac":0.0150}`)
	b := json.RawMessage(`{"x":1.0e0,"y":-0.00,"z":1.50e+2,"frac":1.5e-2,"huge":15.0e+4999}`)
	if !CanonicalJSONEqual(a, b) {
		t.Fatalf("expected algebraically identical JSON numbers to match")
	}
	for idx, badJSON := range []string{
		`{"a":1,"a":2}`,
		`{"a":1,"\u0061":2}`,
		`{"outer":{"dup":true,"dup":false}}`,
		`[{"k":1,"k":2}]`,
		`{"a":1}{"b":2}`,
	} {
		if _, ok := CanonicalJSONBytes(json.RawMessage(badJSON)); ok {
			t.Fatalf("badJSON[%d]=%s must be rejected by CanonicalJSONBytes", idx, badJSON)
		}
	}

	tmpPath := filepath.Join(dir, "remove_me.txt")
	if err := WriteFileAtomic(tmpPath, []byte("ok"), 0o600, 0o755); err != nil {
		t.Fatal(err)
	}
	h, err := SHA256File(tmpPath)
	if err != nil || h != SHA256Bytes([]byte("ok")) {
		t.Fatalf("SHA256File mismatch: %q err=%v", h, err)
	}
	if err := RemoveFile(tmpPath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tmpPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("RemoveFile did not remove %s: %v", tmpPath, err)
	}
	if err := RemoveFile(dir + string(filepath.Separator)); !errors.Is(err, errNamesDirectory) {
		t.Fatalf("expected errNamesDirectory, got %v", err)
	}
	_ = bytes.Equal(nil, nil)
}
