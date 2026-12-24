package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func importedBars(t *testing.T, body string, args ...string) (int, string, []pit.MarketBar) {
	t.Helper()
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.csv"), filepath.Join(dir, "out.jsonl")
	if err := os.WriteFile(in, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	rc, stderr := runCapturingStderr(t, append([]string{"import", "--input=" + in, "--output=" + out}, args...)...)
	if rc != 0 {
		wp6AssertAbsent(t, out)
		return rc, stderr, nil
	}
	stream, _, err := LoadStreamJSONL(out)
	if err != nil {
		t.Fatalf("the imported stream does not load: %v", err)
	}
	last, _ := stream.LastAvailable()
	var bars []pit.MarketBar
	for _, f := range stream.CausalSlice(timeline.NewDecisionTime(last.Micros())) {
		bars = append(bars, f.Value().Payload.(pit.MarketBar))
	}
	return rc, stderr, bars
}

func TestImportedIntradayBarsLoadWithTheirIntervalAndStart(t *testing.T) {
	const header = "date,open,high,low,close,volume\n"
	for name, tc := range map[string]struct {
		body   string
		args   []string
		starts []timeline.UtcMicros
	}{
		"kospi":              {header + "2024-01-02 09:00,100,100,100,100,1\n2024-01-02 10:00,100,100,100,100,1\n", []string{"--format=csv", "--symbol=005930", "--market=KRX_KOSPI"}, []timeline.UtcMicros{1704153600000000, 1704157200000000}},
		"us":                 {header + "2024-01-02 09:30,100,100,100,100,1\n2024-01-02 10:30,100,100,100,100,1\n", []string{"--format=yahoo-csv", "--symbol=SPY", "--market=US"}, []timeline.UtcMicros{1704205800000000, 1704209400000000}},
		"us before the open": {header + "2024-01-02 04:00,100,100,100,100,1\n2024-01-02 05:00,100,100,100,100,1\n", []string{"--format=csv", "--symbol=SPY", "--market=US"}, []timeline.UtcMicros{1704186000000000, 1704189600000000}},
		"crypto":             {header + "2024-01-02 22:00,100,100,100,100,1\n2024-01-02 23:00,100,100,100,100,1\n", []string{"--format=csv", "--symbol=BTCUSDT", "--market=CRYPTO_SPOT"}, []timeline.UtcMicros{1704232800000000, 1704236400000000}},
		"kline":              {"1704232800000,1,1,1,1,1,1704236399999,1,1,1,1,0\n1704236400000,1,1,1,1,1,1704239999999,1,1,1,1,0\n", []string{"--format=binance-kline", "--symbol=BTCUSDT", "--market=CRYPTO_PERP"}, []timeline.UtcMicros{1704232800000000, 1704236400000000}},
		"one declared bar":   {header + "2024-01-02 09:30,100,100,100,100,1\n", []string{"--format=csv", "--symbol=SPY", "--market=US", "--interval=60M"}, []timeline.UtcMicros{1704205800000000}},
	} {
		t.Run(name, func(t *testing.T) {
			rc, stderr, bars := importedBars(t, tc.body, tc.args...)
			if rc != 0 || len(bars) != len(tc.starts) {
				t.Fatalf("import exit=%d with %d bars, want 0 with %d:\n%s", rc, len(bars), len(tc.starts), stderr)
			}
			for i, bar := range bars {
				if bar.Interval != instrument.Interval60M || bar.BarStartUs != tc.starts[i] {
					t.Errorf("bar %d: interval %d start %d, want hourly at %d", i, bar.Interval, bar.BarStartUs, tc.starts[i])
				}
			}
		})
	}
}

func TestImportRefusesAnIntervalItCannotUse(t *testing.T) {
	const oneTimedBar = "date,open,high,low,close,volume\n2024-01-02 09:30,100,100,100,100,1\n"
	for name, tc := range map[string]struct {
		args []string
		want int
	}{
		"not derivable":  {[]string{"--format=csv"}, 1},
		"unknown":        {[]string{"--format=csv", "--interval=30M"}, 2},
		"kline":          {[]string{"--format=binance-kline", "--interval=60M"}, 2},
		"yahoo download": {[]string{"--format=yahoo-fetch", "--interval=1D"}, 2},
	} {
		rc, stderr, _ := importedBars(t, oneTimedBar, append(tc.args, "--symbol=SPY", "--market=US")...)
		if rc != tc.want || !strings.Contains(stderr, "interval") {
			t.Errorf("%s: import exit=%d, want %d naming the interval:\n%s", name, rc, tc.want, stderr)
		}
	}
}
