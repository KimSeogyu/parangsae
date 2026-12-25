package forward

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/spec"
)

func w2UnlockedLog(t *testing.T) (string, HoldoutResultV2) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "trials.jsonl")
	wp6RecordN(t, path, 1)
	anchor, err := RecordTrialV2(path, TrialRecordV2{
		AssetClass:            spec.AssetKRXEquity,
		HypothesisID:          "H_W2_UNLOCK",
		StrategyID:            "kr_etf_cta_v1",
		PreregSHA256:          strings.Repeat("a", 64),
		HoldoutManifestSHA256: strings.Repeat("c", 64),
		HoldoutStart:          "2026-01-01",
		HoldoutEnd:            "2026-12-24",
		HoldoutUnlocked:       true,
		Status:                "HOLDOUT_UNLOCKED",
		Date:                  "2026-12-24",
	}, true)
	if err != nil || anchor.TrialSeq != 2 {
		t.Fatalf("unlock anchor=%+v err=%v", anchor, err)
	}
	return path, HoldoutResultV2{
		ResultOfSeq:        2,
		UnlockRecordSHA256: anchor.RecordSHA256,
		VerdictStatus:      "REFUTED",
		VerdictSHA256:      strings.Repeat("e", 64),
		PropositionsPassed: []string{"P1", "P2"},
		CumulativeTrialsM:  2,
		Date:               "2026-12-24",
	}
}

func TestW2HoldoutResultClosesItsUnlockWithoutCountingAsATrial(t *testing.T) {
	path, res := w2UnlockedLog(t)
	if _, err := RecordHoldoutResultV2(path, res); err != nil {
		t.Fatal(err)
	}
	next, err := RecordTrialV2(path, TrialRecordV2{
		AssetClass:   spec.AssetKRXEquity,
		HypothesisID: "H_W2_NEXT",
		PreregSHA256: strings.Repeat("f", 64),
		Status:       "DEV_PASS",
	}, true)
	if err != nil || next.TrialSeq != 3 {
		t.Fatalf("the trial after a holdout result must be trial 3, got anchor=%+v err=%v", next, err)
	}
	log, err := ReadTrialLog(path)
	if err != nil || len(log.TrialsV2) != 3 || len(log.ResultsV2) != 1 {
		t.Fatalf("want 3 trials and 1 result, got trials=%d results=%d err=%v", len(log.TrialsV2), len(log.ResultsV2), err)
	}
	got, ok := log.ResultOf(2)
	if !ok || got.VerdictStatus != "REFUTED" || got.VerdictSHA256 != res.VerdictSHA256 {
		t.Fatalf("result of trial 2 = %+v ok=%v", got, ok)
	}
	if _, ok := log.ResultOf(1); ok {
		t.Fatalf("a dev trial has no holdout result")
	}
	if _, err := RecordTrialV2(path, TrialRecordV2{
		AssetClass:            spec.AssetKRXEquity,
		HypothesisID:          "H_W2_UNLOCK",
		PreregSHA256:          strings.Repeat("a", 64),
		HoldoutManifestSHA256: strings.Repeat("c", 64),
		HoldoutStart:          "2026-01-01",
		HoldoutEnd:            "2026-12-24",
		HoldoutUnlocked:       true,
		Status:                "HOLDOUT_UNLOCKED",
	}, true); !errors.Is(err, ErrHoldoutAlreadyUsed) {
		t.Fatalf("a recorded result must not reopen the holdout, got %v", err)
	}
}

func TestW2HoldoutResultMustCloseExactlyOneOpenUnlock(t *testing.T) {
	path, res := w2UnlockedLog(t)
	bad := map[string]func(*HoldoutResultV2){
		"dev_trial":           func(r *HoldoutResultV2) { r.ResultOfSeq = 1 },
		"absent_trial":        func(r *HoldoutResultV2) { r.ResultOfSeq = 3 },
		"zero_seq":            func(r *HoldoutResultV2) { r.ResultOfSeq = 0 },
		"foreign_unlock":      func(r *HoldoutResultV2) { r.UnlockRecordSHA256 = strings.Repeat("9", 64) },
		"no_status":           func(r *HoldoutResultV2) { r.VerdictStatus = " " },
		"no_verdict_hash":     func(r *HoldoutResultV2) { r.VerdictSHA256 = "" },
		"bad_m":               func(r *HoldoutResultV2) { r.CumulativeTrialsM = 0 },
		"not_eval_with_hash":  func(r *HoldoutResultV2) { r.VerdictStatus = "HOLDOUT_NOT_EVALUATED" },
		"not_eval_with_props": func(r *HoldoutResultV2) { r.VerdictStatus = "HOLDOUT_NOT_EVALUATED"; r.VerdictSHA256 = "" },
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range bad {
		r := res
		edit(&r)
		if _, err := RecordHoldoutResultV2(path, r); !errors.Is(err, ErrInvalidHoldoutResult) {
			t.Errorf("%s: want ErrInvalidHoldoutResult, got %v", name, err)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("refused results must leave the log byte-identical, err=%v", err)
	}
	if _, err := RecordHoldoutResultV2(path, res); err != nil {
		t.Fatal(err)
	}
	res.VerdictStatus = "PROVEN_VALID"
	if _, err := RecordHoldoutResultV2(path, res); !errors.Is(err, ErrInvalidHoldoutResult) {
		t.Fatalf("a second result for one unlock must be refused, got %v", err)
	}
}

func TestW2HoldoutNotEvaluatedClosesOpenUnlock(t *testing.T) {
	path, res := w2UnlockedLog(t)
	res.VerdictStatus = "HOLDOUT_NOT_EVALUATED"
	res.VerdictSHA256 = ""
	res.PropositionsPassed = nil
	res.CumulativeTrialsM = 2
	if _, err := RecordHoldoutResultV2(path, res); err != nil {
		t.Fatalf("HOLDOUT_NOT_EVALUATED must close open unlock: %v", err)
	}
	log, err := ReadTrialLog(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := log.ResultOf(2)
	if !ok || got.VerdictStatus != "HOLDOUT_NOT_EVALUATED" || got.VerdictSHA256 != "" || len(got.PropositionsPassed) != 0 {
		t.Fatalf("unexpected HOLDOUT_NOT_EVALUATED row: %+v ok=%v", got, ok)
	}
}

func TestW2TrialLogDetectsEditedOrDroppedHoldoutResult(t *testing.T) {
	for name, tamper := range map[string]func(lines [][]byte) [][]byte{
		"edited_result": func(l [][]byte) [][]byte {
			l[2] = bytes.Replace(l[2], []byte("REFUTED"), []byte("PROVEN_VALID"), 1)
			return l
		},
		"dropped_result": func(l [][]byte) [][]byte { return append(l[:2:2], l[3]) },
		"result_with_trial_fields": func(l [][]byte) [][]byte {
			return append(l[:3:3], bytes.Replace(l[3], []byte("{"), []byte(`{"result_of_seq":2,`), 1))
		},
	} {
		t.Run(name, func(t *testing.T) {
			path, res := w2UnlockedLog(t)
			if _, err := RecordHoldoutResultV2(path, res); err != nil {
				t.Fatal(err)
			}
			if _, err := RecordTrialV2(path, TrialRecordV2{
				AssetClass:   spec.AssetKRXEquity,
				HypothesisID: "H_W2_AFTER",
				PreregSHA256: strings.Repeat("1", 64),
				Status:       "DEV_PASS",
			}, true); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, bytes.Join(tamper(wp6Lines(t, path)), nil), 0o600); err != nil {
				t.Fatal(err)
			}
			wp6AssertRefusedUnchanged(t, path, name)
		})
	}
}

func TestW2TrialLogRefusesBlankLines(t *testing.T) {
	for name, blank := range map[string]string{"empty": "\n", "spaces": "  \n"} {
		path := filepath.Join(t.TempDir(), "trials.jsonl")
		wp6RecordN(t, path, 1)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(raw, blank...), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadTrialLog(path); !errors.Is(err, ErrCorruptLedger) || errors.Is(err, ErrTrialChainBroken) {
			t.Fatalf("%s: a blank trial-log line is a corrupt line, not a broken link, got %v", name, err)
		}
	}
}
