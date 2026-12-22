package court

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"parangsae/internal/engine"
	"parangsae/internal/execution"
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
	raw, logPath := wp6ProvenReceipt(t, dir)
	good := wp6WriteReceipt(t, dir, "good.json", raw)
	if _, err := VerifyProvenReceipt(good, logPath, "multi_trade_event"); err != nil {
		t.Fatalf("genuine receipt must verify against its trial log: %v", err)
	}

	edits := map[string]func(prov map[string]any){
		"config": func(prov map[string]any) {
			prov["config"].(map[string]any)["idle_cash_rate_bps"] = 0
		},
		"data_sha256": func(prov map[string]any) { prov["data_sha256"] = strings.Repeat("9", 64) },
		"stream_sha256": func(prov map[string]any) {
			prov["stream_sha256"] = strings.Repeat("8", 64)
		},
		"record_sha256": func(prov map[string]any) {
			prov["trial_log"].(map[string]any)["record_sha256"] = strings.Repeat("7", 64)
		},
	}
	for name, mutate := range edits {
		p := wp6WriteReceipt(t, dir, name+".json", wp6MutateReceipt(t, raw, mutate))
		if _, err := VerifyProvenReceipt(p, logPath, "multi_trade_event"); !errors.Is(err, ErrReceiptTrialLog) {
			t.Fatalf("receipt with edited %s must be rejected against the trial log, got %v", name, err)
		}
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.SplitAfter(logBytes, []byte("\n"))
	lines = lines[:len(lines)-1]
	if err := os.WriteFile(logPath, bytes.Join(lines[:len(lines)-1], nil), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyProvenReceipt(good, logPath, "multi_trade_event"); !errors.Is(err, ErrReceiptTrialLog) {
		t.Fatalf("truncating the anchored record must invalidate the receipt, got %v", err)
	}

	if _, err := Judge(TrialRequest{
		HypothesisID:    "H_WP6_REFILL",
		PreregSHA256:    strings.Repeat("c", 64),
		DataSHA256:      strings.Repeat("d", 64),
		TrialLogPath:    logPath,
		Stream:          buildSyntheticEdgeStream(2024),
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          defaultCourtTestConfig(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyProvenReceipt(good, logPath, "multi_trade_event"); !errors.Is(err, ErrReceiptTrialLog) {
		t.Fatalf("a different record re-filling the anchored seq must not satisfy the receipt, got %v", err)
	}
}

func TestWP6VerifyProvenReceiptRejectsEditedTrialLog(t *testing.T) {
	dir := t.TempDir()
	raw, logPath := wp6ProvenReceipt(t, dir)
	good := wp6WriteReceipt(t, dir, "good.json", raw)
	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	edited := bytes.Replace(logBytes, []byte(`"idle_cash_rate_bps":350`), []byte(`"idle_cash_rate_bps":0`), 1)
	if bytes.Equal(edited, logBytes) {
		t.Fatal("trial log lacks the recorded idle rate")
	}
	if err := os.WriteFile(logPath, edited, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyProvenReceipt(good, logPath, "multi_trade_event"); !errors.Is(err, ErrReceiptTrialLog) {
		t.Fatalf("an edited trial log must break the chain and reject the receipt, got %v", err)
	}
}

func TestWP6VerifyProvenReceiptRequiresProvenanceAndCanonicalLog(t *testing.T) {
	dir := t.TempDir()
	raw, logPath := wp6ProvenReceipt(t, dir)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	delete(m, "provenance")
	stripped, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	p := wp6WriteReceipt(t, dir, "stripped.json", stripped)
	if _, err := VerifyProvenReceipt(p, logPath, "multi_trade_event"); !errors.Is(err, execution.ErrInvalidReceipt) || !strings.Contains(err.Error(), "provenance") {
		t.Fatalf("a receipt without provenance must be rejected by the live gate, got %v", err)
	}
	side := wp6WriteReceipt(t, dir, "side.json", wp6MutateReceipt(t, raw, func(prov map[string]any) {
		prov["trial_log"].(map[string]any)["canonical"] = false
	}))
	if _, err := VerifyProvenReceipt(side, logPath, "multi_trade_event"); !errors.Is(err, execution.ErrInvalidReceipt) || !strings.Contains(err.Error(), "canonical") {
		t.Fatalf("a holdout proof anchored to a non-canonical log must be rejected, got %v", err)
	}
}

func TestVerifyProvenReceiptRejectsEmptyOrMissingReceiptFile(t *testing.T) {
	dir := t.TempDir()
	raw, logPath := wp6ProvenReceipt(t, dir)
	rec, err := VerifyProvenReceipt(wp6WriteReceipt(t, dir, "good.json", raw), logPath, "multi_trade_event")
	if err != nil {
		t.Fatalf("genuine receipt must verify: %v", err)
	}
	if want, _ := execution.VerifyProvenReceiptBytes(raw, "multi_trade_event"); rec.SHA256 != want.SHA256 || len(rec.SHA256) != 64 {
		t.Fatalf("receipt SHA256 %q must hash the file bytes (%q)", rec.SHA256, want.SHA256)
	}
	for _, p := range []string{os.DevNull, filepath.Join(dir, "missing.json")} {
		if _, err := VerifyProvenReceipt(p, logPath, "multi_trade_event"); !errors.Is(err, execution.ErrInvalidReceipt) {
			t.Fatalf("receipt file %s must fail with ErrInvalidReceipt, got %v", p, err)
		}
	}
}
