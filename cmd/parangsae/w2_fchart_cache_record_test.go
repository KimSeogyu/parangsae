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

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type w2FChartCacheRun struct {
	market       *wp5Market
	cacheDir     string
	manifestPath string
	args         []string
	logs         bytes.Buffer
	bonusExDate  bool
}

func newW2FChartCacheRun(t *testing.T, collectedTo timeline.Date, collectedAt time.Time) *w2FChartCacheRun {
	t.Helper()
	m := newWP5Market(t)
	m.corpCodes["005930"] = "00126380"
	m.filings = []opendart.ListItem{wp5TenderFiling("20241203000001")}
	dir := t.TempDir()
	dsDir := filepath.Join(dir, "ds")
	run := &w2FChartCacheRun{market: m, cacheDir: filepath.Join(dir, "cache"), manifestPath: filepath.Join(dsDir, "manifest.json")}
	lastBar := timeline.DateFromKSTMicros(timeline.UtcMicros(collectedAt.UnixMicro()))
	var bars []timeline.BarPayload
	for _, r := range wp5FlatRows(timeline.MakeDate(2024, time.December, 2), lastBar, 50_000) {
		bars = append(bars, wp5Dual(t, "005930", spec.BoardKOSPI, r.date, r.open, r.high, r.low, r.rawClose, r.volume, r.adjClose).Bar)
	}
	wp5WriteBarCache(t, run.cacheDir, "fchart", "005930", bars, &barCacheRecord{
		CollectedAtUs: timeline.UtcMicros(collectedAt.UnixMicro()),
		From:          timeline.MakeDate(2024, time.December, 2),
		To:            collectedTo,
	})
	run.args = []string{
		"--from=20241202",
		"--to=20241230",
		"--detail-ty=D004",
		"--allow-missing-delisted",
		"--cache-dir=" + run.cacheDir,
		"--out-dir=" + dsDir,
		"--manifest-out=" + run.manifestPath,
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

func w2FirstRawClose(t *testing.T, facts []timeline.Fact) fixed.Int128 {
	t.Helper()
	for _, f := range facts {
		if b, ok := f.Bar(); ok {
			return b.Close
		}
	}
	t.Fatal("expected at least one bar in the dataset")
	return fixed.Int128{}
}

func TestW2FChartCacheCollectedForAShorterWindowFailsClosed(t *testing.T) {
	t.Parallel()
	run := newW2FChartCacheRun(t, timeline.MakeDate(2024, time.December, 10), wp5KST(2024, time.December, 10, 19, 0))
	run.withUndatedDelisting(t)
	err := run.collect(t)
	if !errors.Is(err, ErrBarCacheWindowNotCovered) || !strings.Contains(err.Error(), "005930") || !strings.Contains(err.Error(), "--fchart") {
		t.Fatalf("expected an fchart cache recorded through 2024-12-10 to be refused for a window through 2024-12-30, got %v", err)
	}
	wp5EnsureNoFile(t, run.manifestPath)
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
			facts, _ := wp5ReadManifestFacts(t, run.manifestPath)
			if splits := wp5CorpActionFacts(facts, timeline.CorpActionSplit); len(splits) != 1 || timeline.DateFromKSTMicros(timeline.UtcMicros(splits[0].TS.SourceEvent)) != timeline.MakeDate(2024, time.December, 20) {
				t.Fatalf("expected the filed 2:1 bonus issue on 2024-12-20, got %+v", splits)
			}
			if got := w2FirstRawClose(t, facts); got.Cmp(wp5Price(t, tc.wantClose)) != 0 {
				t.Fatalf("expected reconstructed raw close %d KRW, got %s", tc.wantClose, fixed.FormatInt128(got))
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
	facts, _ := wp5ReadManifestFacts(t, run.manifestPath)
	if delists := wp5CorpActionFacts(facts, timeline.CorpActionDelist); len(delists) != 0 {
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
	files := barCachePaths(run.cacheDir, fchartCacheSource, "005930")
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
	facts, _ := wp5ReadManifestFacts(t, run.manifestPath)
	delists := wp5CorpActionFacts(facts, timeline.CorpActionDelist)
	if len(delists) != 1 || timeline.DateFromKSTMicros(timeline.UtcMicros(delists[0].TS.SourceEvent)) != timeline.MakeDate(2024, time.December, 11) {
		t.Fatalf("expected bars ending 2024-12-10 in a complete cache to date the undated delisting 2024-12-11, got %+v", delists)
	}
}
