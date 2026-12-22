package main

import (
	"os"
	"path/filepath"
	"testing"

	"parangsae/internal/forward"
)

func TestW2CourtSymlinkedPreregKeepsItsCanonicalTrialLog(t *testing.T) {
	f := wp6NewCourtFixture(t)
	f.court("H_W2_LINK")
	linked := f
	linked.prereg = filepath.Join(t.TempDir(), "prereg.md")
	if err := os.Symlink(f.prereg, linked.prereg); err != nil {
		t.Fatal(err)
	}
	receipt := filepath.Join(f.dir, "linked.json")
	if rc := linked.court("H_W2_LINK", "--receipt-out="+receipt); rc == 2 {
		t.Fatalf("a symlinked --prereg must still be judged, got exit 2")
	}
	if m := wp6ReceiptM(t, receipt); m != 2 {
		t.Errorf("a symlink to the prereg must continue its trial count, got M=%d want 2", m)
	}
	besideLink := filepath.Join(filepath.Dir(linked.prereg), "trials.jsonl")
	if rc := linked.court("H_W2_LINK", "--trial-log="+besideLink); rc != 2 {
		t.Errorf("a log beside the symlink is a side log and must exit 2, got %d", rc)
	}
	wp6AssertAbsent(t, besideLink)
	rows, err := forward.ReadTrials(f.canonical)
	if err != nil || len(rows) != 2 {
		t.Fatalf("both judged runs must land in the log beside the real prereg: rows=%d err=%v", len(rows), err)
	}
}
