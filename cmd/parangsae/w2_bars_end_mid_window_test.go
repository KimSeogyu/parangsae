package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func w2MidWindowRun(t *testing.T, logs *bytes.Buffer, rows map[string][]wp5KISRow, extra ...string) (string, error) {
	t.Helper()
	m := newWP5Market(t)
	symbols := make([]string, 0, len(rows))
	for _, sym := range []string{"069500", "130680", "148070"} {
		if rows[sym] != nil {
			m.kisRows[sym] = rows[sym]
			symbols = append(symbols, sym+":ETF")
		}
	}
	srv := m.start()
	dir := t.TempDir()
	dsDir := filepath.Join(dir, "ds")
	manifestPath := filepath.Join(dsDir, "manifest.json")
	args := []string{
		"--from=20241202",
		"--to=20241230",
		"--detail-ty=",
		"--symbols=" + strings.Join(symbols, ","),
		"--kis",
		"--cache-dir=" + filepath.Join(dir, "cache"),
		"--out-dir=" + dsDir,
		"--manifest-out=" + manifestPath,
	}
	return manifestPath, runCollectWithEnv(append(args, extra...), wp5Env(t, srv, wp5KST(2026, time.January, 10, 12, 0)), wp5Logger(logs))
}

func w2DecemberRows(lastDay int) []wp5KISRow {
	return wp5FlatRows(timeline.MakeDate(2024, time.December, 2), timeline.MakeDate(2024, time.December, lastDay), 35_000)
}

func TestW2BarsEndingMidWindowWithoutDelistingFailClosed(t *testing.T) {
	t.Parallel()
	manifestPath, err := w2MidWindowRun(t, nil, map[string][]wp5KISRow{"069500": w2DecemberRows(30), "130680": w2DecemberRows(10), "148070": w2DecemberRows(12)})
	if !errors.Is(err, ErrBarsEndMidWindow) {
		t.Fatalf("expected symbols whose bars stop mid-window without a DELIST record to fail closed, got %v", err)
	}
	for _, want := range []string{"130680", "2024-12-10", "148070", "2024-12-12", "2024-12-30", "--market-map"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("expected every truncated symbol and the way out in one error, missing %q in %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "069500") {
		t.Fatalf("069500 trades through the window end, got %v", err)
	}
	wp5EnsureNoFile(t, manifestPath)
}

func TestW2BarsEndingMidWindowPassWithAMarketMapDelisting(t *testing.T) {
	t.Parallel()
	rows := map[string][]wp5KISRow{"069500": w2DecemberRows(30), "130680": w2DecemberRows(10)}
	cases := map[string]struct {
		body       string
		wantDelist int
	}{
		"dated_in_the_window":    {`{"130680":{"market":"KRX_ETF","delist_date":"2024-12-11","cash_per_share":"34900"}}`, 1},
		"undated":                {`{"130680":{"market":"KRX_ETF","is_delisted":true,"cash_per_share":"34900"}}`, 1},
		"dated_after_the_window": {`{"130680":{"market":"KRX_ETF","delist_date":"2025-02-03","cash_per_share":"34900"}}`, 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			manifestPath, err := w2MidWindowRun(t, nil, rows, w2MarketMap(t, tc.body))
			if err != nil {
				t.Fatalf("a market-map delisting explains the early end: %v", err)
			}
			facts, _ := wp5ReadManifestFacts(t, manifestPath)
			if delists := wp5CorpActionFacts(facts, timeline.CorpActionDelist); len(delists) != tc.wantDelist {
				t.Fatalf("expected %d DELIST records, got %+v", tc.wantDelist, delists)
			}
		})
	}
}

func TestW2HaltedRowsThroughTheWindowEndAreNotAnEarlyEnd(t *testing.T) {
	t.Parallel()
	rows := w2DecemberRows(30)
	for i := range rows {
		if rows[i].date.After(timeline.MakeDate(2024, time.December, 10)) {
			rows[i].volume = 0
		}
	}
	if _, err := w2MidWindowRun(t, nil, map[string][]wp5KISRow{"069500": rows}); err != nil {
		t.Fatalf("a halted but still listed symbol has rows through the window end: %v", err)
	}
}

func TestW2AllowMissingDelistedLogsTheEarlyEnd(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	manifestPath, err := w2MidWindowRun(t, &logs, map[string][]wp5KISRow{"069500": w2DecemberRows(30), "130680": w2DecemberRows(10)}, "--allow-missing-delisted")
	if err != nil {
		t.Fatalf("--allow-missing-delisted must write the dataset: %v", err)
	}
	facts, meta := wp5ReadManifestFacts(t, manifestPath)
	if got := wp5BarDates(facts, meta.Interner, "130680"); len(got) != 7 {
		t.Fatalf("expected the 7 collected sessions of 130680 in the dataset, got %v", got)
	}
	if !strings.Contains(logs.String(), "130680") || !strings.Contains(logs.String(), "2024-12-10") {
		t.Fatalf("expected the bypassed early end to be logged, got %s", logs.String())
	}
}
