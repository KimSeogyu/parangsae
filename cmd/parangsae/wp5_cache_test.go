package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

func TestWP5CorruptKISDualCacheFailsClosed(t *testing.T) {
	t.Parallel()
	m := newWP5Market(t)
	srv := m.start()
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	dsDir := filepath.Join(dir, "ds")
	manifestPath := filepath.Join(dsDir, "manifest.json")
	if err := forward.WriteFileAtomic(filepath.Join(cacheDir, "kis_dual", "148070.json"), []byte("[{"), 0o600, 0o755); err != nil {
		t.Fatal(err)
	}
	err := runCollectWithEnv([]string{
		"--from=20241216",
		"--to=20241220",
		"--detail-ty=",
		"--symbols=148070:ETF",
		"--cache-dir=" + cacheDir,
		"--out-dir=" + dsDir,
	}, wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0)), wp5Logger(nil))
	if err == nil {
		t.Fatal("expected a corrupt kis_dual cache to fail collect instead of a WARN")
	}
	wp5EnsureNoFile(t, manifestPath)
}

func TestWP5KISCollectionResumesFromCoveringCache(t *testing.T) {
	t.Parallel()
	m := newWP5Market(t)
	m.kisRows["069500"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 16), timeline.MakeDate(2024, time.December, 20), 35_000)
	m.kisRows["148070"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 16), timeline.MakeDate(2024, time.December, 20), 117_000)
	srv := m.start()
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	env := wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0))
	args := func(sub string) []string {
		return []string{
			"--from=20241216",
			"--to=20241220",
			"--detail-ty=",
			"--symbols=069500:ETF,148070:ETF",
			"--kis",
			"--cache-dir=" + cacheDir,
			"--out-dir=" + filepath.Join(dir, sub),
		}
	}
	if err := runCollectWithEnv(args("ds1"), env, wp5Logger(nil)); err != nil {
		t.Fatal(err)
	}
	before := m.chartCallCount("069500") + m.chartCallCount("148070")
	if before == 0 {
		t.Fatal("expected the first run to fetch KIS charts")
	}
	if err := runCollectWithEnv(args("ds2"), env, wp5Logger(nil)); err != nil {
		t.Fatal(err)
	}
	if after := m.chartCallCount("069500") + m.chartCallCount("148070"); after != before {
		t.Fatalf("expected the second run to reuse covering kis_dual caches, chart calls %d -> %d", before, after)
	}
	firstFacts, _ := wp5ReadManifestFacts(t, filepath.Join(dir, "ds1", "manifest.json"))
	secondFacts, _ := wp5ReadManifestFacts(t, filepath.Join(dir, "ds2", "manifest.json"))
	if !reflect.DeepEqual(firstFacts, secondFacts) {
		t.Fatal("resumed dataset differs from the fetched dataset")
	}
}

func TestWP5KISCollectionTimeoutIsReportedAndResumable(t *testing.T) {
	m := newWP5Market(t)
	m.kisRows["069500"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 16), timeline.MakeDate(2024, time.December, 20), 35_000)
	m.kisRows["148070"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 16), timeline.MakeDate(2024, time.December, 20), 117_000)
	m.chartDelay["148070"] = 30 * time.Second
	srv := m.start()
	dir := t.TempDir()
	env := wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0))
	args := []string{
		"--from=20241216",
		"--to=20241220",
		"--detail-ty=",
		"--symbols=069500:ETF,148070:ETF",
		"--kis",
		"--cache-dir=" + filepath.Join(dir, "cache"),
	}
	err := runCollectWithEnv(append(append([]string(nil), args...), "--timeout=3s"), env, wp5Logger(nil))
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "1/2") {
		t.Fatalf("expected a timeout error reporting 1/2 symbols cached, got %v", err)
	}
	firstCalls := m.chartCallCount("069500")
	m.mu.Lock()
	m.chartDelay["148070"] = 0
	m.mu.Unlock()
	if err := runCollectWithEnv(args, env, wp5Logger(nil)); err != nil {
		t.Fatalf("expected the rerun to finish: %v", err)
	}
	if got := m.chartCallCount("069500"); got != firstCalls {
		t.Fatalf("expected the rerun to resume 069500 from cache, chart calls %d -> %d", firstCalls, got)
	}
}

func wp5DistributionAcrossWindowStartRows() []wp5KISRow {
	rows := wp5FlatRows(timeline.MakeDate(2024, time.December, 9), timeline.MakeDate(2024, time.December, 20), 117_000)
	for i := range rows {
		if rows[i].date.Before(timeline.MakeDate(2024, time.December, 16)) {
			rows[i].adjClose = 113_000
			continue
		}
		rows[i].open, rows[i].high, rows[i].low = 113_000, 113_100, 112_900
		rows[i].rawClose, rows[i].adjClose = 113_000, 113_000
	}
	return rows
}

func TestWP5WideKISCacheReuseMatchesFreshCollection(t *testing.T) {
	t.Parallel()
	m := newWP5Market(t)
	m.kisRows["148070"] = wp5DistributionAcrossWindowStartRows()
	srv := m.start()
	dir := t.TempDir()
	env := wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0))
	run := func(cacheDir, from, sub string) ([]timeline.Fact, forward.ManifestMeta) {
		t.Helper()
		dsDir := filepath.Join(dir, sub)
		if err := runCollectWithEnv([]string{
			"--from=" + from,
			"--to=20241220",
			"--detail-ty=",
			"--symbols=148070:ETF",
			"--kis",
			"--cache-dir=" + cacheDir,
			"--out-dir=" + dsDir,
		}, env, wp5Logger(nil)); err != nil {
			t.Fatalf("%s: %v", sub, err)
		}
		return wp5ReadManifestFacts(t, filepath.Join(dsDir, "manifest.json"))
	}
	shared := filepath.Join(dir, "shared")
	wideFacts, _ := run(shared, "20241209", "wide")
	divs := wp5CorpActionFacts(wideFacts, timeline.CorpActionCashDividend)
	if len(divs) != 1 || timeline.DateFromKSTMicros(timeline.UtcMicros(divs[0].TS.SourceEvent)) != timeline.MakeDate(2024, time.December, 16) {
		t.Fatalf("expected the wide window to derive the 2024-12-16 distribution, got %+v", divs)
	}
	callsAfterWide := m.chartCallCount("148070")
	reusedFacts, _ := run(shared, "20241216", "reuse")
	if got := m.chartCallCount("148070"); got != callsAfterWide {
		t.Fatalf("expected the narrower window to reuse the wide kis_dual cache, chart calls %d -> %d", callsAfterWide, got)
	}
	freshFacts, _ := run(filepath.Join(dir, "fresh-cache"), "20241216", "fresh")
	if !reflect.DeepEqual(reusedFacts, freshFacts) {
		t.Fatalf("dataset from a reused wider cache differs from a fresh collection of the same window")
	}
}

func TestWP5CacheOnlyStreamRejectsNarrowerCache(t *testing.T) {
	t.Parallel()
	m := newWP5Market(t)
	srv := m.start()
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	dsDir := filepath.Join(dir, "ds")
	manifestPath := filepath.Join(dsDir, "manifest.json")
	var bars []kis.DualDailyBar
	for _, r := range wp5FlatRows(timeline.MakeDate(2024, time.December, 18), timeline.MakeDate(2024, time.December, 20), 35_000) {
		bars = append(bars, wp5Dual(t, "069500", spec.BoardETF, r.date, r.open, r.high, r.low, r.rawClose, r.volume, r.adjClose))
	}
	wp5WriteBarCache(t, cacheDir, "kis_dual", "069500", bars, &barCacheRecord{
		CollectedAtUs: timeline.UtcMicros(wp5KST(2025, time.January, 10, 12, 0).UnixMicro()),
		From:          timeline.MakeDate(2024, time.December, 18),
		To:            timeline.MakeDate(2024, time.December, 20),
	})
	err := runCollectWithEnv([]string{
		"--from=20241216",
		"--to=20241220",
		"--detail-ty=",
		"--symbols=069500:ETF",
		"--cache-dir=" + cacheDir,
		"--out-dir=" + dsDir,
	}, wp5Env(t, srv, wp5KST(2025, time.January, 11, 12, 0)), wp5Logger(nil))
	if !errors.Is(err, ErrBarCacheWindowNotCovered) {
		t.Fatalf("expected a kis_dual cache collected for 2024-12-18.. to fail closed for --from=20241216, got %v", err)
	}
	wp5EnsureNoFile(t, manifestPath)
}

func TestWP5CollectUsesOneClockForEverySymbol(t *testing.T) {
	t.Parallel()
	m := newWP5Market(t)
	m.kisRows["069500"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 16), timeline.MakeDate(2024, time.December, 20), 35_000)
	m.kisRows["148070"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 16), timeline.MakeDate(2024, time.December, 20), 117_000)
	srv := m.start()
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	dsDir := filepath.Join(dir, "ds")
	before := wp5KST(2024, time.December, 20, 17, 59)
	env := wp5Env(t, srv, before)
	var mu sync.Mutex
	calls := 0
	env.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			return before
		}
		return wp5KST(2024, time.December, 20, 18, 1)
	}
	if err := runCollectWithEnv([]string{
		"--from=20241216",
		"--to=20241220",
		"--detail-ty=",
		"--symbols=069500:ETF,148070:ETF",
		"--kis",
		"--cache-dir=" + cacheDir,
		"--out-dir=" + dsDir,
	}, env, wp5Logger(nil)); err != nil {
		t.Fatal(err)
	}
	facts, meta := wp5ReadManifestFacts(t, filepath.Join(dsDir, "manifest.json"))
	want := "2024-12-16,2024-12-17,2024-12-18,2024-12-19"
	for _, sym := range []string{"069500", "148070"} {
		if got := strings.Join(wp5BarDates(facts, meta.Interner, sym), ","); got != want {
			t.Fatalf("%s: expected every symbol cut at the session final when collection started (%s), got %s", sym, want, got)
		}
		recRaw, err := os.ReadFile(filepath.Join(cacheDir, "kis_dual", sym+".collected.json"))
		if err != nil {
			t.Fatal(err)
		}
		var rec barCacheRecord
		if err := json.Unmarshal(recRaw, &rec); err != nil {
			t.Fatal(err)
		}
		if rec.CollectedAtUs != timeline.UtcMicros(before.UnixMicro()) {
			t.Fatalf("%s: expected cache record stamped with the collection start, got %d", sym, rec.CollectedAtUs)
		}
	}
}

func wp5FChartEventRun(t *testing.T, rec *barCacheRecord) (string, error) {
	t.Helper()
	m := newWP5Market(t)
	m.corpCodes["005930"] = "00126380"
	m.filings = []opendart.ListItem{wp5TenderFiling("20241223000001")}
	srv := m.start()
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	dsDir := filepath.Join(dir, "ds")
	var bars []timeline.BarPayload
	for _, r := range wp5PartialSessionMarket(t).kisRows["005930"] {
		bars = append(bars, timeline.BarPayload{
			Date:   r.date,
			Symbol: "005930",
			Open:   wp5Price(t, r.open),
			High:   wp5Price(t, r.high),
			Low:    wp5Price(t, r.low),
			Close:  wp5Price(t, r.rawClose),
			Volume: wp5Qty(t, r.volume),
		})
	}
	wp5WriteBarCache(t, cacheDir, "fchart", "005930", bars, rec)
	return filepath.Join(dsDir, "manifest.json"), runCollectWithEnv([]string{
		"--from=20241220",
		"--to=20241227",
		"--detail-ty=D004",
		"--allow-missing-delisted",
		"--cache-dir=" + cacheDir,
		"--out-dir=" + dsDir,
	}, wp5Env(t, srv, wp5KST(2024, time.December, 30, 12, 0)), wp5Logger(nil))
}

func TestWP5CachedInSessionFChartBarIsDroppedOnReread(t *testing.T) {
	t.Parallel()
	manifestPath, err := wp5FChartEventRun(t, &barCacheRecord{
		CollectedAtUs: timeline.UtcMicros(wp5KST(2024, time.December, 27, 9, 21).UnixMicro()),
		From:          timeline.MakeDate(2024, time.December, 20),
		To:            timeline.MakeDate(2024, time.December, 27),
	})
	if err != nil {
		t.Fatalf("collect from fchart cache failed: %v", err)
	}
	facts, meta := wp5ReadManifestFacts(t, manifestPath)
	dates := wp5BarDates(facts, meta.Interner, "005930")
	if len(dates) == 0 {
		t.Fatal("expected fchart bars for the event symbol")
	}
	for _, d := range dates {
		if d == "2024-12-27" {
			t.Fatalf("fchart bar cached at 09:21 KST on its own session was replayed as a daily bar: %v", dates)
		}
	}
}

func TestWP5FChartCacheWithoutCollectionRecordFailsClosed(t *testing.T) {
	t.Parallel()
	if _, err := wp5FChartEventRun(t, nil); !errors.Is(err, ErrBarCacheUnproven) {
		t.Fatalf("expected an fchart cache without collection record to fail closed, got %v", err)
	}
}

func TestWP5FChartFetchRecordsCollectionTime(t *testing.T) {
	t.Parallel()
	m := newWP5Market(t)
	m.kisRows["005930"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 16), timeline.MakeDate(2024, time.December, 20), 50_000)
	m.fchartXML["005930"] = `<chartdata symbol="005930"><item data="20241219|50000|50100|49900|50000|50000"/><item data="20241220|50000|50100|49900|50000|50000"/></chartdata>`
	m.corpCodes["005930"] = "00126380"
	srv := m.start()
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	now := wp5KST(2025, time.January, 10, 12, 0)
	if err := runCollectWithEnv([]string{
		"--from=20241216",
		"--to=20241220",
		"--detail-ty=",
		"--symbols=005930:KOSPI",
		"--kis",
		"--fchart",
		"--cache-dir=" + cacheDir,
	}, wp5Env(t, srv, now), wp5Logger(nil)); err != nil {
		t.Fatal(err)
	}
	cached, err := readBarCache(cacheDir, fchartCacheSource, "005930", func(b timeline.BarPayload) timeline.Date { return b.Date })
	if err != nil || cached == nil {
		t.Fatalf("expected a verifiable fchart cache, got %+v err=%v", cached, err)
	}
	if cached.record.CollectedAtUs != timeline.UtcMicros(now.UnixMicro()) || len(cached.bars) != 2 {
		t.Fatalf("unexpected fchart cache record %+v with %d bars", cached.record, len(cached.bars))
	}
}
