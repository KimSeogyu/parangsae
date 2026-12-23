package court

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/engine"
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

func locatedRequest(trialLog TrialLog) TrialRequest {
	return TrialRequest{
		HypothesisID:    "H_LOG_LOCATION",
		PreregSHA256:    strings.Repeat("a", 64),
		DataSHA256:      strings.Repeat("d", 64),
		TrialLog:        trialLog,
		Stream:          buildSyntheticEdgeStream(2024),
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          defaultCourtTestConfig(),
	}
}

func TestJudgeRefusesToUnlockTheHoldoutOnAScratchLog(t *testing.T) {
	scratch := scratchTestLog(t, filepath.Join(t.TempDir(), "trials.jsonl"))
	req := locatedRequest(scratch)
	req.UnlockHoldout = true
	req.HoldoutStream = buildSyntheticEdgeStream(2025)
	if _, err := Judge(req); !errors.Is(err, ErrTrialLogNotCanonical) {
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
	if _, err := Judge(locatedRequest(canonical)); err != nil {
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
		if _, err := Judge(locatedRequest(scratch)); !errors.Is(err, ErrScratchLogNotSeparate) {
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
	unlogged := locatedRequest(TrialLog{})
	unlogged.CumulativeTrialsM = 1
	for name, c := range map[string]struct {
		req       TrialRequest
		status    string
		canonical bool
	}{
		"canonical": {locatedRequest(canonicalTestLog(t)), "DEV_PASS", true},
		"scratch":   {locatedRequest(scratch), "UNCOUNTED_PASS", false},
		"unlogged":  {unlogged, "UNCOUNTED_PASS", false},
	} {
		v, err := Judge(c.req)
		if err != nil {
			t.Fatal(err)
		}
		canonical := v.Provenance.TrialLog != nil && v.Provenance.TrialLog.Canonical
		if string(v.Status) != c.status || canonical != c.canonical {
			t.Errorf("%s: status=%s canonical=%v, want %s and %v", name, v.Status, canonical, c.status, c.canonical)
		}
	}
	if rows, err := forward.ReadTrials(scratch.path); err != nil || len(rows) != 1 {
		t.Fatalf("the scratch run must be recorded in the scratch log: rows=%d err=%v", len(rows), err)
	}
}
