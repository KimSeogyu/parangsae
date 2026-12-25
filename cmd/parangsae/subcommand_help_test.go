package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSubcommandHelpExitsZero(t *testing.T) {
	for _, name := range []string{"collect", "court", "live", "emergency-flatten", "import", "compare", "export-jsonl"} {
		rc, stderr := runCapturingStderr(t, name, "--help")
		if rc != 0 || !strings.Contains(stderr, "Usage of "+name) {
			t.Errorf("%s --help exit=%d, want 0 with its usage:\n%s", name, rc, stderr)
		}
	}
}

func TestUnknownFlagStillExitsTwo(t *testing.T) {
	for _, name := range []string{"collect", "court", "live", "emergency-flatten", "import", "compare", "export-jsonl"} {
		if rc, _ := runCapturingStderr(t, name, "--no-such-flag"); rc != 2 {
			t.Errorf("%s --no-such-flag exit=%d, want 2", name, rc)
		}
	}
}

func TestCourtHelpListsTheReportFlag(t *testing.T) {
	if _, stderr := runCapturingStderr(t, "court", "--help"); !strings.Contains(stderr, "-report-html") {
		t.Fatalf("court --help omits --report-html:\n%s", stderr)
	}
}

func TestCourtRefusesABlankReportPathBeforeRecordingATrial(t *testing.T) {
	f := wp6NewCourtFixture(t)
	for _, blank := range []string{"--report-html=", "--report-html= "} {
		if rc := f.court("H_BLANK_REPORT", blank); rc != 2 {
			t.Errorf("%q exit=%d, want 2", blank, rc)
		}
	}
	wp6AssertAbsent(t, f.canonical)
}

func TestCourtWritesTheReportOfARefutedRun(t *testing.T) {
	f := wp6NewCourtFixture(t)
	report := filepath.Join(f.dir, "refuted.html")
	if rc := f.court("H_REFUTED_REPORT", "--strategy=rights", "--report-html", report); rc != 1 {
		t.Fatalf("refuted run exit=%d, want 1", rc)
	}
	html, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(html), "REFUTED") {
		t.Fatal("the report of a refuted run must state its verdict")
	}
}
