package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func liveReceiptGateResult(t *testing.T, extra ...string) (bool, string) {
	t.Helper()
	dir := t.TempDir()
	args := append([]string{
		"--strategy=tender",
		"--wal=" + filepath.Join(dir, "orders.wal.jsonl"),
		"--ledger-state=" + filepath.Join(dir, "ledger.json"),
		"--cache-dir=" + filepath.Join(dir, "docs"),
	}, extra...)
	opt, err := parseLiveFlags(args)
	if err != nil {
		return false, err.Error()
	}
	var buf bytes.Buffer
	_, ok := validateLiveCLIOptions(opt, slog.New(slog.NewJSONHandler(&buf, nil)))
	return ok, buf.String()
}

func liveCopyTrialLogToAnotherRepo(t *testing.T, src string, keepLines int) string {
	t.Helper()
	lines := strings.SplitAfter(string(wp6FileBytes(t, src)), "\n")
	if keepLines < len(lines) {
		lines = lines[:keepLines]
	}
	dst := filepath.Join(courtTestRepo(t, "github.com/KimSeogyu/parangsae"), "research", "prereg", "trials.jsonl")
	if err := os.WriteFile(dst, []byte(strings.Join(lines, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestLiveProvenReceiptIsVerifiedAgainstItsAnchoredTrialLogRow(t *testing.T) {
	f := wp6NewCourtFixture(t)
	if rc := f.court("H_LIVE_ANCHOR_TUNE"); rc != 1 && rc != 3 {
		t.Fatalf("expected a dev-only court trial, got exit %d", rc)
	}
	receipt := filepath.Join(f.dir, "proven.json")
	if rc := f.court("H_LIVE_ANCHOR", "--holdout-stream="+f.hold, "--unlock-holdout", "--receipt-out="+receipt); rc != 0 {
		t.Fatalf("expected PROVEN_VALID unlock, got exit %d", rc)
	}
	if ok, logs := liveReceiptGateResult(t, "--proven-receipt="+receipt, "--trial-log="+f.canonical); !ok {
		t.Fatalf("live must accept the court's own receipt with its canonical trial log: %s", logs)
	}

	other := wp6NewCourtFixture(t)
	for _, hyp := range []string{"H_LIVE_ANCHOR_TUNE", "H_LIVE_ANCHOR"} {
		if rc := other.court(hyp); rc != 1 && rc != 3 {
			t.Fatalf("expected a dev-only court trial in the foreign log, got exit %d", rc)
		}
	}
	foreign := liveCopyTrialLogToAnotherRepo(t, other.canonical, 2)
	truncated := liveCopyTrialLogToAnotherRepo(t, f.canonical, 1)
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"receipt_without_trial_log", []string{"--proven-receipt=" + receipt}, "--trial-log"},
		{"truncated_trial_log", []string{"--proven-receipt=" + receipt, "--trial-log=" + truncated}, "absent"},
		{"foreign_trial_log", []string{"--proven-receipt=" + receipt, "--trial-log=" + foreign}, "record_sha256"},
		{"trial_log_without_receipt", []string{"--trial-log=" + f.canonical}, "--trial-log"},
	} {
		ok, logs := liveReceiptGateResult(t, c.args...)
		if ok {
			t.Errorf("%s: live accepted the receipt gate", c.name)
			continue
		}
		if !strings.Contains(logs, c.want) {
			t.Errorf("%s: rejection must name %q, got %s", c.name, c.want, logs)
		}
	}
}
