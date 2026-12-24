package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/court"
)

func TestCourtKeepsTheHoldoutSealedWithoutAWritableReceiptPath(t *testing.T) {
	f := wp6NewCourtFixture(t)
	unlock := []string{
		"court", "--strategy=tender", "--hypothesis=H_RECEIPT_PATH", "--prereg=" + f.prereg, "--stream=" + f.dev,
		"--holdout-stream=" + f.hold, "--unlock-holdout",
	}
	for name, extra := range map[string][]string{
		"no receipt path":     nil,
		"empty receipt path":  {"--receipt-out="},
		"blank receipt path":  {"--receipt-out= "},
		"path is a directory": {"--receipt-out=" + t.TempDir()},
		"below a file":        {"--receipt-out=" + filepath.Join(f.dev, "receipt.json")},
		"new directory":       {"--receipt-out=" + filepath.Join(f.dir, "receipts") + string(filepath.Separator)},
	} {
		t.Run(name, func(t *testing.T) {
			requireRefusedWithoutTouchingFiles(t, f.dir, append(unlock[:len(unlock):len(unlock)], extra...))
		})
	}
	wp6AssertAbsent(t, f.canonical)
	receipt := filepath.Join(f.dir, "new", "receipt.json")
	if rc := run(append(unlock, "--receipt-out="+receipt)); rc != 0 {
		t.Fatalf("the refused runs must leave the holdout usable, got exit %d", rc)
	}
	if entries, err := os.ReadDir(filepath.Dir(receipt)); err != nil || len(entries) != 1 {
		t.Fatalf("only the receipt may remain in its directory: %v err=%v", entries, err)
	}
}

func TestCourtPrintsAReceiptItCannotSave(t *testing.T) {
	f := wp6NewCourtFixture(t)
	rc, out := wp8aCaptureStdout(t, func() int {
		return f.court("H_LOST_RECEIPT", "--scratch-trial-log="+filepath.Join(f.dir, "scratch.jsonl"), "--receipt-out="+t.TempDir())
	})
	if rc != 1 {
		t.Fatalf("a receipt that cannot be saved must exit 1, got %d", rc)
	}
	start := strings.Index(out, "\n{")
	if start < 0 {
		t.Fatalf("stdout must carry the receipt JSON, got %s", out)
	}
	var v court.Verdict
	if err := json.NewDecoder(strings.NewReader(out[start:])).Decode(&v); err != nil || v.HypothesisID != "H_LOST_RECEIPT" {
		t.Fatalf("printed receipt %+v err=%v", v, err)
	}
}
