package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"parangsae/internal/forward"
)

type wp6CourtFixture struct {
	dir, prereg, dev, hold, canonical string
}

func wp6NewCourtFixture(t *testing.T) wp6CourtFixture {
	t.Helper()
	dir := t.TempDir()
	f := wp6CourtFixture{
		dir:       dir,
		prereg:    filepath.Join(dir, "prereg.md"),
		dev:       filepath.Join(dir, "dev.jsonl"),
		hold:      filepath.Join(dir, "hold.jsonl"),
		canonical: filepath.Join(dir, "trials.jsonl"),
	}
	if err := os.WriteFile(f.prereg, []byte("# Frozen WP6 Canonical Trial Log Prereg\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteStreamJSONL(f.dev, buildCLITenderRecords(2024, 5)); err != nil {
		t.Fatal(err)
	}
	if err := WriteStreamJSONL(f.hold, buildCLITenderRecords(2025, 3)); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	return f
}

func (f wp6CourtFixture) court(hyp string, extra ...string) int {
	args := []string{"court", "--strategy=tender", "--hypothesis=" + hyp, "--prereg=" + f.prereg, "--stream=" + f.dev}
	return run(append(args, extra...))
}

func wp6FileBytes(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func wp6AssertAbsent(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("%s must not exist (err=%v)", p, err)
	}
}

func TestWP6CourtDefaultTrialLogIsBesidePreregNotCwd(t *testing.T) {
	f := wp6NewCourtFixture(t)
	f.court("H_WP6_DEFAULT")
	wp6AssertAbsent(t, filepath.Join("data", "trials.jsonl"))
	rows, err := forward.ReadTrials(f.canonical)
	if err != nil || len(rows) != 1 || rows[0].HypothesisID != "H_WP6_DEFAULT" {
		t.Fatalf("default --trial-log must be the canonical trials.jsonl beside --prereg; rows=%+v err=%v", rows, err)
	}
}

func TestWP6CourtRefusesEverySideTrialLog(t *testing.T) {
	f := wp6NewCourtFixture(t)
	f.court("H_WP6_BOUND")
	side := filepath.Join(f.dir, "side", "trials.jsonl")
	if rc := f.court("H_WP6_BOUND", "--trial-log="+side); rc != 2 {
		t.Fatalf("a side --trial-log for a hypothesis already in the canonical log must exit 2, got %d", rc)
	}
	if rc := f.court("H_WP6_FRESH", "--trial-log="+side); rc != 2 {
		t.Fatalf("a side --trial-log for a hypothesis the canonical log never saw must also exit 2, got %d", rc)
	}
	wp6AssertAbsent(t, side)
	link := filepath.Join(t.TempDir(), "prereg_dir_link")
	if err := os.Symlink(f.dir, link); err != nil {
		t.Fatal(err)
	}
	for _, same := range []string{filepath.Join(f.dir, ".", "trials.jsonl"), filepath.Join(link, "trials.jsonl")} {
		if rc := f.court("H_WP6_SAME_LOG", "--trial-log="+same); rc == 2 {
			t.Fatalf("--trial-log=%s names the canonical log and must be accepted", same)
		}
	}
	rows, err := forward.ReadTrials(f.canonical)
	if err != nil || len(rows) != 3 {
		t.Fatalf("only the canonical log may grow: rows=%+v err=%v", rows, err)
	}
}

func wp6ReceiptM(t *testing.T, receipt string) int {
	t.Helper()
	var v struct {
		M int `json:"cumulative_trials_m"`
	}
	if err := json.Unmarshal(wp6FileBytes(t, receipt), &v); err != nil {
		t.Fatal(err)
	}
	return v.M
}

func TestWP6CourtSideLogTuningCannotHideTrialsFromCanonicalM(t *testing.T) {
	f := wp6NewCourtFixture(t)
	side := filepath.Join(f.dir, "side.jsonl")
	for i := 0; i < 8; i++ {
		if rc := f.court("H_TUNE", "--trial-log="+side); rc != 2 {
			t.Fatalf("side log tuning run %d must be refused with exit 2, got %d", i, rc)
		}
	}
	wp6AssertAbsent(t, side)
	wp6AssertAbsent(t, f.canonical)
	f.court("H_TUNE")
	f.court("H_TUNE")
	f.court("H_TUNE_RENAMED")
	rcpt := filepath.Join(f.dir, "final.json")
	f.court("H_TUNE", "--holdout-stream="+f.hold, "--unlock-holdout", "--receipt-out="+rcpt)
	rows, err := forward.ReadTrials(f.canonical)
	if err != nil || len(rows) != 4 {
		t.Fatalf("every court run, same or renamed hypothesis, must land in the canonical log: rows=%d err=%v", len(rows), err)
	}
	if m := wp6ReceiptM(t, rcpt); m != 4 {
		t.Fatalf("the unlock receipt must count all 4 canonical trials as M, got M=%d", m)
	}
}

func TestWP6CourtHoldoutUnlockOnlyOnCanonicalLog(t *testing.T) {
	f := wp6NewCourtFixture(t)
	side := filepath.Join(f.dir, "side.jsonl")
	if rc := f.court("H_WP6_UNLOCK", "--holdout-stream="+f.hold, "--unlock-holdout", "--trial-log="+side); rc != 2 {
		t.Fatalf("--unlock-holdout on a non-canonical --trial-log must exit 2, got %d", rc)
	}
	wp6AssertAbsent(t, side)
	if rc := f.court("H_WP6_UNLOCK", "--holdout-stream="+f.hold, "--unlock-holdout"); rc != 0 {
		t.Fatalf("unlock on the canonical log must reach PROVEN_VALID, got %d", rc)
	}
	other := filepath.Join(f.dir, "other.jsonl")
	if rc := f.court("H_WP6_UNLOCK_AGAIN", "--holdout-stream="+f.hold, "--unlock-holdout", "--trial-log="+other); rc != 2 {
		t.Fatalf("re-unlocking the same holdout through a fresh log must be refused, got %d", rc)
	}
	wp6AssertAbsent(t, other)
}

func TestWP6CourtRefusesToExtendLegacyCanonicalLog(t *testing.T) {
	f := wp6NewCourtFixture(t)
	legacy := []byte(`{"trial_seq":1,"hypothesis_id":"H_WP6_LEGACY","strategy_name":"kr_tender_exchange_v1","prereg_sha256":"804bd7f163f2d3b9422635547d31dfbb9fbaec295a6af1846828069e5cb170c6","data_sha256":"9b74c3792eb09e02a42d2a464aa6d7f36826f685a58e454a712341e815d07bd9","status":"DEV","date":"2026-12-22"}
`)
	if err := os.WriteFile(f.canonical, legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := f.court("H_WP6_LEGACY_NEXT"); rc != 1 {
		t.Fatalf("court must fail (exit 1) rather than extend an unchained canonical log, got %d", rc)
	}
	if rc := f.court("H_WP6_LEGACY_NEXT", "--trial-log="+f.canonical); rc != 1 {
		t.Fatalf("court must fail (exit 1) on an explicit unchained log, got %d", rc)
	}
	if !bytes.Equal(wp6FileBytes(t, f.canonical), legacy) {
		t.Fatalf("legacy canonical log must stay byte-identical")
	}
	wp6AssertAbsent(t, filepath.Join("data", "trials.jsonl"))
	side := filepath.Join(f.dir, "scratch.jsonl")
	if rc := f.court("H_WP6_LEGACY", "--trial-log="+side); rc != 2 {
		t.Fatalf("a hypothesis recorded in the legacy canonical log must not restart in a side log, got %d", rc)
	}
	wp6AssertAbsent(t, side)
}

func wp6ReceiptCanonical(t *testing.T, receipt string) bool {
	t.Helper()
	var v struct {
		Provenance struct {
			TrialLog *struct {
				Canonical bool `json:"canonical"`
			} `json:"trial_log"`
		} `json:"provenance"`
	}
	if err := json.Unmarshal(wp6FileBytes(t, receipt), &v); err != nil {
		t.Fatal(err)
	}
	if v.Provenance.TrialLog == nil {
		t.Fatalf("receipt %s lacks provenance.trial_log", receipt)
	}
	return v.Provenance.TrialLog.Canonical
}

func TestWP6CourtReceiptAnchorsCanonicalLogAndSideLogWritesNothing(t *testing.T) {
	f := wp6NewCourtFixture(t)
	canonReceipt := filepath.Join(f.dir, "canonical_receipt.json")
	f.court("H_WP6_CANON_FLAG", "--receipt-out="+canonReceipt)
	if !wp6ReceiptCanonical(t, canonReceipt) {
		t.Fatalf("a run on the trials.jsonl beside --prereg must anchor canonical=true")
	}
	sideLog := filepath.Join(f.dir, "scratch", "trials.jsonl")
	sideReceipt := filepath.Join(f.dir, "side_receipt.json")
	if rc := f.court("H_WP6_SIDE_FLAG", "--trial-log="+sideLog, "--receipt-out="+sideReceipt); rc != 2 {
		t.Fatalf("a side --trial-log must exit 2, got %d", rc)
	}
	wp6AssertAbsent(t, sideLog)
	wp6AssertAbsent(t, sideReceipt)
}
