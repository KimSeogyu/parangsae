package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type w2SelectionRun struct {
	market  *wp5Market
	outDir  string
	stream  string
	logs    bytes.Buffer
	kisArgs []string
}

func w2Filing(sym, reportName, rceptNo string) opendart.ListItem {
	return opendart.ListItem{
		CorpCls: "Y", CorpName: "회사" + sym, CorpCode: "00" + sym, StockCode: sym,
		ReportNm: reportName, RceptNo: rceptNo, RceptDt: rceptNo[:8],
	}
}

func newW2SelectionRun(t *testing.T, filings ...opendart.ListItem) *w2SelectionRun {
	t.Helper()
	dir := t.TempDir()
	run := &w2SelectionRun{market: newWP5Market(t), outDir: filepath.Join(dir, "cache"), stream: filepath.Join(dir, "ds", "manifest.json"), kisArgs: []string{"--kis"}}
	run.market.filings = filings
	for _, f := range filings {
		run.market.corpCodes[f.StockCode] = f.CorpCode
		run.market.kisRows[f.StockCode] = wp5FlatRows(timeline.MakeDate(2024, time.January, 2), timeline.MakeDate(2024, time.December, 30), 10_000)
	}
	return run
}

func (run *w2SelectionRun) collect(t *testing.T, extra ...string) error {
	t.Helper()
	args := append([]string{
		"--from=20240102",
		"--to=20241231",
		"--detail-ty=D004",
		"--cache-dir=" + run.outDir,
		"--out-dir=" + filepath.Dir(run.stream),
		"--manifest-out=" + run.stream,
	}, run.kisArgs...)
	srv := run.market.start()
	return runCollectWithEnv(append(args, extra...), wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0)), wp5Logger(&run.logs))
}

func w2RequireNoStream(t *testing.T, path string) {
	t.Helper()
	wp5EnsureNoFile(t, path)
}

func TestW2ReportNameRegexLimitsDocumentsAndBars(t *testing.T) {
	t.Parallel()
	run := newW2SelectionRun(t,
		w2Filing("005930", "공개매수신고서", "20240305000001"),
		w2Filing("000660", "공개매수결과보고서", "20240306000001"),
		w2Filing("005930", "공개매수설명서", "20240307000001"),
	)
	if err := run.collect(t, "--report-name-regex=^(\\[[^]]+\\])?공개매수신고서$"); err != nil {
		t.Fatal(err)
	}
	facts, meta := wp5ReadManifestFacts(t, run.stream)
	if got := strings.Join(wp5DisclosureRceptNos(facts), ","); got != "20240305000001" {
		t.Fatalf("expected only the matching filing in the dataset, got %q", got)
	}
	if n := run.market.chartCallCount("000660"); n != 0 || len(wp5BarDates(facts, meta.Interner, "000660")) != 0 {
		t.Fatalf("a symbol without a matching filing must not be fetched, got %d chart calls", n)
	}
	docs, err := filepath.Glob(filepath.Join(run.outDir, "dart_docs", "*.zip"))
	if err != nil || len(docs) != 1 || filepath.Base(docs[0]) != "20240305000001.zip" {
		t.Fatalf("expected only the matching document on disk, got %v err=%v", docs, err)
	}
	listed, err := os.ReadFile(filepath.Join(run.outDir, "dart_d004_20240102_20241231.json"))
	if err != nil || !strings.Contains(string(listed), "20240306000001") {
		t.Fatalf("the saved OpenDART list must keep the filings the filter left out, err=%v", err)
	}
	if !strings.Contains(run.logs.String(), "report name filter applied") || !strings.Contains(run.logs.String(), "공개매수결과보고서") {
		t.Fatalf("expected the excluded report names in the log, got %s", run.logs.String())
	}
}

func TestW2InvalidSelectionFlagsExitTwoBeforeAnyRequest(t *testing.T) {
	t.Parallel()
	for _, extra := range [][]string{
		{"--report-name-regex=("},
		{"--event-window=20"},
		{"--event-window=0:20"},
		{"--event-window=20:0"},
		{"--event-window=-1:20"},
		{"--event-window=20:x"},
		{"--event-window=20:20", "--fchart"},
		{"--event-window=20:20", "--krx-raw-dir=/nonexistent"},
	} {
		t.Run(strings.Join(extra, " "), func(t *testing.T) {
			run := newW2SelectionRun(t, w2Filing("005930", "공개매수신고서", "20240305000001"))
			err := run.collect(t, extra...)
			var exitErr collectExitError
			if !errors.As(err, &exitErr) || exitErr.code != 2 {
				t.Fatalf("expected exit code 2, got %v", err)
			}
			if _, statErr := os.Stat(run.outDir); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("invalid flags must be refused before anything is collected: %v", statErr)
			}
		})
	}
}
