package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/forward"
)

func TestWP6CourtDefaultParticipationCapIs1000Bps(t *testing.T) {
	f := wp6NewCourtFixture(t)
	receipt := filepath.Join(f.dir, "receipt.json")
	f.court("H_WP6_CAP", "--receipt-out="+receipt)
	raw, err := os.ReadFile(receipt)
	if err != nil {
		t.Fatal(err)
	}
	var v forward.SignedReceiptV2
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if got := v.Payload.MaxParticipationBps.Int64(); got != 1000 {
		t.Fatalf("court must default --max-participation-bps to 1000 (10%% of bar volume), receipt records %d", got)
	}
}
