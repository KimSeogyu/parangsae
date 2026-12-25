package court

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/forward"
)

func canonicalTestLog(t *testing.T) TrialLog {
	t.Helper()
	root := t.TempDir()
	prereg := filepath.Join(root, "research", "prereg", "prereg.md")
	if err := os.MkdirAll(filepath.Dir(prereg), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(root, "go.mod"): "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n",
		prereg:                        "# prereg\n",
		filepath.Join(filepath.Dir(prereg), "trials.jsonl"): "",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	trialLog, err := CanonicalTrialLog(prereg)
	if err != nil {
		t.Fatal(err)
	}
	return trialLog
}

func scratchTestLog(t *testing.T, path string) TrialLog {
	t.Helper()
	trialLog, err := ScratchTrialLog(path)
	if err != nil {
		t.Fatal(err)
	}
	return trialLog
}

func locatedRequest(t *testing.T, trialLog TrialLog) TrialRequest {
	t.Helper()
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	holdFacts, holdMeta := buildSyntheticEdgeDataset(t, 2025, "holdout")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	fac.addDataset("hold.manifest.json", holdFacts, holdMeta)
	req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	req.HypothesisID = "H_LOG_LOCATION"
	req.TrialLog = trialLog
	if trialLog.canonical {
		req.PreregPath = preregPathFor(trialLog)
		req.PreregSHA256 = ""
	} else {
		req.PreregSHA256 = strings.Repeat("a", 64)
	}
	return req
}

func TestJudgeRefusesToUnlockTheHoldoutOnAScratchLog(t *testing.T) {
	scratch := scratchTestLog(t, filepath.Join(t.TempDir(), "trials.jsonl"))
	signer, kr := testKeyringAndSigner(t)
	req := locatedRequest(t, scratch)
	req.UnlockHoldout = true
	req.HoldoutManifestPath = "hold.manifest.json"
	req.HoldoutStart = "2025-01-01"
	req.HoldoutEnd = "2025-12-31"
	req.ReceiptSigner = signer
	req.ReceiptKeyring = &kr
	if _, err := Judge(context.Background(), req); !errors.Is(err, ErrTrialLogNotCanonical) {
		t.Errorf("Judge must refuse to open the holdout, got %v", err)
	}
	if _, err := os.Stat(scratch.path); !os.IsNotExist(err) {
		t.Errorf("a refused unlock must not write a trial (err=%v)", err)
	}
}

func TestScratchTrialLogRefusesAFileBesideTheCanonicalLog(t *testing.T) {
	canonical := canonicalTestLog(t)
	if _, err := ScratchTrialLog(filepath.Join(filepath.Dir(canonical.path), "side.jsonl")); !errors.Is(err, ErrScratchLogNotSeparate) {
		t.Errorf("a scratch log must stay out of research/prereg, got %v", err)
	}
}

func TestJudgeRefusesAScratchLogThatBecameTheCanonicalLogAfterItWasResolved(t *testing.T) {
	canonical := canonicalTestLog(t)
	if _, err := Judge(context.Background(), locatedRequest(t, canonical)); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(canonical.path)
	if err != nil {
		t.Fatal(err)
	}
	for name, link := range map[string]func(target, path string) error{"symlink": os.Symlink, "hard_link": os.Link} {
		scratch := scratchTestLog(t, filepath.Join(t.TempDir(), "scratch.jsonl"))
		if err := link(canonical.path, scratch.path); err != nil {
			t.Fatal(err)
		}
		if _, err := Judge(context.Background(), locatedRequest(t, scratch)); !errors.Is(err, ErrScratchLogNotSeparate) {
			t.Errorf("%s: Judge must refuse the scratch run, got %v", name, err)
		}
	}
	after, err := os.ReadFile(canonical.path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("a refused scratch run must not extend the canonical log (err=%v)", err)
	}
}

func TestJudgeReportsADevPassOnlyForARunCountedInTheCanonicalLog(t *testing.T) {
	scratch := scratchTestLog(t, filepath.Join(t.TempDir(), "trials.jsonl"))
	unlogged := locatedRequest(t, TrialLog{})
	for name, c := range map[string]struct {
		req       TrialRequest
		status    string
		canonical bool
	}{
		"canonical": {locatedRequest(t, canonicalTestLog(t)), "DEV_PASS", true},
		"scratch":   {locatedRequest(t, scratch), "UNCOUNTED_PASS", false},
		"unlogged":  {unlogged, "UNCOUNTED_PASS", false},
	} {
		v, err := Judge(context.Background(), c.req)
		if err != nil {
			t.Fatal(err)
		}
		canonical := v.Receipt.Payload.TrialLogAnchor != nil && v.Receipt.Payload.TrialLogAnchor.Canonical
		if v.Status != c.status || canonical != c.canonical {
			t.Errorf("%s: status=%s canonical=%v, want %s and %v", name, v.Status, canonical, c.status, c.canonical)
		}
	}
	if log, err := forward.ReadTrialLog(scratch.path); err != nil || len(log.TrialsV2) != 1 {
		t.Fatalf("the scratch run must be recorded in the scratch log: rows=%d err=%v", len(log.TrialsV2), err)
	}
}

func TestCanonicalCheckpointZeroAllowsMissingFileButRefusesNonZeroOrSymlink(t *testing.T) {
	trialLog := canonicalTestLog(t)
	if err := os.Remove(trialLog.path); err != nil {
		t.Fatal(err)
	}

	req := locatedRequest(t, trialLog)
	req.TrialLogCheckpoint = zeroPrefixCheckpoint()
	v, err := Judge(context.Background(), req)
	if err != nil {
		t.Fatalf("canonical run with zero checkpoint and missing trials.jsonl must succeed, got %v", err)
	}
	if v.Status != StatusDevPass {
		t.Fatalf("expected DEV_PASS, got %s", v.Status)
	}

	fresh := canonicalTestLog(t)
	if err := os.Remove(fresh.path); err != nil {
		t.Fatal(err)
	}
	for name, cp := range map[string]*forward.TrialLogCheckpoint{
		"nil default checkpoint": nil,
		"non-zero prefix bytes": {
			PrefixBytes:  5,
			PrefixSHA256: forward.SHA256Bytes([]byte("hello")),
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := locatedRequest(t, fresh)
			r.TrialLogCheckpoint = cp
			if _, err := Judge(context.Background(), r); !errors.Is(err, forward.ErrCheckpointMismatch) {
				t.Fatalf("missing trials.jsonl with %s must fail with ErrCheckpointMismatch, got %v", name, err)
			}
		})
	}

	symlinkLog := canonicalTestLog(t)
	if err := os.Remove(symlinkLog.path); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target.jsonl")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, symlinkLog.path); err != nil {
		t.Fatal(err)
	}
	if err := verifyCanonicalCheckpoint(zeroPrefixCheckpoint(), symlinkLog.path); !errors.Is(err, forward.ErrCheckpointMismatch) {
		t.Fatalf("symlink at trials.jsonl must fail closed with ErrCheckpointMismatch, got %v", err)
	}
}
