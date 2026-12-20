package forward

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestAppendIdempotentBlocksSameDayOverwrite(t *testing.T) {
	dir := t.TempDir()
	lp := filepath.Join(dir, "forward_ledger.jsonl")
	sp := filepath.Join(dir, "latest_allocation_2026_12_20.json")

	appended, err := AppendIdempotent(lp, LedgerEntry{
		Date:        "2026-12-20",
		Strategy:    "tender_v1",
		EquityTicks: 100,
	})
	if err != nil || !appended {
		t.Fatalf("first append failed: appended=%v err=%v", appended, err)
	}
	if err := WriteSnapshotIfAppended(sp, []byte(`{"day":1}`), appended); err != nil {
		t.Fatal(err)
	}

	appended2, err := AppendIdempotent(lp, LedgerEntry{
		Date:        "2026-12-20",
		Strategy:    "tender_v1",
		EquityTicks: 999,
	})
	if err != nil || appended2 {
		t.Fatalf("second same-day append must be no-op: appended=%v err=%v", appended2, err)
	}
	if err := WriteSnapshotIfAppended(sp, []byte(`{"day":999}`), appended2); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(sp)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"day":1}` {
		t.Fatalf("snapshot overwritten when appended==false: %s", string(got))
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
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("target missing after concurrent atomic writes: %v", err)
	}
}

func TestTrialLogMonotonicCounter(t *testing.T) {
	tp := filepath.Join(t.TempDir(), "trials.jsonl")
	m1, err := RecordTrial(tp, TrialRecord{HypothesisID: "H1", PreregSHA256: "abc", Status: "DEV"})
	if err != nil || m1 != 1 {
		t.Fatalf("got m1=%d err=%v", m1, err)
	}
	m2, err := RecordTrial(tp, TrialRecord{HypothesisID: "H2", PreregSHA256: "def", Status: "DEV"})
	if err != nil || m2 != 2 {
		t.Fatalf("got m2=%d err=%v", m2, err)
	}
}
