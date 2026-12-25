package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

func wp5PartialSessionMarket(t *testing.T) *wp5Market {
	m := newWP5Market(t)
	rows := wp5FlatRows(timeline.MakeDate(2024, time.December, 20), timeline.MakeDate(2024, time.December, 26), 50_000)
	rows = append(rows, wp5KISRow{date: timeline.MakeDate(2024, time.December, 27), open: 50_000, high: 50_200, low: 49_900, rawClose: 50_100, adjClose: 50_050, volume: 349})
	m.kisRows["005930"] = rows
	m.corpCodes["005930"] = "00126380"
	return m
}

func TestWP5CollectDropsInSessionKISBarAndRecordsCollectionTime(t *testing.T) {
	t.Parallel()
	m := wp5PartialSessionMarket(t)
	srv := m.start()
	now := wp5KST(2024, time.December, 27, 10, 0)
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	dsDir := filepath.Join(dir, "ds")
	err := runCollectWithEnv([]string{
		"--from=20241220",
		"--to=20241227",
		"--detail-ty=",
		"--symbols=005930:KOSPI",
		"--kis",
		"--cache-dir=" + cacheDir,
		"--out-dir=" + dsDir,
	}, wp5Env(t, srv, now), wp5Logger(nil))
	if err != nil {
		t.Fatalf("collect failed: %v", err)
	}
	facts, meta := wp5ReadManifestFacts(t, filepath.Join(dsDir, "manifest.json"))
	for _, d := range wp5BarDates(facts, meta.Interner, "005930") {
		if d == "2024-12-27" {
			t.Fatalf("in-session 2024-12-27 bar collected at 10:00 KST was written to the stream as a daily bar")
		}
	}
	raw, err := os.ReadFile(filepath.Join(cacheDir, "kis_dual", "005930.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cached []kis.DualDailyBar
	if err := json.Unmarshal(raw, &cached); err != nil {
		t.Fatal(err)
	}
	if len(cached) == 0 {
		t.Fatal("expected finished sessions in kis_dual cache")
	}
	for _, db := range cached {
		if db.Bar.Date == timeline.MakeDate(2024, time.December, 27) {
			t.Fatalf("in-session bar persisted into kis_dual cache: %+v", db)
		}
	}
	recRaw, err := os.ReadFile(filepath.Join(cacheDir, "kis_dual", "005930.collected.json"))
	if err != nil {
		t.Fatalf("expected kis_dual collection record: %v", err)
	}
	var rec barCacheRecord
	if err := json.Unmarshal(recRaw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.CollectedAtUs != timeline.UtcMicros(now.UnixMicro()) || rec.From != timeline.MakeDate(2024, time.December, 20) || rec.To != timeline.MakeDate(2024, time.December, 27) {
		t.Fatalf("unexpected collection record %+v", rec)
	}
}

func wp5WriteBarCache[T any](t *testing.T, cacheDir, dir, sym string, bars []T, rec *barCacheRecord) {
	t.Helper()
	raw, err := json.Marshal(bars)
	if err != nil {
		t.Fatal(err)
	}
	if err := forward.WriteFileAtomic(filepath.Join(cacheDir, dir, sym+".json"), raw, 0o600, 0o755); err != nil {
		t.Fatal(err)
	}
	if rec == nil {
		return
	}
	sum := sha256.Sum256(raw)
	rec.BarsSHA256 = hex.EncodeToString(sum[:])
	recRaw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := forward.WriteFileAtomic(filepath.Join(cacheDir, dir, sym+".collected.json"), recRaw, 0o600, 0o755); err != nil {
		t.Fatal(err)
	}
}

func wp5PartialSessionCacheBars(t *testing.T) []kis.DualDailyBar {
	var bars []kis.DualDailyBar
	for _, r := range wp5PartialSessionMarket(t).kisRows["005930"] {
		bars = append(bars, wp5Dual(t, "005930", spec.BoardKOSPI, r.date, r.open, r.high, r.low, r.rawClose, r.volume, r.adjClose))
	}
	return bars
}

func wp5InSessionCacheRun(t *testing.T, now time.Time) (string, error) {
	t.Helper()
	m := newWP5Market(t)
	m.corpCodes["005930"] = "00126380"
	srv := m.start()
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	dsDir := filepath.Join(dir, "ds")
	wp5WriteBarCache(t, cacheDir, "kis_dual", "005930", wp5PartialSessionCacheBars(t), &barCacheRecord{
		CollectedAtUs: timeline.UtcMicros(wp5KST(2024, time.December, 27, 9, 21).UnixMicro()),
		From:          timeline.MakeDate(2024, time.December, 20),
		To:            timeline.MakeDate(2024, time.December, 27),
	})
	return filepath.Join(dsDir, "manifest.json"), runCollectWithEnv([]string{
		"--from=20241220",
		"--to=20241227",
		"--detail-ty=",
		"--symbols=005930:KOSPI",
		"--cache-dir=" + cacheDir,
		"--out-dir=" + dsDir,
	}, wp5Env(t, srv, now), wp5Logger(nil))
}

func TestWP5CachedInSessionKISBarIsDroppedOnReread(t *testing.T) {
	t.Parallel()
	manifestPath, err := wp5InSessionCacheRun(t, wp5KST(2024, time.December, 27, 10, 0))
	if err != nil {
		t.Fatalf("collect from cache during the same session failed: %v", err)
	}
	facts, meta := wp5ReadManifestFacts(t, manifestPath)
	dates := wp5BarDates(facts, meta.Interner, "005930")
	if len(dates) != 4 {
		t.Fatalf("expected the 4 finished sessions 2024-12-20..26 from cache, got %v", dates)
	}
	for _, d := range dates {
		if d == "2024-12-27" {
			t.Fatalf("cached bar fetched at 09:21 KST on its own session was replayed as a daily bar: %v", dates)
		}
	}
}

func TestWP5CacheMissingASessionFinalAtCollectionFailsClosed(t *testing.T) {
	t.Parallel()
	manifestPath, err := wp5InSessionCacheRun(t, wp5KST(2024, time.December, 30, 12, 0))
	if !errors.Is(err, ErrBarCacheWindowNotCovered) {
		t.Fatalf("expected a cache collected before the 2024-12-27 close to fail closed once that session is final, got %v", err)
	}
	wp5EnsureNoFile(t, manifestPath)
}

func TestWP5KISDualCacheWithoutCollectionRecordFailsClosed(t *testing.T) {
	t.Parallel()
	m := newWP5Market(t)
	m.corpCodes["005930"] = "00126380"
	srv := m.start()
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	dsDir := filepath.Join(dir, "ds")
	wp5WriteBarCache(t, cacheDir, "kis_dual", "005930", wp5PartialSessionCacheBars(t), nil)
	err := runCollectWithEnv([]string{
		"--from=20241220",
		"--to=20241227",
		"--detail-ty=",
		"--symbols=005930:KOSPI",
		"--cache-dir=" + cacheDir,
		"--out-dir=" + dsDir,
	}, wp5Env(t, srv, wp5KST(2024, time.December, 30, 12, 0)), wp5Logger(nil))
	if !errors.Is(err, ErrBarCacheUnproven) {
		t.Fatalf("expected kis_dual cache without collection record to fail closed, got %v", err)
	}
}
