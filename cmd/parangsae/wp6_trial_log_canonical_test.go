package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/forward"
)

type wp6CourtFixture struct {
	dir, prereg, dev, hold, canonical string
}

func wp6NewCourtFixture(t *testing.T) wp6CourtFixture {
	t.Helper()
	dir := courtTestRepo(t, "github.com/KimSeogyu/parangsae")
	f := wp6CourtFixture{
		dir:       dir,
		prereg:    filepath.Join(dir, "research", "prereg", "prereg.md"),
		dev:       filepath.Join(dir, "dev.jsonl"),
		hold:      filepath.Join(dir, "hold.jsonl"),
		canonical: filepath.Join(dir, "research", "prereg", "trials.jsonl"),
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

func TestWP6CourtCountsEveryPreregOfTheRepositoryInOneLog(t *testing.T) {
	f := wp6NewCourtFixture(t)
	nested := copyTestFile(t, f.prereg, filepath.Join(filepath.Dir(f.prereg), "2026", "prereg.md"))
	link := symlinkTo(t, f.dir, filepath.Join(t.TempDir(), "repo_link"))
	for _, prereg := range []string{f.prereg, nested, filepath.Join(link, "research", "prereg", "prereg.md")} {
		if rc := f.withPrereg(prereg).court("H_WP6_DEFAULT"); rc != 3 {
			t.Fatalf("--prereg=%s lives in research/prereg and must be judged, got exit %d", prereg, rc)
		}
	}
	rows, err := forward.ReadTrials(f.canonical)
	if err != nil || len(rows) != 3 {
		t.Fatalf("every run must be counted in research/prereg/trials.jsonl: rows=%+v err=%v", rows, err)
	}
	wp6AssertAbsent(t, filepath.Join("data", "trials.jsonl"))
	wp6AssertAbsent(t, filepath.Join(filepath.Dir(nested), "trials.jsonl"))
}

func TestWP6CourtHasNoTrialLogFlag(t *testing.T) {
	f := wp6NewCourtFixture(t)
	for _, path := range []string{f.canonical, filepath.Join(f.dir, "side.jsonl")} {
		if rc := f.court("H_WP6_OLD_FLAG", "--trial-log="+path); rc != 2 {
			t.Fatalf("court must not accept --trial-log=%s, got exit %d", path, rc)
		}
		wp6AssertAbsent(t, path)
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

func TestWP6CourtScratchTuningNeverPassesAndNeverCounts(t *testing.T) {
	f := wp6NewCourtFixture(t)
	side := filepath.Join(f.dir, "side.jsonl")
	for i := 0; i < 8; i++ {
		if rc := f.court("H_TUNE", "--scratch-trial-log="+side); rc != exitUncountedPass && rc != 1 {
			t.Fatalf("scratch tuning run %d must exit %d or 1, never as a counted pass, got %d", i, exitUncountedPass, rc)
		}
	}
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
	if rc := f.court("H_WP6_UNLOCK", "--holdout-stream="+f.hold, "--unlock-holdout", "--scratch-trial-log="+side); rc != 2 {
		t.Fatalf("--unlock-holdout on a scratch log must exit 2, got %d", rc)
	}
	wp6AssertAbsent(t, side)
	if rc := f.court("H_WP6_UNLOCK", "--holdout-stream="+f.hold, "--unlock-holdout", "--receipt-out="+filepath.Join(f.dir, "proven.json")); rc != 0 {
		t.Fatalf("unlock on the canonical log must reach PROVEN_VALID, got %d", rc)
	}
	other := filepath.Join(f.dir, "other.jsonl")
	if rc := f.court("H_WP6_UNLOCK_AGAIN", "--holdout-stream="+f.hold, "--unlock-holdout", "--scratch-trial-log="+other); rc != 2 {
		t.Fatalf("re-unlocking the same holdout through a fresh log must be refused, got %d", rc)
	}
	wp6AssertAbsent(t, other)
	copied := f.withPrereg(copyTestFile(t, f.prereg, filepath.Join(t.TempDir(), "prereg.md")))
	if rc := copied.court("H_WP6_UNLOCK_COPY", "--holdout-stream="+f.hold, "--unlock-holdout"); rc != 2 {
		t.Fatalf("re-unlocking the same holdout through a copied prereg must be refused, got %d", rc)
	}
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
	wp6AssertAbsent(t, filepath.Join("data", "trials.jsonl"))
	side := filepath.Join(f.dir, "scratch.jsonl")
	if rc := f.court("H_WP6_LEGACY", "--scratch-trial-log="+side); rc != exitUncountedPass {
		t.Fatalf("a hypothesis recorded in the legacy canonical log may only restart as an uncounted scratch run, got %d", rc)
	}
	if !bytes.Equal(wp6FileBytes(t, f.canonical), legacy) {
		t.Fatalf("legacy canonical log must stay byte-identical")
	}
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

func TestWP6CourtReceiptAnchorsTheCanonicalLog(t *testing.T) {
	f := wp6NewCourtFixture(t)
	canonReceipt := filepath.Join(f.dir, "canonical_receipt.json")
	f.court("H_WP6_CANON_FLAG", "--receipt-out="+canonReceipt)
	if !wp6ReceiptCanonical(t, canonReceipt) {
		t.Fatalf("a run counted in research/prereg/trials.jsonl must anchor canonical=true")
	}
}
