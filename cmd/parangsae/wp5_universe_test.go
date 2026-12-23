package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWP5ExplicitSymbolWithoutVerifiedBarsFailsClosed(t *testing.T) {
	t.Parallel()
	m := newWP5Market(t)
	m.kisRows["069500"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 16), timeline.MakeDate(2024, time.December, 20), 35_000)
	srv := m.start()
	dir := t.TempDir()
	streamPath := filepath.Join(dir, "s.jsonl")
	err := runCollectWithEnv([]string{
		"--from=20241216",
		"--to=20241220",
		"--detail-ty=",
		"--symbols=069500:KRX_ETF,148070:KRX_ETF",
		"--kis",
		"--out-dir=" + filepath.Join(dir, "out"),
		"--stream-out=" + streamPath,
	}, wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0)), wp5Logger(nil))
	if !errors.Is(err, ErrExplicitSymbolWithoutVerifiedBars) || !strings.Contains(err.Error(), "148070") {
		t.Fatalf("expected explicit --symbols entry without verified bars to fail closed, got %v", err)
	}
	if _, statErr := os.Stat(streamPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a shrunken universe stream must not be written: %v", statErr)
	}
}

func TestWP5FChartOnlySymbolWithoutCorpActionsFailsClosed(t *testing.T) {
	t.Parallel()
	m := newWP5Market(t)
	m.fchartXML["005930"] = `<chartdata symbol="005930"><item data="20241216|50000|50500|49500|50000|100000"/><item data="20241217|50000|50500|49500|50100|100000"/></chartdata>`
	srv := m.start()
	dir := t.TempDir()
	err := runCollectWithEnv([]string{
		"--from=20241216",
		"--to=20241220",
		"--detail-ty=",
		"--symbols=005930:KRX_KOSPI",
		"--fchart",
		"--out-dir=" + filepath.Join(dir, "out"),
		"--stream-out=" + filepath.Join(dir, "s.jsonl"),
	}, wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0)), wp5Logger(nil))
	if !errors.Is(err, ErrFChartWithoutCorpActions) {
		t.Fatalf("expected adjusted-only fchart bars without an OpenDART split history to fail closed, got %v", err)
	}
}
