package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type w2FChartCacheRun struct {
	market      *wp5Market
	outDir      string
	streamPath  string
	args        []string
	logs        bytes.Buffer
	bonusExDate bool
}

func newW2FChartCacheRun(t *testing.T, collectedTo timeline.Date, collectedAt time.Time) *w2FChartCacheRun {
	t.Helper()
	m := newWP5Market(t)
	m.corpCodes["005930"] = "00126380"
	m.filings = []opendart.ListItem{wp5TenderFiling("20241203000001")}
	dir := t.TempDir()
	run := &w2FChartCacheRun{market: m, outDir: filepath.Join(dir, "out"), streamPath: filepath.Join(dir, "s.jsonl")}
	lastBar := timeline.DateFromKSTMicros(timeline.UtcMicros(collectedAt.UnixMicro()))
	var bars []pit.MarketBar
	for _, r := range wp5FlatRows(timeline.MakeDate(2024, time.December, 2), lastBar, 50_000) {
		b := wp5Dual(t, "005930", instrument.MarketKRXKOSPI, r.date, r.open, r.high, r.low, r.rawClose, r.volume, r.adjClose).Bar
		b.VerifiedRaw = false
		bars = append(bars, b)
	}
	wp5WriteBarCache(t, run.outDir, "fchart", "005930", bars, &barCacheRecord{
		CollectedAtUs: timeline.UtcMicros(collectedAt.UnixMicro()),
		From:          timeline.MakeDate(2024, time.December, 2),
		To:            collectedTo,
	})
	run.args = []string{
		"--from=20241202",
		"--to=20241230",
		"--detail-ty=D004",
		"--allow-missing-delisted",
		"--out-dir=" + run.outDir,
		"--stream-out=" + run.streamPath,
	}
	return run
}

func (run *w2FChartCacheRun) withUndatedDelisting(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "market_map.json")
	if err := os.WriteFile(path, []byte(`{"005930":{"market":"KRX_KOSPI","is_delisted":true,"cash_per_share":"1000"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	run.args = append(run.args, "--market-map="+path)
}

func (run *w2FChartCacheRun) serve(w http.ResponseWriter, r *http.Request) {
	if run.bonusExDate && r.URL.Path == "/api/fricDecsn.json" {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "000", "message": "ok", "list": []map[string]string{{
			"rcept_no": "20241205000001", "rcept_dt": "20241205", "nstk_ostk_cnt": "1,000,000", "bfic_tisstk_ostk": "1,000,000",
			"nstk_asstd": "2024년 12월 23일", "nstk_ascnt_ps_ostk": "1", "bddd": "2024년 12월 05일",
		}}})
		return
	}
	run.market.serve(w, r)
}

func (run *w2FChartCacheRun) collect(t *testing.T) error {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(run.serve))
	t.Cleanup(srv.Close)
	return runCollectWithEnv(run.args, wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0)), wp5Logger(&run.logs))
}

func w2FirstRawClose(t *testing.T, recs []streamjsonl.Record) int64 {
	t.Helper()
	for _, r := range recs {
		if r.Bar != nil {
			return r.Bar.RawClose.Ticks()
		}
	}
	t.Fatal("expected at least one bar in the stream")
	return 0
}

func TestW2FChartCacheCollectedForAShorterWindowFailsClosed(t *testing.T) {
	t.Parallel()
	run := newW2FChartCacheRun(t, timeline.MakeDate(2024, time.December, 10), wp5KST(2024, time.December, 10, 19, 0))
	run.withUndatedDelisting(t)
	err := run.collect(t)
	if !errors.Is(err, ErrBarCacheWindowNotCovered) || !strings.Contains(err.Error(), "005930") || !strings.Contains(err.Error(), "--fchart") {
		t.Fatalf("expected an fchart cache recorded through 2024-12-10 to be refused for a window through 2024-12-30, got %v", err)
	}
	if _, statErr := os.Stat(run.streamPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("stream must not be written from a shorter fchart cache: %v", statErr)
	}
}

func TestW2StaleFChartCacheDoesNotBlockAKISCoveredSymbol(t *testing.T) {
	t.Parallel()
	run := newW2FChartCacheRun(t, timeline.MakeDate(2024, time.December, 10), wp5KST(2024, time.December, 10, 19, 0))
	run.market.kisRows["005930"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 2), timeline.MakeDate(2024, time.December, 30), 50_000)
	run.args = append(run.args, "--kis")
	if err := run.collect(t); err != nil {
		t.Fatalf("an unused fchart cache must not block a symbol filled by KIS: %v", err)
	}
}

func TestW2FChartReconstructionIgnoresSplitsAfterCollection(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		collectedAt time.Time
		wantClose   int64
	}{
		{"collected_before_the_ex_date", wp5KST(2024, time.December, 10, 19, 0), 50_000},
		{"collected_on_the_ex_date", wp5KST(2024, time.December, 20, 19, 0), 100_000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := newW2FChartCacheRun(t, timeline.MakeDate(2024, time.December, 30), tc.collectedAt)
			run.bonusExDate = true
			if err := run.collect(t); err != nil {
				t.Fatal(err)
			}
			recs := wp5ReadStream(t, run.streamPath)
			if splits := wp5CorpRecords(recs, "SPLIT"); len(splits) != 1 || splits[0].Date != timeline.MakeDate(2024, time.December, 20) {
				t.Fatalf("expected the filed 2:1 bonus issue on 2024-12-20, got %+v", splits)
			}
			if got := w2FirstRawClose(t, recs); got != wp5Price(t, tc.wantClose).Ticks() {
				t.Fatalf("expected reconstructed raw close %d KRW, got ticks %d", tc.wantClose, got)
			}
		})
	}
}

func TestW2EarlyCollectedFChartCacheWarnsAndInfersNoDelisting(t *testing.T) {
	t.Parallel()
	run := newW2FChartCacheRun(t, timeline.MakeDate(2024, time.December, 30), wp5KST(2024, time.December, 10, 19, 0))
	run.withUndatedDelisting(t)
	if err := run.collect(t); err != nil {
		t.Fatal(err)
	}
	if delists := wp5CorpRecords(wp5ReadStream(t, run.streamPath), "DELIST"); len(delists) != 0 {
		t.Fatalf("bars that stop at the collection date are not evidence of a delisting date, got %+v", delists)
	}
	if !strings.Contains(run.logs.String(), "fchart cache was collected before the window's last final session") {
		t.Fatalf("expected the early fchart cache to be logged, got %s", run.logs.String())
	}
}

func TestW2FChartCacheCollectedAfterTheWindowStillInfersTheDelisting(t *testing.T) {
	t.Parallel()
	run := newW2FChartCacheRun(t, timeline.MakeDate(2024, time.December, 30), wp5KST(2024, time.December, 10, 19, 0))
	run.withUndatedDelisting(t)
	files := barCachePaths(run.outDir, fchartCacheSource, "005930")
	raw, err := os.ReadFile(files.record)
	if err != nil {
		t.Fatal(err)
	}
	var rec barCacheRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	rec.CollectedAtUs = timeline.UtcMicros(wp5KST(2024, time.December, 30, 19, 0).UnixMicro())
	if raw, err = json.Marshal(rec); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.record, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run.collect(t); err != nil {
		t.Fatal(err)
	}
	delists := wp5CorpRecords(wp5ReadStream(t, run.streamPath), "DELIST")
	if len(delists) != 1 || delists[0].Date != timeline.MakeDate(2024, time.December, 11) {
		t.Fatalf("expected bars ending 2024-12-10 in a complete cache to date the undated delisting 2024-12-11, got %+v", delists)
	}
}
