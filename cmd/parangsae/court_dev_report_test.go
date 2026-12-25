package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/forward"
)

func readDevReportV2(t *testing.T, path string) court.DevReportV2 {
	t.Helper()
	var r court.DevReportV2
	if err := json.Unmarshal(wp6FileBytes(t, path), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func normalizedReceiptBytes(t *testing.T, path string) []byte {
	t.Helper()
	var r forward.SignedReceiptV2
	if err := json.Unmarshal(wp6FileBytes(t, path), &r); err != nil {
		t.Fatal(err)
	}
	r.Payload.IssuedAt = ""
	r.SignatureBase64 = ""
	if r.Payload.TrialLogAnchor != nil {
		if r.Payload.TrialLogAnchor.RecordSHA256 == "" {
			t.Fatalf("expected trial log anchor sha256: %+v", r.Payload.TrialLogAnchor)
		}
		r.Payload.TrialLogAnchor.RecordSHA256 = ""
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCourtDevReportJudgesEveryFamilyMemberAtTheSameTrialCount(t *testing.T) {
	f := wp6NewCourtFixture(t)
	highFeeSpecDir := wp6SpecDirWithKRXTakerFee(t, 2_000)
	out := func(name string) string { return filepath.Join(f.dir, name) }
	if rc := f.court("H_FAMILY_1", "--receipt-out="+out("r1.json"), "--dev-report-out="+out("d1.json"), "--family-trials=11"); rc != 3 {
		t.Fatalf("first family member exit %d, want 3 (DEV_PASS)", rc)
	}
	if rc := f.court("H_FAMILY_2", "--spec-dir="+highFeeSpecDir, "--dev-report-out="+out("refuted.json"), "--family-trials=11"); rc != 1 {
		t.Fatalf("refuted family member exit %d, want 1", rc)
	}
	if rc := f.court("H_FAMILY_3", "--receipt-out="+out("r3.json"), "--dev-report-out="+out("d3.json"), "--family-trials=11"); rc != 3 {
		t.Fatalf("third family member exit %d, want 3 (DEV_PASS)", rc)
	}
	first, third := readDevReportV2(t, out("d1.json")), readDevReportV2(t, out("d3.json"))
	if wp6ReceiptM(t, out("r1.json")) != 1 || wp6ReceiptM(t, out("r3.json")) != 3 || first.FamilyTrials != 11 || third.FamilyTrials != 11 || first.FamilyDSR != third.FamilyDSR || first.FamilyDSR == "" {
		t.Fatalf("the same run must get the same family DSR at M=1 and M=3: %+v / %+v", first, third)
	}
	tlog, err := forward.ReadTrialLog(f.canonical)
	if err != nil || len(tlog.TrialsV2) != 3 {
		t.Fatalf("a dev report must not add or drop trials: %d rows, err=%v", len(tlog.TrialsV2), err)
	}
	if refuted := readDevReportV2(t, out("refuted.json")); refuted.Status != "REFUTED" || refuted.RealizedRisk == nil || len(refuted.EquityCurve) == 0 {
		t.Fatalf("a refuted run must still report its realized risk: %+v", refuted)
	}
	plain := wp6NewCourtFixture(t)
	plain.dev = f.dev
	if rc := plain.court("H_FAMILY_1", "--receipt-out="+filepath.Join(plain.dir, "r1.json")); rc != 3 {
		t.Fatalf("run without a dev report exit %d, want 3", rc)
	}
	b1 := normalizedReceiptBytes(t, out("r1.json"))
	b2 := normalizedReceiptBytes(t, filepath.Join(plain.dir, "r1.json"))
	if !bytes.Equal(b1, b2) {
		t.Fatalf("asking for a dev report changed the receipt payload:\ngot:  %s\nwant: %s", b1, b2)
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
