package court

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"parangsae/internal/engine"
	"parangsae/internal/execution"
)

func wp6ProvenReceipt(t *testing.T, dir string) ([]byte, string) {
	t.Helper()
	logPath := filepath.Join(dir, "trials.jsonl")
	v, err := Judge(TrialRequest{
		HypothesisID:      "H_WP6_ROUNDTRIP",
		PreregSHA256:      strings.Repeat("c", 64),
		DataSHA256:        strings.Repeat("d", 64),
		TrialLogPath:      logPath,
		TrialLogCanonical: true,
		Date:              "2026-12-22",
		Stream:            buildSyntheticEdgeStream(2024),
		StrategyFactory:   func() engine.Strategy { return &multiTradeStrat{} },
		Config:            defaultCourtTestConfig(),
		UnlockHoldout:     true,
		HoldoutStream:     buildSyntheticEdgeStream(2025),
	})
	if err != nil || v.Status != StatusProvenValid {
		t.Fatalf("expected PROVEN_VALID unlock, err=%v:\n%s", err, FormatVerdict(v))
	}
	raw, err := MarshalVerdictJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw, logPath
}

func wp6MutateReceipt(t *testing.T, raw []byte, mutate func(prov map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	prov, ok := m["provenance"].(map[string]any)
	if !ok {
		t.Fatalf("receipt lacks provenance block")
	}
	mutate(prov)
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWP6ExecutionVerifierAcceptsCourtReceiptAndRejectsForeignCodeVersion(t *testing.T) {
	raw, _ := wp6ProvenReceipt(t, t.TempDir())
	if _, err := execution.VerifyProvenReceiptBytes(raw, "multi_trade_event"); err != nil {
		t.Fatalf("live gate must accept the court's own PROVEN_VALID receipt: %v", err)
	}
	cases := map[string]func(prov map[string]any){
		"code_version": func(prov map[string]any) { prov["code_version"] = "parangsae-court/older" },
		"data_sha256":  func(prov map[string]any) { prov["data_sha256"] = "not-a-sha" },
		"stream_sha256": func(prov map[string]any) {
			prov["stream_sha256"] = strings.Repeat("0", 64)
		},
		"fill_delay_bars": func(prov map[string]any) {
			prov["config"].(map[string]any)["fill_delay_bars"] = 0
		},
		"trial_log": func(prov map[string]any) { delete(prov, "trial_log") },
	}
	for field, mutate := range cases {
		bad := wp6MutateReceipt(t, raw, mutate)
		_, err := execution.VerifyProvenReceiptBytes(bad, "multi_trade_event")
		if !errors.Is(err, execution.ErrInvalidReceipt) || !strings.Contains(err.Error(), field) {
			t.Fatalf("tampered %s must be rejected naming the field, got %v", field, err)
		}
	}
}

func TestWP6ExecutionVerifierReportsStatusAndStrategyBeforeProvenance(t *testing.T) {
	raw, _ := wp6ProvenReceipt(t, t.TempDir())
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m["status"] = "DEV_PASS"
	prov := m["provenance"].(map[string]any)
	prov["code_version"] = "parangsae-court/older"
	flipped, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := execution.VerifyProvenReceiptBytes(flipped, "multi_trade_event"); !errors.Is(err, execution.ErrInvalidReceipt) || !strings.Contains(err.Error(), "status=") {
		t.Fatalf("a non-PROVEN_VALID status must be the reported rejection even when provenance is also stale, got %v", err)
	}
	staleProv := wp6MutateReceipt(t, raw, func(p map[string]any) { p["code_version"] = "parangsae-court/older" })
	if _, err := execution.VerifyProvenReceiptBytes(staleProv, "kr_rights_exrights_v1"); !errors.Is(err, execution.ErrInvalidReceipt) || !strings.Contains(err.Error(), "strategy_name=") {
		t.Fatalf("a strategy mismatch must be the reported rejection even when provenance is also stale, got %v", err)
	}
}
