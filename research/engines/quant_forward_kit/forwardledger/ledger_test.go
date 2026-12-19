package forwardledger

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type sampleState struct {
	LiveEquity float64 `json:"live_equity"`
	SARMult    float64 `json:"sar_mult"`
}

func TestZeroComments(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		f, pErr := parser.ParseFile(fset, e.Name(), nil, parser.ParseComments)
		if pErr != nil {
			t.Fatalf("parse %s: %v", e.Name(), pErr)
		}
		if len(f.Comments) > 0 {
			t.Fatalf("found %d comment groups in %s", len(f.Comments), e.Name())
		}
	}
}

func TestAppendIdempotentBlocksSameDayOverwrite(t *testing.T) {
	dir := t.TempDir()
	ledgerPath := filepath.Join(dir, "forward_ledger.jsonl")
	snapPath := filepath.Join(dir, "latest_allocation_2026_12_19.json")

	day0 := Row[sampleState]{
		AsOfDate: "2026-12-19",
		State:    sampleState{LiveEquity: 1.0, SARMult: 1.0},
	}
	appended, err := AppendIdempotent(ledgerPath, snapPath, &day0)
	if err != nil || !appended || day0.ForwardPaperDay != 0 {
		t.Fatalf("day0 append unexpected: appended=%v day=%d err=%v", appended, day0.ForwardPaperDay, err)
	}
	origSnap, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatal(err)
	}

	tampered := Row[sampleState]{
		AsOfDate: "2026-12-19",
		State:    sampleState{LiveEquity: 9.99, SARMult: 0.25},
	}
	appended, err = AppendIdempotent(ledgerPath, snapPath, &tampered)
	if err != nil {
		t.Fatal(err)
	}
	if appended {
		t.Fatal("expected duplicate as_of_date not to append")
	}
	if tampered.State.LiveEquity != 1.0 || tampered.State.SARMult != 1.0 {
		t.Fatalf("expected existing row returned, got %+v", tampered.State)
	}
	afterSnap, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterSnap) != string(origSnap) {
		t.Fatal("snapshot file was overwritten on duplicate same-day run")
	}
}

func TestDay1PlusStatePersistence(t *testing.T) {
	dir := t.TempDir()
	ledgerPath := filepath.Join(dir, "forward_ledger.jsonl")

	d0 := Row[sampleState]{AsOfDate: "2026-12-19", State: sampleState{LiveEquity: 1.0, SARMult: 1.0}}
	if _, err := AppendIdempotent(ledgerPath, "", &d0); err != nil {
		t.Fatal(err)
	}
	d1 := Row[sampleState]{AsOfDate: "2026-12-21", State: sampleState{LiveEquity: 0.94, SARMult: 0.5}}
	if _, err := AppendIdempotent(ledgerPath, "", &d1); err != nil {
		t.Fatal(err)
	}
	rows, err := ReadRows[sampleState](ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(rows))
	}
	if rows[1].ForwardPaperDay != 1 || rows[1].State.SARMult != 0.5 || rows[1].State.LiveEquity != 0.94 {
		t.Fatalf("unexpected persisted Day-1 state: %+v", rows[1])
	}
}

func TestWriteFileAtomicNoConcurrentRace(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "CIK0001754301.json")
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			payload := fmt.Sprintf("{\"writer\":%d,\"entity\":\"FOX_FOXA\"}\n", id)
			if err := WriteFileAtomic(target, []byte(payload), 0o644); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent atomic write failed: %v", err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "FOX_FOXA") || !strings.HasSuffix(string(data), "\n") {
		t.Fatalf("corrupted final file content: %q", string(data))
	}
}

func TestAssertParityRejectsDrift(t *testing.T) {
	if err := AssertParity("s6_2021_ok", 0.1611, 0.1611, 1e-12); err != nil {
		t.Fatalf("unexpected parity error: %v", err)
	}
	if err := AssertParity("s6_2021_drift", 0.3958, 0.1611, 1e-12); err == nil {
		t.Fatal("expected parity check to fail on 0.3958 vs 0.1611 drift")
	}
}
