package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/forward"
)

type wp6CourtFixture struct {
	dir, prereg, dev, hold, canonical string
	env                               courtEnv
}

type wp6TestSigner struct {
	keyID string
	pub   []byte
	priv  ed25519.PrivateKey
}

func (s *wp6TestSigner) KeyID() string                   { return s.keyID }
func (s *wp6TestSigner) PublicKey() []byte               { return append([]byte(nil), s.pub...) }
func (s *wp6TestSigner) Sign(msg []byte) ([]byte, error) { return ed25519.Sign(s.priv, msg), nil }

func wp6ZeroCheckpoint() *forward.TrialLogCheckpoint {
	return &forward.TrialLogCheckpoint{
		PrefixBytes:  0,
		PrefixSHA256: forward.SHA256Bytes(nil),
	}
}

func wp6TestKeyringAndSigner(t *testing.T) (forward.ReceiptSigner, *forward.Keyring) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer := &wp6TestSigner{keyID: "wp6-test-key", pub: pub, priv: priv}
	kr := &forward.Keyring{
		SchemaVersion: 2,
		Keys: []forward.KeyringEntry{{
			KeyID:        "wp6-test-key",
			PubKeyBase64: base64.StdEncoding.EncodeToString(pub),
			CreatedAt:    "2026-12-01T00:00:00Z",
		}},
	}
	return signer, kr
}

func wp6NewCourtFixture(t *testing.T) wp6CourtFixture {
	t.Helper()
	dir := courtTestRepo(t, "github.com/KimSeogyu/parangsae")
	signer, kr := wp6TestKeyringAndSigner(t)
	f := wp6CourtFixture{
		dir:       dir,
		prereg:    filepath.Join(dir, "research", "prereg", "prereg.md"),
		dev:       buildCLITenderManifest(t, filepath.Join(dir, "dev_ds"), "dev", "", "", 2024, 25),
		hold:      buildCLITenderManifest(t, filepath.Join(dir, "hold_ds"), "holdout", "2025-01-01", "2025-12-31", 2025, 10),
		canonical: filepath.Join(dir, "research", "prereg", "trials.jsonl"),
		env: courtEnv{
			checkpoint: wp6ZeroCheckpoint(),
			keyring:    kr,
			signer:     signer,
		},
	}
	if err := os.WriteFile(f.prereg, []byte("# Frozen WP6 Canonical Trial Log Prereg\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	return f
}

func (f wp6CourtFixture) withPrereg(prereg string) wp6CourtFixture {
	f.prereg = prereg
	return f
}

func (f wp6CourtFixture) court(hyp string, extra ...string) int {
	args := []string{
		"--strategy=tender",
		"--asset-class=KRX_EQUITY",
		"--hypothesis=" + hyp,
		"--prereg=" + f.prereg,
		"--dev-manifest=" + f.dev,
		"--initial-capital=KRW:100000000",
		"--reporting-currency=KRW",
	}
	return runCourtCLIWithEnv(append(args, extra...), f.env)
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
	tlog, err := forward.ReadTrialLog(f.canonical)
	if err != nil || len(tlog.TrialsV2) != 3 {
		t.Fatalf("every run must be counted in research/prereg/trials.jsonl: rows=%d err=%v", len(tlog.TrialsV2), err)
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
	var v forward.SignedReceiptV2
	if err := json.Unmarshal(wp6FileBytes(t, receipt), &v); err != nil {
		t.Fatal(err)
	}
	return v.Payload.CumulativeTrialsM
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
	if rc := f.court("H_TUNE", "--holdout-manifest="+f.hold, "--holdout-start=2025-01-01", "--holdout-end=2025-12-31", "--unlock-holdout", "--receipt-out="+rcpt); rc != 0 {
		t.Fatalf("unlock exit=%d, want 0", rc)
	}
	tlog, err := forward.ReadTrialLog(f.canonical)
	if err != nil || len(tlog.TrialsV2) != 4 {
		t.Fatalf("every court run must land in canonical log: rows=%d err=%v", len(tlog.TrialsV2), err)
	}
	if m := wp6ReceiptM(t, rcpt); m != 4 {
		t.Fatalf("the unlock receipt must count all 4 canonical trials as M, got M=%d", m)
	}
}

func TestWP6CourtHoldoutUnlockOnlyOnCanonicalLog(t *testing.T) {
	f := wp6NewCourtFixture(t)
	side := filepath.Join(f.dir, "side.jsonl")
	if rc := f.court("H_WP6_UNLOCK", "--holdout-manifest="+f.hold, "--holdout-start=2025-01-01", "--holdout-end=2025-12-31", "--unlock-holdout", "--scratch-trial-log="+side); rc != 2 {
		t.Fatalf("--unlock-holdout on a scratch log must exit 2, got %d", rc)
	}
	wp6AssertAbsent(t, side)
	if rc := f.court("H_WP6_UNLOCK", "--holdout-manifest="+f.hold, "--holdout-start=2025-01-01", "--holdout-end=2025-12-31", "--unlock-holdout", "--receipt-out="+filepath.Join(f.dir, "proven.json")); rc != 0 {
		t.Fatalf("unlock on the canonical log must reach PROVEN_VALID, got %d", rc)
	}
	other := filepath.Join(f.dir, "other.jsonl")
	if rc := f.court("H_WP6_UNLOCK_AGAIN", "--holdout-manifest="+f.hold, "--unlock-holdout", "--scratch-trial-log="+other); rc != 2 {
		t.Fatalf("re-unlocking the same holdout through a fresh log must be refused, got %d", rc)
	}
	wp6AssertAbsent(t, other)
	copied := f.withPrereg(copyTestFile(t, f.prereg, filepath.Join(t.TempDir(), "prereg.md")))
	if rc := copied.court("H_WP6_UNLOCK_COPY", "--holdout-manifest="+f.hold, "--unlock-holdout"); rc != 2 {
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
	var v forward.SignedReceiptV2
	if err := json.Unmarshal(wp6FileBytes(t, receipt), &v); err != nil {
		t.Fatal(err)
	}
	if v.Payload.TrialLogAnchor == nil {
		t.Fatalf("receipt %s lacks payload.trial_log_anchor", receipt)
	}
	return v.Payload.TrialLogAnchor.Canonical
}

func TestWP6CourtReceiptAnchorsTheCanonicalLog(t *testing.T) {
	f := wp6NewCourtFixture(t)
	canonReceipt := filepath.Join(f.dir, "canonical_receipt.json")
	f.court("H_WP6_CANON_FLAG", "--receipt-out="+canonReceipt)
	if !wp6ReceiptCanonical(t, canonReceipt) {
		t.Fatalf("a run counted in research/prereg/trials.jsonl must anchor canonical=true")
	}
}
