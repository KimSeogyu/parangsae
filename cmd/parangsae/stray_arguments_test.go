package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runCapturingStderr(t *testing.T, args ...string) (int, string) {
	t.Helper()
	captured, err := os.Create(filepath.Join(t.TempDir(), "stderr.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = captured.Close() }()
	orig := os.Stderr
	os.Stderr = captured
	rc := run(args)
	os.Stderr = orig
	if _, err := captured.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(captured)
	if err != nil {
		t.Fatal(err)
	}
	return rc, string(out)
}

func TestEverySubcommandNamesTheStrayArgumentItRefuses(t *testing.T) {
	for _, args := range [][]string{
		{"collect", "--timeout=0s", "stray"},
		{"court", "--track=bogus", "stray"},
		{"live", "stray"},
		{"emergency-flatten", "--realm=paper/KRX/default", "stray"},
		{"import", "--source=bogus", "stray"},
		{"compare", "--track=bogus", "stray"},
		{"export-jsonl", "--manifest=x", "stray"},
	} {
		t.Run(args[0], func(t *testing.T) {
			rc, stderr := runCapturingStderr(t, args...)
			if rc != 2 || !strings.Contains(stderr, "\"stray\"") {
				t.Fatalf("%v exit=%d, want 2 with the stray argument named:\n%s", args, rc, stderr)
			}
		})
	}
}

func TestBooleanFlagFollowedByFalseIsRefusedInsteadOfReadAsTrue(t *testing.T) {
	if cf, err := parseCourtFlags([]string{"--unlock-holdout", "false", "--max-participation-bps=500"}); err == nil {
		t.Errorf("court read '--unlock-holdout false' as unlock=%v part=%d", cf.unlockHoldout, cf.maxPartBps)
	}
	if opt, err := parseCollectFlags([]string{"--kis", "false", "--to=20241231"}); err == nil {
		t.Errorf("collect read '--kis false' as kis=%v", opt.useKIS)
	}
}

func TestBooleanFlagWithAnAttachedValueIsAccepted(t *testing.T) {
	t.Parallel()
	cf, err := parseCourtFlags([]string{"--unlock-holdout=false", "--max-participation-bps=500"})
	if err != nil || cf.unlockHoldout || cf.maxPartBps != 500 {
		t.Fatalf("--unlock-holdout=false parsed as unlock=%v part=%d err=%v", cf.unlockHoldout, cf.maxPartBps, err)
	}
}

func TestCourtWithAStrayArgumentRecordsNoTrial(t *testing.T) {
	f := wp6NewCourtFixture(t)
	if rc := f.court("H_STRAY", "stray", "--max-participation-bps=500"); rc != 2 {
		t.Fatalf("court with a stray argument exit=%d, want 2", rc)
	}
	wp6AssertAbsent(t, f.canonical)
}

func TestImportWithAStrayArgumentWritesNoDataset(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	in, outDir := filepath.Join(dir, "in.csv"), filepath.Join(dir, "out_ds")
	if err := os.WriteFile(in, []byte("date,open,high,low,close,volume\n2024-01-02,100,102,99,101,50000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"import", "--source=csv", "--asset-class=US_EQUITY", "--venue=US", "--market-type=equity", "--board=US", "--input=" + in, "--out-dir=" + outDir, "--symbol=SPY", "stray"}); rc != 2 {
		t.Fatalf("import with a stray argument exit=%d, want 2", rc)
	}
	wp6AssertAbsent(t, filepath.Join(outDir, "manifest.json"))
}
