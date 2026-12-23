package tender

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
)

var realDataDir = flag.String("realdata", "", "path to data/real_run for the cached D004 golden test")

func assertExcerptIsVerbatim(t *testing.T, rceptNo, plainText string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "filings", rceptNo+".txt"))
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	filed := map[string]bool{}
	for line := range strings.SplitSeq(plainText, "\n") {
		filed[line] = true
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if !filed[line] && line != "" {
			t.Errorf("%s: excerpt line is not in the filing: %q", rceptNo, line)
		}
	}
}

func TestRealDataD004CorpusMatchesGolden(t *testing.T) {
	if *realDataDir == "" {
		t.Skip("real-data golden test: pass -args -realdata=<data/real_run>")
	}
	offers, results := loadGoldenTable(t, "d004_offers.tsv"), loadGoldenTable(t, "d004_results.tsv")
	parsed := map[string]bool{}
	for _, dir := range []string{
		filepath.Join(*realDataDir, "tender_cache", "dart_docs"),
		filepath.Join(*realDataDir, "..", "campaign_20261222", "tender", "dart_docs"),
	} {
		archives, err := filepath.Glob(filepath.Join(dir, "*.zip"))
		if err != nil || len(archives) == 0 {
			t.Fatalf("no cached D004 archives in %s: %v", dir, err)
		}
		for _, archive := range archives {
			rceptNo := strings.TrimSuffix(filepath.Base(archive), ".zip")
			row := offers[rceptNo]
			if row == nil {
				row = results[rceptNo]
			}
			if row == nil {
				t.Errorf("%s: no golden row", archive)
				continue
			}
			plainText, err := opendart.ReadZipPlainText(archive)
			if err != nil {
				t.Fatalf("%s: %v", archive, err)
			}
			assertExcerptIsVerbatim(t, rceptNo, plainText)
			assertGoldenRow(t, row, parsedColumns(t, goldenInput(row, plainText)))
			parsed[rceptNo] = true
		}
	}
	if want := len(offers) + len(results); len(parsed) != want {
		t.Errorf("parsed %d distinct filings, golden tables hold %d", len(parsed), want)
	}
}
