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
		{"forward", "--sleeve=bogus", "stray"},
		{"live", "--poll-interval=0s", "stray"},
		{"import", "--format=bogus", "stray"},
		{"compare", "--track=bogus", "stray"},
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
	if cf, err := parseCourtFlags([]string{"--unlock-holdout", "false", "--idle-rate-bps=0"}); err == nil {
		t.Errorf("court read '--unlock-holdout false' as unlock=%v idle=%d", cf.unlockHoldout, cf.idleRateBps)
	}
	if opt, err := parseLiveFlags([]string{"--allow-unverified", "false", "--once"}); err == nil {
		t.Errorf("live read '--allow-unverified false' as allow=%v once=%v", opt.allowUnverified, opt.once)
	}
	if opt, err := parseCollectFlags([]string{"--allow-holdout", "false", "--to=20241231"}); err == nil {
		t.Errorf("collect read '--allow-holdout false' as allow=%v", opt.allowHoldout)
	}
	if rc, stderr := runCapturingStderr(t, "forward", "--sleeve=bogus", "--force-rebalance", "false"); rc != 2 || !strings.Contains(stderr, "\"false\"") {
		t.Errorf("forward '--force-rebalance false' exit=%d, want 2 with the argument named:\n%s", rc, stderr)
	}
}

func TestBooleanFlagWithAnAttachedValueIsAccepted(t *testing.T) {
	t.Parallel()
	cf, err := parseCourtFlags([]string{"--unlock-holdout=false", "--idle-rate-bps=0"})
	if err != nil || cf.unlockHoldout || cf.idleRateBps != 0 {
		t.Fatalf("--unlock-holdout=false parsed as unlock=%v idle=%d err=%v", cf.unlockHoldout, cf.idleRateBps, err)
	}
}

func TestCourtWithAStrayArgumentRecordsNoTrial(t *testing.T) {
	f := wp6NewCourtFixture(t)
	if rc := f.court("H_STRAY", "stray", "--idle-rate-bps=0"); rc != 2 {
		t.Fatalf("court with a stray argument exit=%d, want 2", rc)
	}
	wp6AssertAbsent(t, f.canonical)
}

func TestImportWithAStrayArgumentWritesNoStream(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.csv"), filepath.Join(dir, "out.jsonl")
	if err := os.WriteFile(in, []byte("date,open,high,low,close,volume\n2024-01-02,100,102,99,101,50000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"import", "--format=csv", "--input=" + in, "--output=" + out, "--symbol=SPY", "stray", "--market=KRX_ETF"}); rc != 2 {
		t.Fatalf("import with a stray argument exit=%d, want 2", rc)
	}
	wp6AssertAbsent(t, out)
}
