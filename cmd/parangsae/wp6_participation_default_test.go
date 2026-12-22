package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestWP6CourtDefaultParticipationCapIs1000Bps(t *testing.T) {
	f := wp6NewCourtFixture(t)
	receipt := filepath.Join(f.dir, "receipt.json")
	f.court("H_WP6_CAP", "--receipt-out="+receipt)
	raw, err := os.ReadFile(receipt)
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Provenance struct {
			Config struct {
				MaxParticipationBps *int64 `json:"max_participation_bps"`
			} `json:"config"`
		} `json:"provenance"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	got := v.Provenance.Config.MaxParticipationBps
	if got == nil {
		t.Fatalf("receipt lacks provenance.config.max_participation_bps")
	}
	if *got != 1000 {
		t.Fatalf("court must default --max-participation-bps to 1000 (10%% of bar volume), receipt records %d", *got)
	}
}
