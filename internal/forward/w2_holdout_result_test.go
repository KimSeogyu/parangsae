package forward

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func w2UnlockedLog(t *testing.T) (string, HoldoutResult) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "trials.jsonl")
	wp6RecordN(t, path, 1)
	seq, err := RecordTrial(path, TrialRecord{
		HypothesisID: "H_W2_UNLOCK", PreregSHA256: strings.Repeat("a", 64), HoldoutSHA256: strings.Repeat("c", 64),
		HoldoutUnlocked: true, Status: "HOLDOUT_UNLOCKED", Date: "2026-12-22",
	})
	if err != nil || seq != 2 {
		t.Fatalf("unlock seq=%d err=%v", seq, err)
	}
	rows, err := ReadTrials(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, HoldoutResult{
		ResultOfSeq: 2, UnlockRecordSHA256: rows[1].RecordSHA256,
		VerdictStatus: "REFUTED", VerdictSHA256: strings.Repeat("e", 64), Date: "2026-12-22",
	}
}

func TestW2HoldoutResultClosesItsUnlockWithoutCountingAsATrial(t *testing.T) {
	path, res := w2UnlockedLog(t)
	if err := RecordHoldoutResult(path, res); err != nil {
		t.Fatal(err)
	}
	seq, err := RecordTrial(path, TrialRecord{HypothesisID: "H_W2_NEXT", PreregSHA256: "p", Status: "DEV"})
	if err != nil || seq != 3 {
		t.Fatalf("the trial after a holdout result must be trial 3, got seq=%d err=%v", seq, err)
	}
	log, err := ReadTrialLog(path)
	if err != nil || len(log.Trials) != 3 || len(log.Results) != 1 {
		t.Fatalf("want 3 trials and 1 result, got trials=%d results=%d err=%v", len(log.Trials), len(log.Results), err)
	}
	got, ok := log.ResultOf(2)
	if !ok || got.VerdictStatus != "REFUTED" || got.VerdictSHA256 != res.VerdictSHA256 {
		t.Fatalf("result of trial 2 = %+v ok=%v", got, ok)
	}
	if _, ok := log.ResultOf(1); ok {
		t.Fatalf("a dev trial has no holdout result")
	}
	if _, err := RecordTrial(path, TrialRecord{
		HypothesisID: "H_W2_UNLOCK", PreregSHA256: strings.Repeat("a", 64), HoldoutSHA256: strings.Repeat("c", 64), HoldoutUnlocked: true,
	}); !errors.Is(err, ErrHoldoutAlreadyUsed) {
		t.Fatalf("a recorded result must not reopen the holdout, got %v", err)
	}
}

func TestW2HoldoutResultMustCloseExactlyOneOpenUnlock(t *testing.T) {
	path, res := w2UnlockedLog(t)
	bad := map[string]func(*HoldoutResult){
		"dev_trial":       func(r *HoldoutResult) { r.ResultOfSeq = 1 },
		"absent_trial":    func(r *HoldoutResult) { r.ResultOfSeq = 3 },
		"zero_seq":        func(r *HoldoutResult) { r.ResultOfSeq = 0 },
		"foreign_unlock":  func(r *HoldoutResult) { r.UnlockRecordSHA256 = strings.Repeat("9", 64) },
		"no_status":       func(r *HoldoutResult) { r.VerdictStatus = " " },
		"no_verdict_hash": func(r *HoldoutResult) { r.VerdictSHA256 = "" },
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range bad {
		r := res
		edit(&r)
		if err := RecordHoldoutResult(path, r); !errors.Is(err, ErrInvalidHoldoutResult) {
			t.Errorf("%s: want ErrInvalidHoldoutResult, got %v", name, err)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("refused results must leave the log byte-identical, err=%v", err)
	}
	if err := RecordHoldoutResult(path, res); err != nil {
		t.Fatal(err)
	}
	res.VerdictStatus = "PROVEN_VALID"
	if err := RecordHoldoutResult(path, res); !errors.Is(err, ErrInvalidHoldoutResult) {
		t.Fatalf("a second result for one unlock must be refused, got %v", err)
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
			if err := RecordHoldoutResult(path, res); err != nil {
				t.Fatal(err)
			}
			if _, err := RecordTrial(path, TrialRecord{HypothesisID: "H_W2_AFTER", PreregSHA256: "p", Status: "DEV"}); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, bytes.Join(tamper(wp6Lines(t, path)), nil), 0o600); err != nil {
				t.Fatal(err)
			}
			wp6AssertRefusedUnchanged(t, path, name)
		})
	}
}

func TestW2TrialLogRefusesBlankLinesThatALedgerSkips(t *testing.T) {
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
		if _, err := ReadTrials(path); !errors.Is(err, ErrCorruptLedger) || errors.Is(err, ErrTrialChainBroken) {
			t.Fatalf("%s: a blank trial-log line is a corrupt line, not a broken link, got %v", name, err)
		}
		ledger := filepath.Join(t.TempDir(), "ledger.jsonl")
		if _, err := AppendIdempotent(ledger, LedgerEntry{Date: "2026-12-22", Strategy: "s"}); err != nil {
			t.Fatal(err)
		}
		row, err := os.ReadFile(ledger)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ledger, append(row, blank...), 0o600); err != nil {
			t.Fatal(err)
		}
		if rows, err := ReadLedger(ledger); err != nil || len(rows) != 1 {
			t.Fatalf("%s: ReadLedger skips blank lines, got rows=%d err=%v", name, len(rows), err)
		}
	}
}
