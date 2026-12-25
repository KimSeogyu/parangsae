package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/forward"
)

func TestCourtKeepsTheHoldoutSealedWithoutAWritableReceiptPath(t *testing.T) {
	f := wp6NewCourtFixture(t)
	unlock := []string{
		"court", "--strategy=tender", "--asset-class=KRX_EQUITY", "--hypothesis=H_RECEIPT_PATH",
		"--prereg=" + f.prereg, "--dev-manifest=" + f.dev, "--holdout-manifest=" + f.hold,
		"--holdout-start=2025-01-01", "--holdout-end=2025-12-31", "--unlock-holdout",
		"--initial-capital=KRW:100000000", "--reporting-currency=KRW",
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
	if rc := f.court("H_RECEIPT_PATH", "--holdout-manifest="+f.hold, "--holdout-start=2025-01-01", "--holdout-end=2025-12-31", "--unlock-holdout", "--receipt-out="+receipt); rc != 0 {
		t.Fatalf("the refused runs must leave the holdout usable, got exit %d", rc)
	}
	if entries, err := os.ReadDir(filepath.Dir(receipt)); err != nil || len(entries) != 1 {
		t.Fatalf("only the receipt may remain in its directory: %v err=%v", entries, err)
	}
}

func TestCourtPrintsAReceiptItCannotSave(t *testing.T) {
	f := wp6NewCourtFixture(t)
	receipt := filepath.Join(f.dir, "receipt.json")
	var once sync.Once
	f.env.now = func() time.Time {
		once.Do(func() { _ = os.Mkdir(receipt, 0o755) })
		return time.Now().UTC()
	}
	rc, out := wp8aCaptureStdout(t, func() int {
		return f.court("H_LOST_RECEIPT", "--scratch-trial-log="+filepath.Join(f.dir, "scratch.jsonl"), "--receipt-out="+receipt)
	})
	if rc != 1 {
		t.Fatalf("a receipt that cannot be saved must exit 1, got %d", rc)
	}
	start := strings.Index(out, "\n{")
	if start < 0 {
		t.Fatalf("stdout must carry the receipt JSON, got %s", out)
	}
	var v forward.SignedReceiptV2
	if err := json.NewDecoder(strings.NewReader(out[start:])).Decode(&v); err != nil || v.Payload.HypothesisID != "H_LOST_RECEIPT" {
		t.Fatalf("printed receipt %+v err=%v", v, err)
	}
}
