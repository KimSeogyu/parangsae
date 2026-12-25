package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func w2FChartXML(rows ...string) string {
	var sb strings.Builder
	sb.WriteString(`<chartdata symbol="008000">`)
	for _, r := range rows {
		fmt.Fprintf(&sb, `<item data="%s"/>`, r)
	}
	sb.WriteString("</chartdata>")
	return sb.String()
}

func w2KISAndFChartRun(t *testing.T, xml string) (string, error) {
	t.Helper()
	m := newWP5Market(t)
	m.kisRows["008000"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 16), timeline.MakeDate(2024, time.December, 20), 50_000)
	m.corpCodes["008000"] = "00126380"
	m.fchartXML["008000"] = xml
	srv := m.start()
	dir := t.TempDir()
	dsDir := filepath.Join(dir, "ds")
	manifestPath := filepath.Join(dsDir, "manifest.json")
	return manifestPath, runCollectWithEnv([]string{
		"--from=20241216",
		"--to=20241220",
		"--detail-ty=",
		"--symbols=008000:KOSPI",
		"--kis",
		"--fchart",
		"--cache-dir=" + filepath.Join(dir, "cache"),
		"--out-dir=" + dsDir,
		"--manifest-out=" + manifestPath,
	}, wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0)), wp5Logger(nil))
}

func TestW2OldInvalidFChartRowDoesNotBlockTheRequestedWindow(t *testing.T) {
	t.Parallel()
	manifestPath, err := w2KISAndFChartRun(t, w2FChartXML(
		"20060221|905|901|890|910|1000",
		"20241213|50000|50100|49900|50000|50000",
		"20241216|50000|50100|49900|50000|50000",
	))
	if err != nil {
		t.Fatalf("an invalid 2006 fchart row must not block a 2024-12-16..20 window: %v", err)
	}
	facts, meta := wp5ReadManifestFacts(t, manifestPath)
	if dates := wp5BarDates(facts, meta.Interner, "008000"); len(dates) != 5 {
		t.Fatalf("expected the 5 KIS sessions, got %v", dates)
	}
}

func TestW2InvalidFChartRowInsideTheWindowStillFails(t *testing.T) {
	t.Parallel()
	manifestPath, err := w2KISAndFChartRun(t, w2FChartXML(
		"20241213|50000|50100|49900|50000|50000",
		"20241216|905|901|890|910|1000",
	))
	if err == nil {
		t.Fatal("expected an invalid fchart row inside the window to fail collect")
	}
	wp5EnsureNoFile(t, manifestPath)
}
