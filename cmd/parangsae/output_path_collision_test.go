package main

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"testing"
)

func fileContents(t *testing.T, root string) map[string]string {
	t.Helper()
	out := make(map[string]string)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		out[p] = string(wp6FileBytes(t, p))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func requireRefusedWithoutTouchingFiles(t *testing.T, dir string, args []string) {
	t.Helper()
	before := fileContents(t, dir)
	if rc := run(args); rc != 2 {
		t.Errorf("%v exit=%d, want 2", args, rc)
	}
	if after := fileContents(t, dir); !maps.Equal(before, after) {
		t.Errorf("%v changed files although an output path collides", args)
	}
}

func TestCourtRefusesAnOutputPathThatNamesAnotherFileOfTheRun(t *testing.T) {
	f := wp6NewCourtFixture(t)
	scratch := filepath.Join(f.dir, "scratch.jsonl")
	if rc := f.court("H_COLLISION_SETUP", "--scratch-trial-log="+scratch); rc != exitUncountedPass {
		t.Fatalf("setup: scratch run exit=%d", rc)
	}
	streamLink := symlinkTo(t, f.dev, filepath.Join(f.dir, "dev_link.jsonl"))
	freshLog := filepath.Join(f.dir, "fresh.jsonl")
	receipt := filepath.Join(f.dir, "receipt.json")
	danglingLink := symlinkTo(t, filepath.Join(f.dir, "absent.json"), filepath.Join(t.TempDir(), "dangling.json"))
	for name, extra := range map[string][]string{
		"receipt over scratch log":           {"--receipt-out=" + scratch},
		"receipt over a log not yet written": {"--scratch-trial-log=" + freshLog, "--receipt-out=" + freshLog},
		"receipt over stream":                {"--receipt-out=" + f.dev},
		"receipt over respelled stream":      {"--receipt-out=" + f.dir + "/research/../dev.jsonl"},
		"receipt over link to stream":        {"--receipt-out=" + streamLink},
		"receipt over holdout stream":        {"--holdout-stream=" + f.hold, "--receipt-out=" + f.hold},
		"receipt over prereg":                {"--receipt-out=" + f.prereg},
		"receipt over report":                {"--receipt-out=" + receipt, "--report-html=" + receipt},
		"receipt over report in other case":  {"--receipt-out=" + receipt, "--report-html=" + filepath.Join(f.dir, "Receipt.json")},
		"receipt over dev report":            {"--receipt-out=" + receipt, "--dev-report-out=" + receipt, "--family-trials=1"},
		"dev report over stream":             {"--dev-report-out=" + f.dev, "--family-trials=1"},
		"report over stream":                 {"--report-html=" + f.dev},
		"receipt through a dangling link":    {"--receipt-out=" + danglingLink},
		"report above a missing directory":   {"--report-html=" + f.dir + "/missing/../report.html"},
	} {
		t.Run(name, func(t *testing.T) {
			args := append([]string{
				"court", "--strategy=tender", "--hypothesis=H_COLLISION", "--prereg=" + f.prereg, "--stream=" + f.dev, "--scratch-trial-log=" + scratch,
			}, extra...)
			requireRefusedWithoutTouchingFiles(t, f.dir, args)
		})
	}
}

func TestCourtRefusesAnOutputPathInsideAPreregDirectory(t *testing.T) {
	f := wp6NewCourtFixture(t)
	if rc := f.court("H_PREREG_DIR_SETUP"); rc != 3 {
		t.Fatalf("setup: canonical run exit=%d, want 3", rc)
	}
	preregDir := filepath.Dir(f.prereg)
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkOut := symlinkTo(t, outside, filepath.Join(preregDir, "link.json"))
	dirLink := symlinkTo(t, preregDir, filepath.Join(t.TempDir(), "prereg_link"))
	for name, out := range map[string]string{
		"canonical log":           f.canonical,
		"new file":                filepath.Join(preregDir, "receipt.json"),
		"new subdirectory":        filepath.Join(preregDir, "out", "receipt.json"),
		"through a linked parent": filepath.Join(dirLink, "receipt.json"),
		"link leading outside":    linkOut,
	} {
		t.Run(name, func(t *testing.T) {
			requireRefusedWithoutTouchingFiles(t, f.dir, []string{
				"court", "--strategy=tender", "--hypothesis=H_PREREG_DIR", "--prereg=" + f.prereg, "--stream=" + f.dev, "--receipt-out=" + out,
			})
		})
	}
}

func TestImportRefusesToReplaceItsInputOrWriteIntoAPreregDirectory(t *testing.T) {
	t.Parallel()
	dir := courtTestRepo(t, "github.com/KimSeogyu/parangsae")
	in := filepath.Join(dir, "in.csv")
	if err := os.WriteFile(in, []byte("date,open,high,low,close,volume\n2024-01-02,100,102,99,101,50000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string]string{
		"input":                in,
		"link to input":        symlinkTo(t, in, filepath.Join(dir, "in_link.csv")),
		"prereg directory":     filepath.Join(dir, "research", "prereg", "out.jsonl"),
		"input in other words": dir + "/research/../in.csv",
		"dangling link":        symlinkTo(t, filepath.Join(dir, "absent.jsonl"), filepath.Join(t.TempDir(), "dangling.jsonl")),
		"missing directory":    dir + "/missing/../out.jsonl",
	} {
		t.Run(name, func(t *testing.T) {
			requireRefusedWithoutTouchingFiles(t, dir, []string{
				"import", "--format=csv", "--input=" + in, "--output=" + out, "--symbol=SPY", "--market=US",
			})
		})
	}
}

func TestCompareRefusesAReportPathThatNamesAnotherFileOfTheRun(t *testing.T) {
	f := wp6NewCourtFixture(t)
	scratch := filepath.Join(f.dir, "scratch.jsonl")
	for name, out := range map[string]string{
		"stream":           f.dev,
		"prereg":           f.prereg,
		"scratch log":      scratch,
		"prereg directory": filepath.Join(filepath.Dir(f.prereg), "compare.html"),
	} {
		t.Run(name, func(t *testing.T) {
			requireRefusedWithoutTouchingFiles(t, f.dir, []string{
				"compare", "--strategies=tender", "--stream=" + f.dev, "--prereg=" + f.prereg, "--scratch-trial-log=" + scratch, "--report-html=" + out,
			})
		})
	}
}

func TestCompareRefusesAnExplicitlyBlankPath(t *testing.T) {
	t.Parallel()
	stream := buildWave1CETFStreamFile(t, t.TempDir())
	for _, blank := range []string{"--report-html=", "--report-html= ", "--scratch-trial-log=", "--scratch-trial-log= "} {
		if rc := run([]string{"compare", "--strategies=etf_equal_weight", "--market=KRX_ETF", "--stream=" + stream, blank}); rc != 2 {
			t.Errorf("%q exit=%d, want 2", blank, rc)
		}
	}
}
