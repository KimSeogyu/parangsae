package forward

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/spec"
)

func wp6RecordN(t *testing.T, path string, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		anchor, err := RecordTrialV2(path, TrialRecordV2{
			AssetClass:        spec.AssetKRXEquity,
			HypothesisID:      fmt.Sprintf("H_WP6_%d", i),
			StrategyID:        "kr_etf_cta_v1",
			PreregSHA256:      strings.Repeat("a", 64),
			DevManifestSHA256: strings.Repeat("b", 64),
			Status:            "DEV_PASS",
			Date:              "2026-12-24",
		}, true)
		if err != nil || anchor.TrialSeq != i {
			t.Fatalf("RecordTrialV2 #%d: anchor=%+v err=%v", i, anchor, err)
		}
	}
}

func wp6Lines(t *testing.T, path string) [][]byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.SplitAfter(raw, []byte("\n"))[:bytes.Count(raw, []byte("\n"))]
}

func wp6AssertRefusedUnchanged(t *testing.T, path string, label string) {
	t.Helper()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTrialLog(path); !errors.Is(err, ErrCorruptLedger) {
		t.Fatalf("%s: ReadTrialLog must refuse the log with ErrCorruptLedger, got %v", label, err)
	}
	if _, err := RecordTrialV2(path, TrialRecordV2{
		AssetClass:   spec.AssetKRXEquity,
		HypothesisID: "H_WP6_NEXT",
		PreregSHA256: strings.Repeat("p", 64),
		Status:       "DEV_PASS",
	}, true); !errors.Is(err, ErrCorruptLedger) {
		t.Fatalf("%s: RecordTrialV2 must refuse to extend the log with ErrCorruptLedger, got %v", label, err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("%s: refused log must stay byte-identical", label)
	}
}

func TestWP6TrialLogCarriesPrevHashChain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trials.jsonl")
	wp6RecordN(t, path, 3)
	lines := wp6Lines(t, path)
	if len(lines) != 3 {
		t.Fatalf("expected 3 lines, got %d", len(lines))
	}
	var prev string
	for i, line := range lines {
		var row map[string]any
		if err := json.Unmarshal(line, &row); err != nil {
			t.Fatal(err)
		}
		got, _ := row["prev_sha256"].(string)
		if len(got) != 64 {
			t.Fatalf("row %d must carry a 64-hex prev_sha256, got %q", i+1, got)
		}
		if i > 0 && got != prev {
			t.Fatalf("row %d prev_sha256=%s, want sha256 of row %d bytes %s", i+1, got, i, prev)
		}
		sum := sha256.Sum256(bytes.TrimSuffix(line, []byte("\n")))
		prev = hex.EncodeToString(sum[:])
	}
}

func TestWP6TrialLogDetectsDeletedRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trials.jsonl")
	wp6RecordN(t, path, 5)
	lines := wp6Lines(t, path)
	kept := append(append([][]byte{}, lines[:2]...), lines[3:]...)
	if err := os.WriteFile(path, bytes.Join(kept, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	wp6AssertRefusedUnchanged(t, path, "deleted row 3")
}

func TestWP6TrialLogDetectsEditedRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trials.jsonl")
	wp6RecordN(t, path, 3)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	edited := bytes.Replace(raw, []byte("H_WP6_2"), []byte("H_WP6_X"), 1)
	if err := os.WriteFile(path, edited, 0o600); err != nil {
		t.Fatal(err)
	}
	wp6AssertRefusedUnchanged(t, path, "edited row 2")
}

func TestWP6TrialLogDetectsReorderedRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trials.jsonl")
	wp6RecordN(t, path, 3)
	lines := wp6Lines(t, path)
	swapped := bytes.Join([][]byte{lines[1], lines[0], lines[2]}, nil)
	if err := os.WriteFile(path, swapped, 0o600); err != nil {
		t.Fatal(err)
	}
	wp6AssertRefusedUnchanged(t, path, "swapped rows 1 and 2")
}

func TestWP6TrialLogRefusesLegacyUnchainedLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trials.jsonl")
	legacy := `{"trial_seq":1,"hypothesis_id":"real_etf_cta_2022_2024","strategy_name":"kr_etf_cta_v1","prereg_sha256":"b94921795bc260badcd05e3d0b8e882bda333b07dfba70a5daf48ec70605e106","data_sha256":"8b065f3eb15cd694c2255a9f7180475ae547d93a19e942bf19fb30a35c3526b6","status":"DEV","date":"2026-12-22"}
{"trial_seq":2,"hypothesis_id":"real_etf_rp_2022_2024","strategy_name":"kr_etf_risk_parity_v1","prereg_sha256":"e38567c995417b5aa464cea306e894ab3dbe069d0b2007fc43c7a950041c9eb3","data_sha256":"8b065f3eb15cd694c2255a9f7180475ae547d93a19e942bf19fb30a35c3526b6","status":"DEV","date":"2026-12-22"}
`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	wp6AssertRefusedUnchanged(t, path, "legacy unchained log")
}
