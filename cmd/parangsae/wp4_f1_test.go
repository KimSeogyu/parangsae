package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWP4DatasetReadAndReceiptIndependentOfGOMAXPROCS(t *testing.T) {
	dir := t.TempDir()
	manifestPath := buildCLITenderManifest(t, filepath.Join(dir, "ds"), "dev", "", "", 2024, 6)
	type outcome struct {
		hash    string
		facts   []timeline.Fact
		receipt []byte
	}
	judgeAt := func(procs int) outcome {
		prev := runtime.GOMAXPROCS(procs)
		defer runtime.GOMAXPROCS(prev)
		facts, meta := wp5ReadManifestFacts(t, manifestPath)
		runDir := filepath.Join(dir, fmt.Sprintf("procs_%d", procs))
		if err := os.Mkdir(runDir, 0o700); err != nil {
			t.Fatal(err)
		}
		preregPath := filepath.Join(runDir, "prereg.md")
		if err := os.WriteFile(preregPath, []byte("# WP4 tender determinism prereg\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		receiptPath := filepath.Join(runDir, "receipt.json")
		if rc := run([]string{
			"court",
			"--strategy=tender",
			"--asset-class=KRX_EQUITY",
			"--hypothesis=H_WP4_DETERMINISM",
			"--prereg=" + preregPath,
			"--dev-manifest=" + manifestPath,
			"--initial-capital=KRW:100000000",
			"--reporting-currency=KRW",
			"--scratch-trial-log=" + filepath.Join(runDir, "trials.jsonl"),
			"--receipt-out=" + receiptPath,
		}); rc != 0 && rc != 1 && rc != exitUncountedPass {
			t.Fatalf("court exit %d", rc)
		}
		receipt, err := os.ReadFile(receiptPath)
		if err != nil {
			t.Fatal(err)
		}
		return outcome{hash: meta.ManifestSHA256, facts: facts, receipt: receipt}
	}
	serial := judgeAt(1)
	parallel := judgeAt(8)
	if serial.hash != parallel.hash {
		t.Fatalf("manifest sha differs: %s vs %s", serial.hash, parallel.hash)
	}
	if len(serial.facts) == 0 || !reflect.DeepEqual(serial.facts, parallel.facts) {
		t.Fatalf("decoded facts differ between GOMAXPROCS=1 (%d facts) and 8 (%d facts)", len(serial.facts), len(parallel.facts))
	}
	if !bytes.Equal(serial.receipt, parallel.receipt) {
		t.Fatalf("court receipts differ between GOMAXPROCS=1 and 8:\n%s\n---\n%s", serial.receipt, parallel.receipt)
	}
}
