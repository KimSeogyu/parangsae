package court

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func TestWP6ReceiptRecordsManifestCodeVersionCostModelAndTrialAnchor(t *testing.T) {
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)

	trialLog := scratchTestLog(t, filepath.Join(t.TempDir(), "scratch_trials.jsonl"))
	signer, kr := testKeyringAndSigner(t)
	req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	req.HypothesisID = "H_WP6_PROV"
	req.TrialLog = trialLog
	req.ReceiptSigner = signer
	req.ReceiptKeyring = &kr
	req.Now = func() time.Time { return time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC) }
	req.StrategyFactory = func() runtime.Strategy { return &multiTradeStrat{} }

	v, err := Judge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := MarshalVerdictJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	payload := m["payload"].(map[string]any)
	for _, field := range []string{
		"dev_manifest_sha256",
		"court_code_version",
		"strategy_code_sha256",
		"universe_spec_sha256",
		"cost_model",
		"trial_log_anchor",
	} {
		if _, ok := payload[field]; !ok {
			t.Fatalf("receipt payload missing %q", field)
		}
	}
	anchor := payload["trial_log_anchor"].(map[string]any)
	if _, hasPath := anchor["path"]; hasPath {
		t.Fatalf("trial_log_anchor must not include filesystem path: %v", anchor)
	}
	if canonical, ok := anchor["canonical"].(bool); !ok || canonical {
		t.Fatalf("scratch anchor canonical = %v, want false", anchor["canonical"])
	}
	if seq, ok := anchor["trial_seq"].(float64); !ok || int(seq) != 1 {
		t.Fatalf("scratch anchor trial_seq = %v, want 1", anchor["trial_seq"])
	}

	parsed, err := forward.ReadTrialLog(trialLog.path)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.TrialsV2) != 1 || parsed.TrialsV2[0].RecordSHA256 != anchor["record_sha256"] {
		t.Fatalf("anchor mismatch against parsed trial log: %+v", parsed.TrialsV2)
	}
}

func TestWP6ReceiptAndTrialRowChangeWhenOnlyMaxParticipationOrCapitalChanges(t *testing.T) {
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	signer, kr := testKeyringAndSigner(t)
	fixedTime := func() time.Time { return time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC) }

	runOnce := func(capAmount int64, bps int64) ([]byte, string) {
		trialLog := scratchTestLog(t, filepath.Join(t.TempDir(), "trials.jsonl"))
		req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
		req.HypothesisID = "H_WP6_DIFF"
		req.TrialLog = trialLog
		req.ReceiptSigner = signer
		req.ReceiptKeyring = &kr
		req.Now = fixedTime
		maxBps, err := fixed.NewBps(bps)
		if err != nil {
			t.Fatal(err)
		}
		req.MaxParticipationBps = maxBps
		req.InitialCapital = map[spec.Realm]map[spec.AssetID]fixed.Int128{
			krxTestRealm(): {"KRW": mustInt128(capAmount)},
		}
		v, err := Judge(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := MarshalVerdictJSON(v)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := forward.ReadTrialLog(trialLog.path)
		if err != nil {
			t.Fatal(err)
		}
		return raw, parsed.TrialsV2[0].RecordSHA256
	}

	rawA, rowA := runOnce(100_000_000, 200)
	rawB, rowB := runOnce(200_000_000, 200)
	rawC, rowC := runOnce(100_000_000, 500)
	if bytes.Equal(rawA, rawB) || rowA == rowB {
		t.Fatalf("changing InitialCapital must change both receipt and trial log record_sha256")
	}
	if bytes.Equal(rawA, rawC) || rowA == rowC {
		t.Fatalf("changing MaxParticipationBps must change both receipt and trial log record_sha256")
	}
}

func TestWP6ManifestDigestAndLocationIndependence(t *testing.T) {
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	signer, kr := testKeyringAndSigner(t)
	fixedTime := func() time.Time { return time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC) }

	runAt := func(subdir string) []byte {
		trialLog := scratchTestLog(t, filepath.Join(t.TempDir(), subdir, "trials.jsonl"))
		req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
		req.HypothesisID = "H_WP6_LOC"
		req.TrialLog = trialLog
		req.ReceiptSigner = signer
		req.ReceiptKeyring = &kr
		req.Now = fixedTime
		v, err := Judge(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := MarshalVerdictJSON(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	if !bytes.Equal(runAt("alpha"), runAt("beta")) {
		t.Fatalf("receipts for identical runs at two fresh scratch log paths must be byte-identical")
	}
}
