package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWP5CorruptKISDualCacheFailsClosed(t *testing.T) {
	t.Parallel()
	m := newWP5Market(t)
	srv := m.start()
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
	if err := forward.WriteFileAtomic(filepath.Join(outDir, "kis_dual", "148070.json"), []byte("[{"), 0o600); err != nil {
		t.Fatal(err)
	}
	streamPath := filepath.Join(dir, "s.jsonl")
	err := runCollectWithEnv([]string{
		"--from=20241216",
		"--to=20241220",
		"--detail-ty=",
		"--symbols=148070:KRX_ETF",
		"--out-dir=" + outDir,
		"--stream-out=" + streamPath,
	}, wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0)), wp5Logger(nil))
	if err == nil {
		t.Fatal("expected a corrupt kis_dual cache to fail collect instead of a WARN")
	}
	if _, statErr := os.Stat(streamPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("stream must not be written after a cache read failure: %v", statErr)
	}
}

func TestWP5KISCollectionResumesFromCoveringCache(t *testing.T) {
	t.Parallel()
	m := newWP5Market(t)
	m.kisRows["069500"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 16), timeline.MakeDate(2024, time.December, 20), 35_000)
	m.kisRows["148070"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 16), timeline.MakeDate(2024, time.December, 20), 117_000)
	srv := m.start()
	dir := t.TempDir()
	env := wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0))
	args := func(stream string) []string {
		return []string{
			"--from=20241216",
			"--to=20241220",
			"--detail-ty=",
			"--symbols=069500:KRX_ETF,148070:KRX_ETF",
			"--kis",
			"--out-dir=" + filepath.Join(dir, "out"),
			"--stream-out=" + filepath.Join(dir, stream),
		}
	}
	if err := runCollectWithEnv(args("first.jsonl"), env, wp5Logger(nil)); err != nil {
		t.Fatal(err)
	}
	before := m.chartCallCount("069500") + m.chartCallCount("148070")
	if before == 0 {
		t.Fatal("expected the first run to fetch KIS charts")
	}
	if err := runCollectWithEnv(args("second.jsonl"), env, wp5Logger(nil)); err != nil {
		t.Fatal(err)
	}
	if after := m.chartCallCount("069500") + m.chartCallCount("148070"); after != before {
		t.Fatalf("expected the second run to reuse covering kis_dual caches, chart calls %d -> %d", before, after)
	}
	first, err := os.ReadFile(filepath.Join(dir, "first.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(filepath.Join(dir, "second.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("resumed stream differs from the fetched stream")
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
		"--symbols=069500:KRX_ETF,148070:KRX_ETF",
		"--kis",
		"--out-dir=" + filepath.Join(dir, "out"),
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
	run := func(outDir, from, stream string) []byte {
		t.Helper()
		path := filepath.Join(dir, stream)
		if err := runCollectWithEnv([]string{
			"--from=" + from,
			"--to=20241220",
			"--detail-ty=",
			"--symbols=148070:KRX_ETF",
			"--kis",
			"--out-dir=" + outDir,
			"--stream-out=" + path,
		}, env, wp5Logger(nil)); err != nil {
			t.Fatalf("%s: %v", stream, err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	shared := filepath.Join(dir, "shared")
	run(shared, "20241209", "wide.jsonl")
	if divs := wp5CorpRecords(wp5ReadStream(t, filepath.Join(dir, "wide.jsonl")), "CASH_DIVIDEND"); len(divs) != 1 || divs[0].Date != timeline.MakeDate(2024, time.December, 16) {
		t.Fatalf("expected the wide window to derive the 2024-12-16 distribution, got %+v", divs)
	}
	callsAfterWide := m.chartCallCount("148070")
	reused := run(shared, "20241216", "reuse.jsonl")
	if got := m.chartCallCount("148070"); got != callsAfterWide {
		t.Fatalf("expected the narrower window to reuse the wide kis_dual cache, chart calls %d -> %d", callsAfterWide, got)
	}
	fresh := run(filepath.Join(dir, "fresh"), "20241216", "fresh.jsonl")
	if !bytes.Equal(reused, fresh) {
		t.Fatalf("stream from a reused wider cache differs from a fresh collection of the same window:\nreused:\n%s\nfresh:\n%s", reused, fresh)
	}
}

func TestWP5CacheOnlyStreamRejectsNarrowerCache(t *testing.T) {
	t.Parallel()
	m := newWP5Market(t)
	srv := m.start()
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
	var bars []kis.DualDailyBar
	for _, r := range wp5FlatRows(timeline.MakeDate(2024, time.December, 18), timeline.MakeDate(2024, time.December, 20), 35_000) {
		bars = append(bars, wp5Dual(t, "069500", instrument.MarketKRXETF, r.date, r.open, r.high, r.low, r.rawClose, r.volume, r.adjClose))
	}
	wp5WriteBarCache(t, outDir, "kis_dual", "069500", bars, &barCacheRecord{
		CollectedAtUs: timeline.UtcMicros(wp5KST(2025, time.January, 10, 12, 0).UnixMicro()),
		From:          timeline.MakeDate(2024, time.December, 18),
		To:            timeline.MakeDate(2024, time.December, 20),
	})
	streamPath := filepath.Join(dir, "s.jsonl")
	err := runCollectWithEnv([]string{
		"--from=20241216",
		"--to=20241220",
		"--detail-ty=",
		"--symbols=069500:KRX_ETF",
		"--out-dir=" + outDir,
		"--stream-out=" + streamPath,
	}, wp5Env(t, srv, wp5KST(2025, time.January, 11, 12, 0)), wp5Logger(nil))
	if !errors.Is(err, ErrBarCacheWindowNotCovered) {
		t.Fatalf("expected a kis_dual cache collected for 2024-12-18.. to fail closed for --from=20241216, got %v", err)
	}
	if _, statErr := os.Stat(streamPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a stream missing 2024-12-16..17 must not be written: %v", statErr)
	}
}

func TestWP5CollectUsesOneClockForEverySymbol(t *testing.T) {
	t.Parallel()
	m := newWP5Market(t)
	m.kisRows["069500"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 16), timeline.MakeDate(2024, time.December, 20), 35_000)
	m.kisRows["148070"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 16), timeline.MakeDate(2024, time.December, 20), 117_000)
	srv := m.start()
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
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
	streamPath := filepath.Join(dir, "s.jsonl")
	if err := runCollectWithEnv([]string{
		"--from=20241216",
		"--to=20241220",
		"--detail-ty=",
		"--symbols=069500:KRX_ETF,148070:KRX_ETF",
		"--kis",
		"--out-dir=" + outDir,
		"--stream-out=" + streamPath,
	}, env, wp5Logger(nil)); err != nil {
		t.Fatal(err)
	}
	recs := wp5ReadStream(t, streamPath)
	want := "2024-12-16,2024-12-17,2024-12-18,2024-12-19"
	for _, sym := range []string{"069500", "148070"} {
		if got := strings.Join(wp5BarDates(recs, sym), ","); got != want {
			t.Fatalf("%s: expected every symbol cut at the session final when collection started (%s), got %s", sym, want, got)
		}
		recRaw, err := os.ReadFile(filepath.Join(outDir, "kis_dual", sym+".collected.json"))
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
	outDir := filepath.Join(dir, "out")
	var bars []pit.MarketBar
	for _, r := range wp5PartialSessionMarket(t).kisRows["005930"] {
		bars = append(bars, pit.MarketBar{
			Date:     r.date,
			Symbol:   "005930",
			Market:   instrument.MarketKRXKOSPI,
			RawOpen:  wp5Price(t, r.open),
			RawHigh:  wp5Price(t, r.high),
			RawLow:   wp5Price(t, r.low),
			RawClose: wp5Price(t, r.rawClose),
			Volume:   wp5Qty(t, r.volume),
		})
	}
	wp5WriteBarCache(t, outDir, "fchart", "005930", bars, rec)
	streamPath := filepath.Join(dir, "s.jsonl")
	return streamPath, runCollectWithEnv([]string{
		"--from=20241220",
		"--to=20241227",
		"--detail-ty=D004",
		"--allow-missing-delisted",
		"--out-dir=" + outDir,
		"--stream-out=" + streamPath,
	}, wp5Env(t, srv, wp5KST(2024, time.December, 30, 12, 0)), wp5Logger(nil))
}

func TestWP5CachedInSessionFChartBarIsDroppedOnReread(t *testing.T) {
	t.Parallel()
	streamPath, err := wp5FChartEventRun(t, &barCacheRecord{
		CollectedAtUs: timeline.UtcMicros(wp5KST(2024, time.December, 27, 9, 21).UnixMicro()),
		From:          timeline.MakeDate(2024, time.December, 20),
		To:            timeline.MakeDate(2024, time.December, 27),
	})
	if err != nil {
		t.Fatalf("collect from fchart cache failed: %v", err)
	}
	dates := wp5BarDates(wp5ReadStream(t, streamPath), "005930")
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
	outDir := filepath.Join(dir, "out")
	now := wp5KST(2025, time.January, 10, 12, 0)
	if err := runCollectWithEnv([]string{
		"--from=20241216",
		"--to=20241220",
		"--detail-ty=",
		"--symbols=005930:KRX_KOSPI",
		"--kis",
		"--fchart",
		"--out-dir=" + outDir,
	}, wp5Env(t, srv, now), wp5Logger(nil)); err != nil {
		t.Fatal(err)
	}
	cached, err := readBarCache(outDir, fchartCacheSource, "005930", marketBarDate)
	if err != nil || cached == nil {
		t.Fatalf("expected a verifiable fchart cache, got %+v err=%v", cached, err)
	}
	if cached.record.CollectedAtUs != timeline.UtcMicros(now.UnixMicro()) || len(cached.bars) != 2 {
		t.Fatalf("unexpected fchart cache record %+v with %d bars", cached.record, len(cached.bars))
	}
}
