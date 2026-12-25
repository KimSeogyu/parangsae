package main

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/KimSeogyu/parangsae"
	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/forward"
)

const exitUncountedPass = 4

func courtTestRepo(t *testing.T, module string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "research", "prereg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module "+module+"\n\ngo 1.27\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func copyTestFile(t *testing.T, src, dst string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, wp6FileBytes(t, src), 0o600); err != nil {
		t.Fatal(err)
	}
	return dst
}

func symlinkTo(t *testing.T, target, link string) string {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return link
}

func (f wp6CourtFixture) withoutStream() wp6CourtFixture {
	f.dev = filepath.Join(f.dir, "no_such_manifest.json")
	return f
}

func requireScratchRunJudged(t *testing.T, f wp6CourtFixture) {
	t.Helper()
	if rc := f.court("H_SCRATCH_WORKS", "--scratch-trial-log="+filepath.Join(t.TempDir(), "scratch.jsonl")); rc != exitUncountedPass {
		t.Fatalf("setup: a scratch run that passes the dev gates must exit %d, got %d", exitUncountedPass, rc)
	}
}

func wp6SpecDirWithKRXTakerFee(t *testing.T, feeBps int64) string {
	t.Helper()
	srcDir := resolveCourtSpecDir("spec/markets", false)
	st, statErr := os.Stat(srcDir)
	onDisk := statErr == nil && st.IsDir()
	var emb fs.FS
	if !onDisk {
		var err error
		emb, err = parangsae.EmbeddedMarketsFS()
		if err != nil {
			t.Fatal(err)
		}
	}
	dstDir := t.TempDir()
	for _, name := range []string{"venues.json", "instruments.json", "listings.json"} {
		var raw []byte
		if onDisk {
			raw = wp6FileBytes(t, filepath.Join(srcDir, name))
		} else {
			var err error
			raw, err = fs.ReadFile(emb, name)
			if err != nil {
				t.Fatal(err)
			}
		}
		if name == "listings.json" {
			updated := bytes.ReplaceAll(raw, []byte(`"taker_fee_bps": 2`), []byte(`"taker_fee_bps": `+int64String(feeBps)))
			if bytes.Equal(updated, raw) {
				t.Fatalf("failed to rewrite KRX taker_fee_bps in listings.json")
			}
			raw = updated
		}
		if err := os.WriteFile(filepath.Join(dstDir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dstDir
}

func int64String(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [32]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

func verifyCourtReceiptWithLog(t *testing.T, f wp6CourtFixture, receiptPath, logPath string) (bool, string) {
	t.Helper()
	raw := wp6FileBytes(t, receiptPath)
	canon, err := court.CanonicalTrialLog(f.prereg)
	if err != nil {
		return false, err.Error()
	}
	if filepath.Clean(canon.Path()) != filepath.Clean(logPath) {
		return false, "trial log is not the canonical log of this repository"
	}
	stratSHA, _ := strategyCodeSHA256("kr_tender_exchange_v1")
	v, err := forward.NewReceiptVerifier(*f.env.keyring, *f.env.checkpoint)
	if err != nil {
		return false, err.Error()
	}
	_, vErr := v.Verify(raw, forward.ExpectedCodeVersions{Court: forward.CourtCodeVersion, Strategy: stratSHA}, logPath)
	if vErr != nil {
		return false, vErr.Error()
	}
	return true, ""
}

func TestCourtRefusesAPreregOutsideTheRepositoryPreregDirectory(t *testing.T) {
	f := wp6NewCourtFixture(t)
	if rc := f.court("H_COUNTED"); rc != 3 {
		t.Fatalf("setup: the counted run must exit 3, got %d", rc)
	}
	before := wp6FileBytes(t, f.canonical)
	outside := t.TempDir()
	foreign := courtTestRepo(t, "parangsae-tools")
	inside := filepath.Dir(f.prereg)
	for name, prereg := range map[string]string{
		"copied_to_a_plain_directory":       copyTestFile(t, f.prereg, filepath.Join(outside, "prereg.md")),
		"copied_elsewhere_in_the_repo":      copyTestFile(t, f.prereg, filepath.Join(f.dir, "research", "notes", "prereg.md")),
		"copied_to_a_sibling_prefix":        copyTestFile(t, f.prereg, filepath.Join(f.dir, "research", "prereg-copy", "prereg.md")),
		"copied_to_another_module":          copyTestFile(t, f.prereg, filepath.Join(foreign, "research", "prereg", "prereg.md")),
		"link_inside_pointing_outside":      symlinkTo(t, filepath.Join(outside, "prereg.md"), filepath.Join(inside, "linked.md")),
		"parent_of_a_link_pointing_outside": symlinkTo(t, filepath.Join(outside, "sub"), filepath.Join(inside, "sub")) + "/../prereg.md",
		"missing":                           filepath.Join(inside, "no_such_prereg.md"),
	} {
		if name == "parent_of_a_link_pointing_outside" {
			if err := os.Mkdir(filepath.Join(outside, "sub"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		receipt := filepath.Join(t.TempDir(), "receipt.json")
		if rc := f.withPrereg(prereg).withoutStream().court("H_COUNTED", "--receipt-out="+receipt); rc != 2 {
			t.Errorf("%s: a prereg outside <root>/research/prereg must exit 2 before any manifest is read, got %d", name, rc)
		}
		wp6AssertAbsent(t, receipt)
		if name != "missing" && filepath.Dir(prereg) != inside {
			wp6AssertAbsent(t, filepath.Join(filepath.Dir(prereg), "trials.jsonl"))
		}
	}
	if !bytes.Equal(before, wp6FileBytes(t, f.canonical)) {
		t.Fatal("a refused prereg must not touch the canonical log")
	}
}

func TestCourtRefusesACanonicalLogThatIsASymlink(t *testing.T) {
	f := wp6NewCourtFixture(t)
	elsewhere := filepath.Join(t.TempDir(), "fresh.jsonl")
	symlinkTo(t, elsewhere, f.canonical)
	if rc := f.withoutStream().court("H_LINKED_LOG"); rc != 2 {
		t.Errorf("a dangling symlink in place of the canonical log must exit 2, got %d", rc)
	}
	wp6AssertAbsent(t, elsewhere)
	if err := os.WriteFile(elsewhere, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := f.court("H_LINKED_LOG"); rc != 2 {
		t.Errorf("a symlink in place of the canonical log must exit 2, got %d", rc)
	}
	if got := wp6FileBytes(t, elsewhere); len(got) != 0 {
		t.Fatalf("a refused run must not write through the link, got %s", got)
	}
}

func TestCourtScratchRunIsNeitherCountedNorAPass(t *testing.T) {
	f := wp6NewCourtFixture(t)
	outside := f.withPrereg(copyTestFile(t, f.prereg, filepath.Join(t.TempDir(), "prereg.md")))
	scratch := filepath.Join(t.TempDir(), "new", "scratch.jsonl")
	receipt := filepath.Join(f.dir, "scratch.json")
	if rc := outside.court("H_SCRATCH", "--scratch-trial-log="+scratch, "--receipt-out="+receipt); rc != exitUncountedPass {
		t.Fatalf("a scratch run that passes the dev gates must exit %d, not the DEV_PASS code, got %d", exitUncountedPass, rc)
	}
	var v forward.SignedReceiptV2
	if err := json.Unmarshal(wp6FileBytes(t, receipt), &v); err != nil {
		t.Fatal(err)
	}
	if v.Payload.VerdictStatus != "UNCOUNTED_PASS" || wp6ReceiptCanonical(t, receipt) {
		t.Fatalf("a scratch receipt must say UNCOUNTED_PASS and canonical=false, got status=%s canonical=%v", v.Payload.VerdictStatus, wp6ReceiptCanonical(t, receipt))
	}
	if rc := outside.court("H_SCRATCH", "--scratch-trial-log="+scratch, "--spec-dir="+wp6SpecDirWithKRXTakerFee(t, 2_000)); rc != 1 {
		t.Fatalf("a scratch run that fails P3 must stay REFUTED (exit 1), got %d", rc)
	}
	tlog, err := forward.ReadTrialLog(scratch)
	if err != nil || len(tlog.TrialsV2) != 2 {
		t.Fatalf("both scratch runs must land in the scratch log: rows=%d err=%v", len(tlog.TrialsV2), err)
	}
	wp6AssertAbsent(t, f.canonical)
}

func TestCourtRefusesAScratchLogThatNamesTheCanonicalLog(t *testing.T) {
	f := wp6NewCourtFixture(t)
	if rc := f.court("H_COUNTED"); rc != 3 {
		t.Fatalf("setup: the counted run must exit 3, got %d", rc)
	}
	requireScratchRunJudged(t, f)
	before := wp6FileBytes(t, f.canonical)
	links := t.TempDir()
	hardLinked := copyTestFile(t, f.canonical, filepath.Join(courtTestRepo(t, "github.com/KimSeogyu/parangsae"), "research", "prereg", "trials.jsonl"))
	hardLink := filepath.Join(links, "hard.jsonl")
	if err := os.Link(hardLinked, hardLink); err != nil {
		t.Fatal(err)
	}
	fresh := courtTestRepo(t, "github.com/KimSeogyu/parangsae")
	freshLog := filepath.Join(fresh, "research", "prereg", "trials.jsonl")
	t.Chdir(filepath.Join(f.dir, "research"))
	outside := f.withPrereg(copyTestFile(t, f.prereg, filepath.Join(t.TempDir(), "prereg.md"))).withoutStream()
	for name, path := range map[string]string{
		"canonical_path":          f.canonical,
		"relative_path":           filepath.Join("prereg", "trials.jsonl"),
		"file_symlink":            symlinkTo(t, f.canonical, filepath.Join(links, "file.jsonl")),
		"directory_symlink":       filepath.Join(symlinkTo(t, filepath.Dir(f.canonical), filepath.Join(links, "dir")), "trials.jsonl"),
		"hard_link":               hardLink,
		"not_yet_created":         freshLog,
		"dangling_symlink_to_it":  symlinkTo(t, freshLog, filepath.Join(links, "dangling.jsonl")),
		"dangling_symlink_slash":  symlinkTo(t, freshLog, filepath.Join(links, "dangling_slash.jsonl")) + "/",
		"parent_of_a_nested_link": symlinkTo(t, filepath.Join(f.dir, "research", "prereg"), filepath.Join(links, "nested")) + "/../prereg/trials.jsonl",
		"trailing_space":          f.canonical + " ",
		"trailing_newline":        f.canonical + "\n",
		"hard_link_and_space":     hardLink + " ",
		"file_link_past_missing":  links + "/no_such_dir/../file.jsonl",
		"dir_link_past_missing":   links + "/no_such_dir/../dir/trials.jsonl",
		"upper_case_file":         filepath.Join(fresh, "research", "prereg", "TRIALS.JSONL"),
		"mixed_case_directories":  filepath.Join(fresh, "Research", "Prereg", "Trials.jsonl"),
		"beside_it":               filepath.Join(f.dir, "research", "prereg", "scratch.jsonl"),
		"blank":                   "  ",
		"empty":                   "",
	} {
		if rc := outside.court("H_ALIAS", "--scratch-trial-log="+path); rc != 2 {
			t.Errorf("%s: a scratch log that names the canonical log must exit 2, got %d", name, rc)
		}
	}
	if !bytes.Equal(before, wp6FileBytes(t, f.canonical)) || !bytes.Equal(before, wp6FileBytes(t, hardLinked)) {
		t.Fatal("a refused scratch run must not touch the canonical log")
	}
	wp6AssertAbsent(t, freshLog)
}

func TestCourtScratchRunCannotUnlockTheHoldout(t *testing.T) {
	f := wp6NewCourtFixture(t)
	requireScratchRunJudged(t, f)
	scratch := filepath.Join(t.TempDir(), "scratch.jsonl")
	receipt := filepath.Join(f.dir, "scratch_unlock.json")
	if rc := f.withoutStream().court("H_SCRATCH_UNLOCK", "--holdout-manifest="+f.hold, "--unlock-holdout", "--scratch-trial-log="+scratch, "--receipt-out="+receipt); rc != 2 {
		t.Fatalf("--unlock-holdout with --scratch-trial-log must exit 2 before any manifest is read, got %d", rc)
	}
	wp6AssertAbsent(t, scratch)
	wp6AssertAbsent(t, receipt)
	wp6AssertAbsent(t, f.canonical)
}

func TestReceiptVerifierAcceptsOnlyTheCanonicalLogOfARepository(t *testing.T) {
	f := wp6NewCourtFixture(t)
	receipt := filepath.Join(f.dir, "proven.json")
	if rc := f.court("H_LIVE_LOG", "--holdout-manifest="+f.hold, "--holdout-start=2025-01-01", "--holdout-end=2025-12-31", "--unlock-holdout", "--receipt-out="+receipt); rc != 0 {
		t.Fatalf("setup: expected PROVEN_VALID unlock, got exit %d", rc)
	}
	if ok, logs := verifyCourtReceiptWithLog(t, f, receipt, f.canonical); !ok {
		t.Fatalf("verifier must accept the receipt with the canonical log: %s", logs)
	}
	foreign := courtTestRepo(t, "parangsae-tools")
	for name, sibling := range map[string]string{
		"beside_the_canonical_log": filepath.Join(filepath.Dir(f.canonical), "forged.jsonl"),
		"outside_any_repository":   filepath.Join(t.TempDir(), "trials.jsonl"),
		"elsewhere_in_the_repo":    filepath.Join(f.dir, "data", "trials.jsonl"),
		"in_another_module":        filepath.Join(foreign, "research", "prereg", "trials.jsonl"),
	} {
		copyTestFile(t, f.canonical, sibling)
		if ok, logs := verifyCourtReceiptWithLog(t, f, receipt, sibling); ok || !bytes.Contains([]byte(logs), []byte("canonical")) {
			t.Errorf("%s: a forged sibling log must be refused as not canonical, accepted=%v logs=%s", name, ok, logs)
		}
	}
}

func TestReceiptVerifierRefusesACanonicalLogSwappedForALink(t *testing.T) {
	for name, swap := range map[string]func(t *testing.T, f wp6CourtFixture){
		"file_outside_the_repo": func(t *testing.T, f wp6CourtFixture) {
			moved := filepath.Join(t.TempDir(), "moved.jsonl")
			if err := os.Rename(f.canonical, moved); err != nil {
				t.Fatal(err)
			}
			symlinkTo(t, moved, f.canonical)
		},
		"directory_inside_the_repo": func(t *testing.T, f wp6CourtFixture) {
			moved := filepath.Join(f.dir, "moved")
			if err := os.Rename(filepath.Dir(f.canonical), moved); err != nil {
				t.Fatal(err)
			}
			symlinkTo(t, moved, filepath.Dir(f.canonical))
		},
	} {
		f := wp6NewCourtFixture(t)
		receipt := filepath.Join(f.dir, "proven.json")
		if rc := f.court("H_LIVE_SWAP", "--holdout-manifest="+f.hold, "--holdout-start=2025-01-01", "--holdout-end=2025-12-31", "--unlock-holdout", "--receipt-out="+receipt); rc != 0 {
			t.Fatalf("setup: expected PROVEN_VALID unlock, got exit %d", rc)
		}
		swap(t, f)
		for _, path := range []string{f.canonical, f.dir + "/no_such_dir/../research/prereg/trials.jsonl"} {
			if ok, logs := verifyCourtReceiptWithLog(t, f, receipt, path); ok {
				t.Errorf("%s: verifier accepted %s although the canonical log is a link: %s", name, path, logs)
			}
		}
	}
}

func TestReceiptVerifierRefusesAScratchReceiptEvenWhenEdited(t *testing.T) {
	f := wp6NewCourtFixture(t)
	scratch := filepath.Join(t.TempDir(), "scratch.jsonl")
	receipt := filepath.Join(f.dir, "scratch.json")
	if rc := f.court("H_SCRATCH_LIVE", "--scratch-trial-log="+scratch, "--receipt-out="+receipt); rc != exitUncountedPass {
		t.Fatalf("setup: expected a passing scratch run, got exit %d", rc)
	}
	if rc := f.court("H_SCRATCH_LIVE"); rc != 3 {
		t.Fatalf("setup: expected the counted run to exit 3, got %d", rc)
	}
	raw := wp6FileBytes(t, receipt)
	raw = bytes.Replace(raw, []byte(`"canonical": false`), []byte(`"canonical": true`), 1)
	raw = bytes.Replace(raw, []byte(`"verdict_status": "UNCOUNTED_PASS"`), []byte(`"verdict_status": "PROVEN_VALID"`), 1)
	edited := filepath.Join(f.dir, "edited.json")
	if err := os.WriteFile(edited, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if !wp6ReceiptCanonical(t, edited) {
		t.Fatal("setup: the edited receipt must claim canonical=true")
	}
	for name, c := range map[string]struct{ receipt, log string }{
		"scratch_receipt_scratch_log":   {receipt, scratch},
		"scratch_receipt_canonical_log": {receipt, f.canonical},
		"edited_receipt_scratch_log":    {edited, scratch},
		"edited_receipt_canonical_log":  {edited, f.canonical},
	} {
		if ok, _ := verifyCourtReceiptWithLog(t, f, c.receipt, c.log); ok {
			t.Errorf("%s: verifier accepted an unverified/edited scratch receipt", name)
		}
	}
}
