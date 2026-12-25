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
	streamLink := symlinkTo(t, f.dev, filepath.Join(f.dir, "dev_link.json"))
	freshLog := filepath.Join(f.dir, "fresh.jsonl")
	receipt := filepath.Join(f.dir, "receipt.json")
	danglingLink := symlinkTo(t, filepath.Join(f.dir, "absent.json"), filepath.Join(t.TempDir(), "dangling.json"))
	for name, extra := range map[string][]string{
		"receipt over scratch log":           {"--receipt-out=" + scratch},
		"receipt over a log not yet written": {"--scratch-trial-log=" + freshLog, "--receipt-out=" + freshLog},
		"receipt over manifest":              {"--receipt-out=" + f.dev},
		"receipt over respelled manifest":    {"--receipt-out=" + f.dir + "/research/../dev_ds/manifest.json"},
		"receipt over link to manifest":      {"--receipt-out=" + streamLink},
		"receipt over holdout manifest":      {"--holdout-manifest=" + f.hold, "--receipt-out=" + f.hold},
		"receipt over prereg":                {"--receipt-out=" + f.prereg},
		"receipt over report":                {"--receipt-out=" + receipt, "--report-html=" + receipt},
		"receipt over report in other case":  {"--receipt-out=" + receipt, "--report-html=" + filepath.Join(f.dir, "Receipt.json")},
		"receipt over dev report":            {"--receipt-out=" + receipt, "--dev-report-out=" + receipt, "--family-trials=1"},
		"dev report over manifest":           {"--dev-report-out=" + f.dev, "--family-trials=1"},
		"report over manifest":               {"--report-html=" + f.dev},
		"receipt through a dangling link":    {"--receipt-out=" + danglingLink},
		"report above a missing directory":   {"--report-html=" + f.dir + "/missing/../report.html"},
	} {
		t.Run(name, func(t *testing.T) {
			args := append([]string{
				"court", "--strategy=tender", "--asset-class=KRX_EQUITY", "--hypothesis=H_COLLISION",
				"--prereg=" + f.prereg, "--dev-manifest=" + f.dev, "--scratch-trial-log=" + scratch,
				"--initial-capital=KRW:100000000", "--reporting-currency=KRW",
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
				"court", "--strategy=tender", "--asset-class=KRX_EQUITY", "--hypothesis=H_PREREG_DIR",
				"--prereg=" + f.prereg, "--dev-manifest=" + f.dev, "--receipt-out=" + out,
				"--initial-capital=KRW:100000000", "--reporting-currency=KRW",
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
		"prereg directory":     filepath.Join(dir, "research", "prereg", "out_ds", "manifest.json"),
		"input in other words": dir + "/research/../in.csv",
		"dangling link":        symlinkTo(t, filepath.Join(dir, "absent.json"), filepath.Join(t.TempDir(), "dangling.json")),
		"missing directory":    dir + "/missing/../out.json",
	} {
		t.Run(name, func(t *testing.T) {
			requireRefusedWithoutTouchingFiles(t, dir, []string{
				"import", "--source=csv", "--asset-class=US_EQUITY", "--venue=US", "--market-type=equity", "--board=US",
				"--input=" + in, "--out-dir=" + filepath.Join(dir, "out_ds"), "--manifest-out=" + out, "--symbol=SPY",
			})
		})
	}
}

func TestCompareRefusesAReportPathThatNamesAnotherFileOfTheRun(t *testing.T) {
	f := wp6NewCourtFixture(t)
	scratch := filepath.Join(f.dir, "scratch.jsonl")
	for name, out := range map[string]string{
		"manifest":         f.dev,
		"prereg":           f.prereg,
		"scratch log":      scratch,
		"prereg directory": filepath.Join(filepath.Dir(f.prereg), "compare.html"),
	} {
		t.Run(name, func(t *testing.T) {
			requireRefusedWithoutTouchingFiles(t, f.dir, []string{
				"compare", "--strategies=tender", "--asset-class=KRX_EQUITY", "--dev-manifest=" + f.dev,
				"--initial-capital=KRW:100000000", "--reporting-currency=KRW",
				"--prereg=" + f.prereg, "--scratch-trial-log=" + scratch, "--report-html=" + out,
			})
		})
	}
}

func TestCompareRefusesAnExplicitlyBlankPath(t *testing.T) {
	t.Parallel()
	manifest := buildWave1CETFManifest(t, filepath.Join(t.TempDir(), "etf_ds"))
	for _, blank := range []string{"--report-html=", "--report-html= ", "--scratch-trial-log=", "--scratch-trial-log= "} {
		if rc := run([]string{
			"compare", "--strategies=etf_equal_weight", "--asset-class=KRX_EQUITY", "--dev-manifest=" + manifest,
			"--initial-capital=KRW:100000000", "--reporting-currency=KRW", blank,
		}); rc != 2 {
			t.Errorf("%q exit=%d, want 2", blank, rc)
		}
	}
}
