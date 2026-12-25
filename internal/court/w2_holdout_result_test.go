package court

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
)

func TestW2ReceiptOfAFailedHoldoutCannotBeEditedToProven(t *testing.T) {
	trialLog := canonicalTestLog(t)
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	loseFacts, loseMeta := buildLosingEdgeDataset(t, 2025, "holdout")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	fac.addDataset("hold_lose.manifest.json", loseFacts, loseMeta)

	signer, kr := testKeyringAndSigner(t)
	req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	req.HypothesisID = "H_W2_FAIL_HOLDOUT"
	req.TrialLog = trialLog
	req.PreregPath = preregPathFor(trialLog)
	req.PreregSHA256 = ""
	req.UnlockHoldout = true
	req.HoldoutManifestPath = "hold_lose.manifest.json"
	req.HoldoutStart = "2025-01-01"
	req.HoldoutEnd = "2025-12-31"
	req.ReceiptSigner = signer
	req.ReceiptKeyring = &kr
	req.TrialLogCheckpoint = zeroPrefixCheckpoint()
	req.StrategyFactory = func() runtime.Strategy { return &multiTradeStrat{} }

	v, err := Judge(context.Background(), req)
	if err != nil || v.Status != StatusRefuted {
		t.Fatalf("losing holdout must produce REFUTED, err=%v status=%s", err, v.Status)
	}
	raw, err := MarshalVerdictJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	forged := wp6MutateAndResignReceipt(t, raw, signer, func(p map[string]any) {
		p["verdict_status"] = StatusProvenValid
		p["key_id"] = signer.KeyID()
		p["issued_at"] = "2026-12-22T00:00:00Z"
	})
	verifier, err := forward.NewReceiptVerifier(kr, *zeroPrefixCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	expected := expectedCodeVersionsFromReceipt(t, raw)
	if _, err := verifier.Verify(forged, expected, trialLog.path); !errors.Is(err, forward.ErrInvalidReceipt) {
		t.Fatalf("edited receipt of failed holdout must be rejected against trial log, got %v", err)
	}
}

func TestW2ProvenReceiptMustMatchItsRecordedVerdict(t *testing.T) {
	raw, trialLog, signer, kr := wp6ProvenReceipt(t)
	verifier, err := forward.NewReceiptVerifier(kr, *zeroPrefixCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	expected := expectedCodeVersionsFromReceipt(t, raw)
	if _, err := verifier.Verify(raw, expected, trialLog.path); err != nil {
		t.Fatalf("genuine receipt must verify: %v", err)
	}

	tampered := wp6MutateAndResignReceipt(t, raw, signer, func(p map[string]any) {
		hm := p["holdout_metrics"].(map[string]any)
		hm["net_pnl"] = "999999999.0"
	})
	if _, err := verifier.Verify(tampered, expected, trialLog.path); !errors.Is(err, forward.ErrInvalidReceipt) {
		t.Fatalf("receipt whose verdict digest diverges from Row 2 must be rejected, got %v", err)
	}
}

func TestW2SideLogReceiptCannotBeEditedToCanonical(t *testing.T) {
	raw, trialLog, signer, kr := wp6ProvenReceipt(t)
	sidePath := filepath.Join(t.TempDir(), "side_trials.jsonl")
	rawLog, err := os.ReadFile(trialLog.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sidePath, rawLog, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := CanonicalTrialLog(sidePath); !errors.Is(err, ErrPreregOutsideRepo) {
		t.Fatalf("CanonicalTrialLog on side path must fail with ErrPreregOutsideRepo, got %v", err)
	}

	verifier, err := forward.NewReceiptVerifier(kr, *zeroPrefixCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	expected := expectedCodeVersionsFromReceipt(t, raw)

	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	scratchLog := scratchTestLog(t, filepath.Join(t.TempDir(), "scratch.jsonl"))
	sReq := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	sReq.HypothesisID = "H_SIDE_SCRATCH"
	sReq.TrialLog = scratchLog
	sReq.ReceiptSigner = signer
	sReq.ReceiptKeyring = &kr
	sReq.StrategyFactory = func() runtime.Strategy { return &multiTradeStrat{} }
	sv, err := Judge(context.Background(), sReq)
	if err != nil {
		t.Fatal(err)
	}
	sRaw, err := MarshalVerdictJSON(sv)
	if err != nil {
		t.Fatal(err)
	}
	edited := wp6MutateAndResignReceipt(t, sRaw, signer, func(p map[string]any) {
		p["verdict_status"] = StatusProvenValid
		p["key_id"] = signer.KeyID()
		p["issued_at"] = "2026-12-22T00:00:00Z"
		p["trial_log_anchor"].(map[string]any)["canonical"] = true
	})
	if _, err := verifier.Verify(edited, expected, scratchLog.path); !errors.Is(err, forward.ErrInvalidReceipt) {
		t.Fatalf("scratch anchor edited to canonical=true must be rejected, got %v", err)
	}
}

func TestW2ProvenReceiptWithoutARecordedResultIsRejected(t *testing.T) {
	raw, trialLog, _, kr := wp6ProvenReceipt(t)
	linesRaw, err := os.ReadFile(trialLog.path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(linesRaw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines (unlock + holdout result), got %d", len(lines))
	}
	if err := os.WriteFile(trialLog.path, []byte(lines[0]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	verifier, err := forward.NewReceiptVerifier(kr, *zeroPrefixCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	expected := expectedCodeVersionsFromReceipt(t, raw)
	if _, err := verifier.Verify(raw, expected, trialLog.path); !errors.Is(err, forward.ErrInvalidReceipt) || !strings.Contains(err.Error(), "holdout result") {
		t.Fatalf("receipt missing Row 2 holdout result must be rejected naming holdout result, got %v", err)
	}
}

func TestW2HoldoutResultRowIsNotCountedAsATrial(t *testing.T) {
	trialLog := canonicalTestLog(t)
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	holdFacts, holdMeta := buildSyntheticEdgeDataset(t, 2025, "holdout")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	fac.addDataset("hold.manifest.json", holdFacts, holdMeta)

	signer, kr := testKeyringAndSigner(t)

	devReq := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	devReq.HypothesisID = "H_W2_DEV1"
	devReq.TrialLog = trialLog
	devReq.PreregPath = preregPathFor(trialLog)
	devReq.PreregSHA256 = ""
	devReq.ReceiptSigner = signer
	devReq.ReceiptKeyring = &kr
	devReq.TrialLogCheckpoint = zeroPrefixCheckpoint()
	devReq.StrategyFactory = func() runtime.Strategy { return &multiTradeStrat{} }
	v1, err := Judge(context.Background(), devReq)
	if err != nil || v1.Receipt.Payload.CumulativeTrialsM != 1 {
		t.Fatalf("first dev trial must have M=1, err=%v M=%d", err, v1.Receipt.Payload.CumulativeTrialsM)
	}

	unlockReq := devReq
	unlockReq.HypothesisID = "H_W2_UNLOCK"
	unlockReq.UnlockHoldout = true
	unlockReq.HoldoutManifestPath = "hold.manifest.json"
	unlockReq.HoldoutStart = "2025-01-01"
	unlockReq.HoldoutEnd = "2025-12-31"
	v2, err := Judge(context.Background(), unlockReq)
	if err != nil || v2.Status != StatusProvenValid || v2.Receipt.Payload.CumulativeTrialsM != 2 {
		t.Fatalf("unlock must pass with M=2, err=%v status=%s M=%d", err, v2.Status, v2.Receipt.Payload.CumulativeTrialsM)
	}

	devReq2 := devReq
	devReq2.HypothesisID = "H_W2_DEV2"
	v3, err := Judge(context.Background(), devReq2)
	if err != nil || v3.Receipt.Payload.TrialLogAnchor.TrialSeq != 3 || v3.Receipt.Payload.CumulativeTrialsM != 3 {
		t.Fatalf("third trial must have trial_seq=3 M=3 (skipping HOLDOUT_RESULT row), err=%v seq=%d M=%d",
			err, v3.Receipt.Payload.TrialLogAnchor.TrialSeq, v3.Receipt.Payload.CumulativeTrialsM)
	}

	raw, err := os.ReadFile(trialLog.path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 JSONL lines (3 trials + 1 HOLDOUT_RESULT), got %d", len(lines))
	}
	var resRow map[string]any
	if err := json.Unmarshal([]byte(lines[2]), &resRow); err != nil {
		t.Fatal(err)
	}
	if resRow["record_kind"] != "HOLDOUT_RESULT" || int(resRow["result_of_seq"].(float64)) != 2 || resRow["verdict_status"] != StatusProvenValid {
		t.Fatalf("line 2 must be HOLDOUT_RESULT for seq=2 PROVEN_VALID, got %v", resRow)
	}
}
