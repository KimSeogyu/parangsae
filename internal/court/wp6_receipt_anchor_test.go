package court

import (
	"bytes"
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

func wp6WriteReceipt(t *testing.T, dir, name string, raw []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestWP6VerifyProvenReceiptBindsReceiptToTrialLogRecord(t *testing.T) {
	dir := t.TempDir()
	raw, trialLog, signer, kr := wp6ProvenReceipt(t)
	verifier, err := forward.NewReceiptVerifier(kr, *zeroPrefixCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	expected := expectedCodeVersionsFromReceipt(t, raw)

	good := wp6WriteReceipt(t, dir, "good.json", raw)
	goodBytes, err := os.ReadFile(good)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(goodBytes, expected, trialLog.path); err != nil {
		t.Fatalf("genuine receipt must verify against its trial log: %v", err)
	}

	edits := map[string]func(p map[string]any){
		"max_participation_bps": func(p map[string]any) { p["max_participation_bps"] = 500 },
		"dev_manifest_sha256":   func(p map[string]any) { p["dev_manifest_sha256"] = strings.Repeat("9", 64) },
		"holdout_manifest":      func(p map[string]any) { p["holdout_manifest_sha256"] = strings.Repeat("8", 64) },
		"record_sha256": func(p map[string]any) {
			p["trial_log_anchor"].(map[string]any)["record_sha256"] = strings.Repeat("7", 64)
		},
	}
	for name, mutate := range edits {
		bad := wp6MutateAndResignReceipt(t, raw, signer, mutate)
		if _, err := verifier.Verify(bad, expected, trialLog.path); !errors.Is(err, forward.ErrInvalidReceipt) {
			t.Fatalf("receipt with edited %s must be rejected against the trial log, got %v", name, err)
		}
	}

	if err := os.WriteFile(trialLog.path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(goodBytes, expected, trialLog.path); !errors.Is(err, forward.ErrInvalidReceipt) || !strings.Contains(err.Error(), "absent") {
		t.Fatalf("truncating the anchored record must invalidate the receipt, got %v", err)
	}

	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	refillReq := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	refillReq.HypothesisID = "H_WP6_REFILL"
	refillReq.TrialLog = trialLog
	refillReq.PreregPath = preregPathFor(trialLog)
	refillReq.PreregSHA256 = ""
	refillReq.TrialLogCheckpoint = zeroPrefixCheckpoint()
	refillReq.StrategyFactory = func() runtime.Strategy { return &multiTradeStrat{} }
	if _, err := Judge(context.Background(), refillReq); err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(goodBytes, expected, trialLog.path); !errors.Is(err, forward.ErrInvalidReceipt) || !strings.Contains(err.Error(), "trial_log_anchor") {
		t.Fatalf("a different record re-filling the anchored seq must not satisfy the receipt, got %v", err)
	}
}

func TestWP6VerifyProvenReceiptRejectsEditedTrialLog(t *testing.T) {
	raw, trialLog, _, kr := wp6ProvenReceipt(t)
	verifier, err := forward.NewReceiptVerifier(kr, *zeroPrefixCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	expected := expectedCodeVersionsFromReceipt(t, raw)

	logBytes, err := os.ReadFile(trialLog.path)
	if err != nil {
		t.Fatal(err)
	}
	edited := bytes.Replace(logBytes, []byte(`"max_participation_bps":1000`), []byte(`"max_participation_bps":100`), 1)
	if bytes.Equal(edited, logBytes) {
		t.Fatal("trial log lacks recorded max_participation_bps")
	}
	if err := os.WriteFile(trialLog.path, edited, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(raw, expected, trialLog.path); !errors.Is(err, forward.ErrInvalidReceipt) {
		t.Fatalf("an edited trial log must break the chain and reject the receipt, got %v", err)
	}
}

func TestWP6VerifyProvenReceiptRequiresSignaturePayloadAndCanonicalAnchor(t *testing.T) {
	raw, trialLog, signer, kr := wp6ProvenReceipt(t)
	verifier, err := forward.NewReceiptVerifier(kr, *zeroPrefixCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	expected := expectedCodeVersionsFromReceipt(t, raw)

	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	delete(m, "signature_base64")
	stripped := mustMarshalIndentJSON(t, m)
	if _, err := verifier.Verify(stripped, expected, trialLog.path); !errors.Is(err, forward.ErrInvalidReceipt) || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("a receipt without signature must be rejected, got %v", err)
	}

	side := wp6MutateAndResignReceipt(t, raw, signer, func(p map[string]any) {
		p["trial_log_anchor"].(map[string]any)["canonical"] = false
	})
	if _, err := verifier.Verify(side, expected, trialLog.path); !errors.Is(err, forward.ErrInvalidReceipt) || !strings.Contains(err.Error(), "canonical") {
		t.Fatalf("a holdout proof anchored to a non-canonical log must be rejected, got %v", err)
	}
}

func TestVerifyProvenReceiptRejectsTamperedOrMalformedBytes(t *testing.T) {
	raw, trialLog, _, kr := wp6ProvenReceipt(t)
	verifier, err := forward.NewReceiptVerifier(kr, *zeroPrefixCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	expected := expectedCodeVersionsFromReceipt(t, raw)

	verified, err := verifier.Verify(raw, expected, trialLog.path)
	if err != nil {
		t.Fatalf("genuine receipt must verify: %v", err)
	}
	if len(verified.PayloadSHA256) != 64 {
		t.Fatalf("PayloadSHA256 %q must be 64-char sha256", verified.PayloadSHA256)
	}
	for _, bad := range [][]byte{nil, {}, []byte("{}")} {
		if _, err := verifier.Verify(bad, expected, trialLog.path); !errors.Is(err, forward.ErrInvalidReceipt) {
			t.Fatalf("invalid receipt bytes %q must fail with ErrInvalidReceipt, got %v", string(bad), err)
		}
	}
}
