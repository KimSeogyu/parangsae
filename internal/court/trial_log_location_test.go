package court

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"parangsae/internal/engine"
	"parangsae/internal/forward"
)

func canonicalTestLog(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "research", "prereg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module parangsae\n\ngo 1.27\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, "research", "prereg", "trials.jsonl")
}

func locatedRequest(logPath string) TrialRequest {
	return TrialRequest{
		HypothesisID:    "H_LOG_LOCATION",
		PreregSHA256:    strings.Repeat("a", 64),
		DataSHA256:      strings.Repeat("d", 64),
		TrialLogPath:    logPath,
		Stream:          buildSyntheticEdgeStream(2024),
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          defaultCourtTestConfig(),
	}
}

func TestJudgeRefusesToUnlockTheHoldoutOnAScratchLog(t *testing.T) {
	canonical := canonicalTestLog(t)
	for name, logPath := range map[string]string{
		"outside_any_repository":   filepath.Join(t.TempDir(), "trials.jsonl"),
		"beside_the_canonical_log": filepath.Join(filepath.Dir(canonical), "side.jsonl"),
	} {
		req := locatedRequest(logPath)
		req.UnlockHoldout = true
		req.HoldoutStream = buildSyntheticEdgeStream(2025)
		if _, err := Judge(req); err == nil || !strings.Contains(err.Error(), "canonical") {
			t.Errorf("%s: Judge must refuse to open the holdout, got %v", name, err)
		}
		if _, err := os.Stat(logPath); !os.IsNotExist(err) {
			t.Errorf("%s: a refused unlock must not write a trial (err=%v)", name, err)
		}
	}
}

func TestJudgeReportsADevPassOnlyForARunCountedInTheCanonicalLog(t *testing.T) {
	scratchPath := filepath.Join(t.TempDir(), "trials.jsonl")
	unlogged := locatedRequest("")
	unlogged.CumulativeTrialsM = 1
	for name, c := range map[string]struct {
		req       TrialRequest
		status    string
		canonical bool
	}{
		"canonical": {locatedRequest(canonicalTestLog(t)), "DEV_PASS", true},
		"scratch":   {locatedRequest(scratchPath), "UNCOUNTED_PASS", false},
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
	if rows, err := forward.ReadTrials(scratchPath); err != nil || len(rows) != 1 {
		t.Fatalf("the scratch run must be recorded in the scratch log: rows=%d err=%v", len(rows), err)
	}
}
