package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

func w2SessionsAround(d timeline.Date, before, after int) []string {
	cal, _ := spec.CalendarByName("KRX")
	var out []string
	last := cal.AddTradingDays(d, after)
	for cur := cal.AddTradingDays(d, -before); !cur.After(last); cur = cal.AddTradingDays(cur, 1) {
		out = append(out, cur.ISO())
	}
	return out
}

func w2TwoFilingRun(t *testing.T) *w2SelectionRun {
	return newW2SelectionRun(t,
		w2Filing("005930", "공개매수신고서", "20240305000001"),
		w2Filing("005930", "공개매수신고서", "20240903000001"),
	)
}

func w2TwoFilingSessions() string {
	want := append(w2SessionsAround(timeline.MakeDate(2024, time.March, 5), 3, 5), w2SessionsAround(timeline.MakeDate(2024, time.September, 3), 3, 5)...)
	return strings.Join(want, ",")
}

func TestW2EventWindowKeepsOnlyBarsAroundFilings(t *testing.T) {
	t.Parallel()
	run := w2TwoFilingRun(t)
	if err := run.collect(t, "--event-window=3:5"); err != nil {
		t.Fatal(err)
	}
	facts, meta := wp5ReadManifestFacts(t, run.stream)
	if got := strings.Join(wp5BarDates(facts, meta.Interner, "005930"), ","); got != w2TwoFilingSessions() {
		t.Fatalf("expected 3 sessions before to 5 after each filing\nwant %s\ngot  %s", w2TwoFilingSessions(), got)
	}
	for _, f := range facts {
		if b, ok := f.Bar(); ok && b.PrevClose.Cmp(wp5Price(t, 10_000)) != 0 {
			t.Fatalf("expected each window to chain from the session before it, got %+v", b)
		}
	}
}

func TestW2EventWindowCacheIsSeparateFromTheFullWindowCache(t *testing.T) {
	t.Parallel()
	run := w2TwoFilingRun(t)
	if err := run.collect(t, "--event-window=3:5"); err != nil {
		t.Fatal(err)
	}
	eventFacts, _ := wp5ReadManifestFacts(t, run.stream)
	calls := run.market.chartCallCount("005930")
	run.kisArgs = nil
	if err := run.collect(t, "--event-window=3:5"); err != nil {
		t.Fatalf("a cache-only rerun of the same windows must succeed: %v", err)
	}
	if againFacts, _ := wp5ReadManifestFacts(t, run.stream); !reflect.DeepEqual(againFacts, eventFacts) {
		t.Fatal("cache-only dataset differs from the fetched one")
	}
	if err := run.collect(t, "--event-window=3:20"); !errors.Is(err, ErrBarCacheWindowNotCovered) {
		t.Fatalf("expected wider windows than the cached ones to fail closed, got %v", err)
	}
	run.kisArgs = []string{"--kis"}
	if err := run.collect(t); err != nil {
		t.Fatal(err)
	}
	if got := run.market.chartCallCount("005930"); got == calls {
		t.Fatal("a full-window run must not treat the event-window cache as covering")
	}
	fullFacts, fullMeta := wp5ReadManifestFacts(t, run.stream)
	if got := wp5BarDates(fullFacts, fullMeta.Interner, "005930"); len(got) < 200 {
		t.Fatalf("expected a full year of sessions, got %d", len(got))
	}
	calls = run.market.chartCallCount("005930")
	if err := os.RemoveAll(filepath.Join(run.outDir, kisEventCacheSource.dir)); err != nil {
		t.Fatal(err)
	}
	if err := run.collect(t, "--event-window=3:5"); err != nil {
		t.Fatal(err)
	}
	if got := run.market.chartCallCount("005930"); got != calls {
		t.Fatalf("a covering full-window cache must serve the event windows, chart calls %d -> %d", calls, got)
	}
	if fromFullFacts, _ := wp5ReadManifestFacts(t, run.stream); !reflect.DeepEqual(fromFullFacts, eventFacts) {
		t.Fatal("event dataset cut from the full cache differs from a fresh one")
	}
}

func w2DropRows(run *w2SelectionRun, sym string, from, through timeline.Date) {
	var kept []wp5KISRow
	for _, r := range run.market.kisRows[sym] {
		if r.date.Before(from) || r.date.After(through) {
			kept = append(kept, r)
		}
	}
	run.market.kisRows[sym] = kept
}

func TestW2EventWindowKeepsTheSurvivorshipGate(t *testing.T) {
	t.Parallel()
	t.Run("filing_without_a_bar_in_its_own_window", func(t *testing.T) {
		run := w2TwoFilingRun(t)
		w2DropRows(run, "005930", timeline.MakeDate(2024, time.March, 6), timeline.MakeDate(2024, time.June, 28))
		err := run.collect(t, "--event-window=3:5")
		if !errors.Is(err, ErrSurvivorshipGap) || !strings.Contains(err.Error(), "20240305000001") || strings.Contains(err.Error(), "20240903000001") {
			t.Fatalf("bars of the September window must not cover the March filing, got %v", err)
		}
		w2RequireNoStream(t, run.stream)
	})
	t.Run("bars_stop_inside_a_window", func(t *testing.T) {
		run := w2TwoFilingRun(t)
		w2DropRows(run, "005930", timeline.MakeDate(2024, time.September, 6), timeline.MakeDate(2024, time.December, 31))
		err := run.collect(t, "--event-window=3:5")
		if !errors.Is(err, ErrBarsEndMidWindow) || !strings.Contains(err.Error(), "2024-09-05") || !strings.Contains(err.Error(), "2024-09-10") {
			t.Fatalf("expected the September window to end early, got %v", err)
		}
		w2RequireNoStream(t, run.stream)
	})
	t.Run("undated_delisting_inside_a_window", func(t *testing.T) {
		run := w2TwoFilingRun(t)
		w2DropRows(run, "005930", timeline.MakeDate(2024, time.September, 6), timeline.MakeDate(2024, time.December, 31))
		if err := run.collect(t, "--event-window=3:5", w2MarketMap(t, `{"005930":{"is_delisted":true,"cash_per_share":"9000"}}`)); err != nil {
			t.Fatal(err)
		}
		facts, _ := wp5ReadManifestFacts(t, run.stream)
		delists := wp5CorpActionFacts(facts, timeline.CorpActionDelist)
		if len(delists) != 1 || timeline.DateFromKSTMicros(timeline.UtcMicros(delists[0].TS.SourceEvent)) != timeline.MakeDate(2024, time.September, 6) {
			t.Fatalf("expected the delisting on the session after the last bar, got %+v", delists)
		}
	})
	t.Run("window_end_is_not_a_delisting", func(t *testing.T) {
		run := w2TwoFilingRun(t)
		if err := run.collect(t, "--event-window=3:5", w2MarketMap(t, `{"005930":{"is_delisted":true,"cash_per_share":"9000"}}`)); err != nil {
			t.Fatal(err)
		}
		facts, _ := wp5ReadManifestFacts(t, run.stream)
		if delists := wp5CorpActionFacts(facts, timeline.CorpActionDelist); len(delists) != 0 {
			t.Fatalf("the end of an event window is not evidence of a delisting, got %+v", delists)
		}
	})
}

func TestW2EventWindowFactorStepBetweenWindowsFailsClosed(t *testing.T) {
	t.Parallel()
	run := w2TwoFilingRun(t)
	rows := run.market.kisRows["005930"]
	for i := range rows {
		if rows[i].date.Before(timeline.MakeDate(2024, time.June, 3)) {
			rows[i].adjClose = 5_000
		}
	}
	err := run.collect(t, "--event-window=3:5")
	if !errors.Is(err, ErrUnmappedKISAdjFactorJump) || !strings.Contains(err.Error(), "2024-08-29") || !strings.Contains(err.Error(), "2024-03-12") {
		t.Fatalf("a factor step hidden between two windows must fail closed and name both edges, got %v", err)
	}
	w2RequireNoStream(t, run.stream)
}

func TestW2EventWindowCollectsBarsAroundFiledSplits(t *testing.T) {
	t.Parallel()
	run := w2TwoFilingRun(t)
	run.market.bonusIssues = map[string]string{"005930": "2024년 06월 12일"}
	exDate := timeline.MakeDate(2024, time.June, 11)
	rows := run.market.kisRows["005930"]
	for i := range rows {
		if rows[i].date.Before(exDate) {
			rows[i].adjClose = 5_000
			continue
		}
		rows[i].open, rows[i].high, rows[i].low, rows[i].rawClose, rows[i].adjClose = 5_000, 5_010, 4_990, 5_000, 5_000
	}
	if err := run.collect(t, "--event-window=3:5"); err != nil {
		t.Fatal(err)
	}
	facts, meta := wp5ReadManifestFacts(t, run.stream)
	splits := wp5CorpActionFacts(facts, timeline.CorpActionSplit)
	if len(splits) != 1 || timeline.DateFromKSTMicros(timeline.UtcMicros(splits[0].TS.SourceEvent)) != exDate {
		t.Fatalf("expected the filed bonus issue between the two filings, got %+v", splits)
	}
	dates := strings.Join(wp5BarDates(facts, meta.Interner, "005930"), ",")
	if want := strings.Join(w2SessionsAround(exDate, 3, 5), ","); !strings.Contains(dates, want) {
		t.Fatalf("expected bars around the split so a held position is re-marked, want %s in %s", want, dates)
	}
}

func TestW2EventWindowNeedsAFilingForAnExplicitSymbol(t *testing.T) {
	t.Parallel()
	run := w2TwoFilingRun(t)
	err := run.collect(t, "--event-window=3:5", "--symbols=005930:KOSPI,000660:KOSPI")
	if !errors.Is(err, ErrNoFilingForEventWindow) || !strings.Contains(err.Error(), "000660") || strings.Contains(err.Error(), "005930") {
		t.Fatalf("expected an explicit symbol without a filing to be named, got %v", err)
	}
}

func TestW2EventWindowNeverReachesPastTheWindowEnd(t *testing.T) {
	t.Parallel()
	run := newW2SelectionRun(t, w2Filing("005930", "공개매수신고서", "20241220000001"))
	run.market.kisRows["005930"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 2), timeline.MakeDate(2025, time.January, 9), 10_000)
	if err := run.collect(t, "--event-window=3:60"); err != nil {
		t.Fatal(err)
	}
	cached, err := readBarCache(run.outDir, kisEventCacheSource, "005930", func(b kis.DualDailyBar) timeline.Date { return b.Bar.Date })
	if err != nil || cached == nil {
		t.Fatalf("expected an event-window cache, got %+v err=%v", cached, err)
	}
	lastSession := timeline.MakeDate(2024, time.December, 30)
	if last := cached.bars[len(cached.bars)-1].Bar.Date; last != lastSession {
		t.Fatalf("AFTER=60 must stop at the last session of --to, got a bar on %s", last.ISO())
	}
	if want := []sessionSpan{{From: timeline.MakeDate(2024, time.December, 17), To: lastSession}}; !slices.Equal(cached.record.Spans, want) {
		t.Fatalf("expected the record to hold the clipped span %v, got %v", want, cached.record.Spans)
	}
}
