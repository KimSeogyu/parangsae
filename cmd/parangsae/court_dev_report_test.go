package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/forward"
)

type devReportFile struct {
	Status       string  `json:"status"`
	TrialsM      int     `json:"cumulative_trials_m"`
	FamilyTrials int     `json:"family_trials"`
	FamilyDSR    float64 `json:"family_dsr"`
	Provenance   struct {
		TrialLog struct {
			RecordSHA256 string `json:"record_sha256"`
		} `json:"trial_log"`
	} `json:"provenance"`
	RealizedRisk *struct {
		AnnualVolatility float64 `json:"annual_volatility"`
		MaxDrawdown      float64 `json:"max_drawdown"`
	} `json:"realized_risk"`
	DailyEquity []struct {
		Date        string `json:"date"`
		EquityTicks int64  `json:"equity_ticks"`
	} `json:"daily_equity"`
}

func readDevReport(t *testing.T, path string) devReportFile {
	t.Helper()
	var r devReportFile
	if err := json.Unmarshal(wp6FileBytes(t, path), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestCourtDevReportJudgesEveryFamilyMemberAtTheSameTrialCount(t *testing.T) {
	f := wp6NewCourtFixture(t)
	out := func(name string) string { return filepath.Join(f.dir, name) }
	if rc := f.court("H_FAMILY_1", "--receipt-out="+out("r1.json"), "--dev-report-out="+out("d1.json"), "--family-trials=11"); rc != 3 {
		t.Fatalf("first family member exit %d, want 3 (DEV_PASS)", rc)
	}
	if rc := f.court("H_FAMILY_2", "--idle-rate-bps=100000", "--dev-report-out="+out("refuted.json"), "--family-trials=11"); rc != 1 {
		t.Fatalf("refuted family member exit %d, want 1", rc)
	}
	if rc := f.court("H_FAMILY_3", "--dev-report-out="+out("d3.json"), "--family-trials=11"); rc != 3 {
		t.Fatalf("third family member exit %d, want 3 (DEV_PASS)", rc)
	}
	first, third := readDevReport(t, out("d1.json")), readDevReport(t, out("d3.json"))
	if first.TrialsM != 1 || third.TrialsM != 3 || first.FamilyTrials != 11 || third.FamilyTrials != 11 || first.FamilyDSR != third.FamilyDSR || first.FamilyDSR <= 0 {
		t.Fatalf("the same run must get the same family DSR at M=1 and M=3: %+v / %+v", first, third)
	}
	rows, err := forward.ReadTrials(f.canonical)
	if err != nil || len(rows) != 3 {
		t.Fatalf("a dev report must not add or drop trials: %d rows, err=%v", len(rows), err)
	}
	if first.Provenance.TrialLog.RecordSHA256 != rows[0].RecordSHA256 {
		t.Fatalf("report anchors %s, trial row is %s", first.Provenance.TrialLog.RecordSHA256, rows[0].RecordSHA256)
	}
	if refuted := readDevReport(t, out("refuted.json")); refuted.Status != "REFUTED" || refuted.RealizedRisk == nil || len(refuted.DailyEquity) == 0 {
		t.Fatalf("a refuted run must still report its realized risk: %+v", refuted)
	}
	plain := wp6NewCourtFixture(t)
	if rc := plain.court("H_FAMILY_1", "--receipt-out="+filepath.Join(plain.dir, "r1.json")); rc != 3 {
		t.Fatalf("run without a dev report exit %d, want 3", rc)
	}
	if !bytes.Equal(wp6FileBytes(t, out("r1.json")), wp6FileBytes(t, filepath.Join(plain.dir, "r1.json"))) {
		t.Fatal("asking for a dev report changed the receipt bytes")
	}
}

func TestCourtRefusesHalfOfTheDevReportFlagsBeforeRecordingATrial(t *testing.T) {
	f := wp6NewCourtFixture(t)
	report := filepath.Join(f.dir, "d.json")
	for _, extra := range [][]string{
		{"--dev-report-out=" + report},
		{"--family-trials=11"},
		{"--dev-report-out=" + report, "--family-trials=0"},
		{"--dev-report-out=" + report, "--family-trials=-3"},
		{"--family-trials=-3"},
	} {
		if rc := f.court("H_FAMILY_FLAGS", extra...); rc != 2 {
			t.Fatalf("%v exit %d, want 2", extra, rc)
		}
	}
	wp6AssertAbsent(t, report)
	wp6AssertAbsent(t, f.canonical)
}
