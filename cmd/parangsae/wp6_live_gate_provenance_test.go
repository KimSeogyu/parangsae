package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/execution"
)

func wp6RewriteReceipt(t *testing.T, src, dst string, mutate func(m map[string]json.RawMessage)) string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(wp6FileBytes(t, src), &m); err != nil {
		t.Fatal(err)
	}
	mutate(m)
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, out, 0o600); err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestWP6LiveGateRejectsReceiptWithoutProvenance(t *testing.T) {
	f := wp6NewCourtFixture(t)
	genuine := filepath.Join(f.dir, "proven.json")
	if rc := f.court("H_WP6_STRIP", "--holdout-stream="+f.hold, "--unlock-holdout", "--receipt-out="+genuine); rc != 0 {
		t.Fatalf("expected PROVEN_VALID unlock, got exit %d", rc)
	}
	if _, err := court.VerifyProvenReceipt(genuine, f.canonical, "kr_tender_exchange_v1"); err != nil {
		t.Fatalf("the live gate must accept the court's own PROVEN_VALID receipt: %v", err)
	}
	tampered := map[string]func(m map[string]json.RawMessage){
		"provenance_absent": func(m map[string]json.RawMessage) { delete(m, "provenance") },
		"provenance_null":   func(m map[string]json.RawMessage) { m["provenance"] = json.RawMessage("null") },
		"foreign_code_version": func(m map[string]json.RawMessage) {
			var prov map[string]json.RawMessage
			if err := json.Unmarshal(m["provenance"], &prov); err != nil {
				t.Fatal(err)
			}
			prov["code_version"] = json.RawMessage(`"parangsae-court/1999-01-01"`)
			b, err := json.Marshal(prov)
			if err != nil {
				t.Fatal(err)
			}
			m["provenance"] = b
		},
	}
	for name, mutate := range tampered {
		p := wp6RewriteReceipt(t, genuine, filepath.Join(f.dir, name+".json"), mutate)
		_, err := court.VerifyProvenReceipt(p, f.canonical, "kr_tender_exchange_v1")
		if !errors.Is(err, execution.ErrInvalidReceipt) || !strings.Contains(err.Error(), "provenance") {
			t.Fatalf("%s: the live gate must reject the receipt naming provenance, got %v", name, err)
		}
	}
}

func TestWP6DevPassReceiptFailsBothReceiptVerifiers(t *testing.T) {
	f := wp6NewCourtFixture(t)
	dev := filepath.Join(f.dir, "dev_pass.json")
	if rc := f.court("H_WP6_DEV_RECEIPT", "--receipt-out="+dev); rc != 3 {
		t.Fatalf("expected DEV_PASS (exit 3), got %d", rc)
	}
	if _, err := execution.VerifyProvenReceiptBytes(wp6FileBytes(t, dev), "kr_tender_exchange_v1"); !errors.Is(err, execution.ErrInvalidReceipt) {
		t.Fatalf("execution.VerifyProvenReceiptBytes must reject a DEV_PASS receipt, got %v", err)
	}
	if _, err := court.VerifyProvenReceipt(dev, f.canonical, "kr_tender_exchange_v1"); !errors.Is(err, execution.ErrInvalidReceipt) {
		t.Fatalf("court.VerifyProvenReceipt must reject a DEV_PASS receipt, got %v", err)
	}
}
