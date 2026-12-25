package court

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
)

func wp6ProvenReceiptWithSigner(t *testing.T, signer forward.ReceiptSigner, kr forward.Keyring) ([]byte, TrialLog) {
	t.Helper()
	trialLog := canonicalTestLog(t)
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	holdFacts, holdMeta := buildSyntheticEdgeDataset(t, 2025, "holdout")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	fac.addDataset("hold.manifest.json", holdFacts, holdMeta)

	req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	req.HypothesisID = "H_WP6_ROUNDTRIP"
	req.TrialLog = trialLog
	req.PreregPath = preregPathFor(trialLog)
	req.PreregSHA256 = ""
	req.UnlockHoldout = true
	req.HoldoutManifestPath = "hold.manifest.json"
	req.HoldoutStart = "2025-01-01"
	req.HoldoutEnd = "2025-12-31"
	req.ReceiptSigner = signer
	req.ReceiptKeyring = &kr
	req.TrialLogCheckpoint = zeroPrefixCheckpoint()
	req.StrategyFactory = func() runtime.Strategy { return &multiTradeStrat{} }

	v, err := Judge(context.Background(), req)
	if err != nil || v.Status != StatusProvenValid {
		t.Fatalf("expected PROVEN_VALID unlock, err=%v:\n%s", err, FormatVerdict(v))
	}
	raw, err := MarshalVerdictJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw, trialLog
}

func wp6ProvenReceipt(t *testing.T) ([]byte, TrialLog, *testEd25519Signer, forward.Keyring) {
	t.Helper()
	signer, kr := testKeyringAndSigner(t)
	raw, trialLog := wp6ProvenReceiptWithSigner(t, signer, kr)
	return raw, trialLog, signer, kr
}

func wp6MutateAndResignReceipt(t *testing.T, raw []byte, signer forward.ReceiptSigner, mutate func(payload map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	payload, ok := m["payload"].(map[string]any)
	if !ok {
		t.Fatalf("receipt lacks payload block")
	}
	mutate(payload)
	canon, ok := forward.CanonicalJSONBytes(mustMarshalJSON(t, payload))
	if !ok {
		t.Fatal("canonicalization failed")
	}
	sig, err := signer.Sign(append([]byte(receiptSignatureDomain), canon...))
	if err != nil {
		t.Fatal(err)
	}
	m["signature_base64"] = base64.StdEncoding.EncodeToString(sig)
	return mustMarshalIndentJSON(t, m)
}

func expectedCodeVersionsFromReceipt(t *testing.T, raw []byte) forward.ExpectedCodeVersions {
	t.Helper()
	var signed forward.SignedReceiptV2
	if err := json.Unmarshal(raw, &signed); err != nil {
		t.Fatal(err)
	}
	return forward.ExpectedCodeVersions{
		Court:     signed.Payload.CourtCodeVersion,
		Strategy:  signed.Payload.StrategyCodeSHA256,
		AssetSpec: signed.Payload.AssetSpecCodeSHA256,
	}
}

func TestWP6VerifierAcceptsCourtReceiptAndRejectsForeignOrTamperedFields(t *testing.T) {
	raw, trialLog, signer, kr := wp6ProvenReceipt(t)
	verifier, err := forward.NewReceiptVerifier(kr, *zeroPrefixCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	expected := expectedCodeVersionsFromReceipt(t, raw)
	if _, err := verifier.Verify(raw, expected, trialLog.path); err != nil {
		t.Fatalf("verifier must accept the court's own PROVEN_VALID receipt: %v", err)
	}

	cases := map[string]struct {
		mutate  func(payload map[string]any)
		wantErr error
		substr  string
	}{
		"court_code_version": {
			mutate:  func(p map[string]any) { p["court_code_version"] = "parangsae-court/older" },
			wantErr: forward.ErrCodeVersionMismatch,
			substr:  "court_code_version",
		},
		"dev_manifest_sha256": {
			mutate:  func(p map[string]any) { p["dev_manifest_sha256"] = "not-a-sha" },
			wantErr: forward.ErrInvalidReceipt,
			substr:  "non-zero 64-hex digest",
		},
		"strategy_code_sha256": {
			mutate:  func(p map[string]any) { p["strategy_code_sha256"] = strings.Repeat("0", 64) },
			wantErr: forward.ErrCodeVersionMismatch,
			substr:  "strategy_code_sha256",
		},
		"max_participation_bps": {
			mutate:  func(p map[string]any) { p["max_participation_bps"] = -1 },
			wantErr: forward.ErrInvalidReceipt,
			substr:  "bps out of valid range",
		},
		"trial_log_anchor": {
			mutate: func(p map[string]any) {
				p["trial_log_anchor"] = map[string]any{"trial_seq": 0, "record_sha256": "", "canonical": false}
			},
			wantErr: forward.ErrInvalidReceipt,
			substr:  "trial_log_anchor",
		},
	}
	for name, tc := range cases {
		bad := wp6MutateAndResignReceipt(t, raw, signer, tc.mutate)
		_, err := verifier.Verify(bad, expected, trialLog.path)
		if !errors.Is(err, tc.wantErr) || !strings.Contains(err.Error(), tc.substr) {
			t.Fatalf("tampered %s: want %v containing %q, got %v", name, tc.wantErr, tc.substr, err)
		}
	}
}

func TestWP6VerifierReportsStatusAndCodeVersionBeforePayloadFields(t *testing.T) {
	raw, trialLog, signer, kr := wp6ProvenReceipt(t)
	verifier, err := forward.NewReceiptVerifier(kr, *zeroPrefixCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	expected := expectedCodeVersionsFromReceipt(t, raw)

	flipped := wp6MutateAndResignReceipt(t, raw, signer, func(p map[string]any) {
		p["verdict_status"] = "DEV_PASS"
		p["court_code_version"] = "parangsae-court/older"
	})
	if _, err := verifier.Verify(flipped, expected, trialLog.path); !errors.Is(err, forward.ErrInvalidReceipt) || !strings.Contains(err.Error(), "verdict_status=") {
		t.Fatalf("a non-PROVEN_VALID status must be rejected before code_version, got %v", err)
	}

	staleStrat := wp6MutateAndResignReceipt(t, raw, signer, func(p map[string]any) {
		p["strategy_id"] = "kr_rights_exrights_v1"
	})
	wrongExp := expected
	wrongExp.Strategy = strings.Repeat("e", 64)
	if _, err := verifier.Verify(staleStrat, wrongExp, trialLog.path); !errors.Is(err, forward.ErrCodeVersionMismatch) {
		t.Fatalf("a strategy code version mismatch must be rejected with ErrCodeVersionMismatch, got %v", err)
	}
}
