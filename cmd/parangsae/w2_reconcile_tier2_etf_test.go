package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func w2RawCSVCollectArgs(dir, csvDir, symbol string) []string {
	return []string{
		"--from=20241224",
		"--to=20241230",
		"--detail-ty=",
		"--symbols=" + symbol,
		"--krx-raw-dir=" + csvDir,
		"--out-dir=" + filepath.Join(dir, "out"),
		"--stream-out=" + filepath.Join(dir, "s.jsonl"),
	}
}

func TestW2ETFRawCSVWithoutKISFactorFailsClosed(t *testing.T) {
	t.Parallel()
	srv := newWP5Market(t).start()
	dir := t.TempDir()
	csvDir := filepath.Join(dir, "krx")
	if err := os.MkdirAll(csvDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rows := strings.Join([]string{
		"date,open,high,low,close,volume",
		"20241224,116900,117100,116800,117000,9217",
		"20241226,117000,117100,116950,117045,10340",
		"20241227,113100,113200,113000,113095,21000",
		"20241230,113100,113300,113050,113200,8000",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(csvDir, "148070.csv"), []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runCollectWithEnv(w2RawCSVCollectArgs(dir, csvDir, "148070:KRX_ETF"), wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0)), wp5Logger(nil))
	if !errors.Is(err, ErrUnmappedKISAdjFactorJump) {
		t.Fatalf("expected raw CSV ETF bars spanning the 4001 KRW distribution on 2024-12-27 to fail closed, got %v", err)
	}
	if !strings.Contains(err.Error(), "148070") || !strings.Contains(err.Error(), "--kis") {
		t.Fatalf("expected the error to name 148070 and point to --kis, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "s.jsonl")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a stream without the distribution must not be written: %v", statErr)
	}
}

func TestW2ETFWithoutAnyBarsKeepsTheEmptyUniverseError(t *testing.T) {
	t.Parallel()
	srv := newWP5Market(t).start()
	dir := t.TempDir()
	err := runCollectWithEnv(w2RawCSVCollectArgs(dir, dir, "148070:KRX_ETF"), wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0)), wp5Logger(nil))
	if !errors.Is(err, ErrExplicitSymbolWithoutVerifiedBars) || errors.Is(err, ErrUnmappedKISAdjFactorJump) {
		t.Fatalf("expected an ETF without any bars to stay an empty-universe error, got %v", err)
	}
}
