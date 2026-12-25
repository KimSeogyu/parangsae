package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func importedParquetBars(t *testing.T, body string, args ...string) (int, string, []timeline.Fact, forward.ManifestMeta) {
	t.Helper()
	dir := t.TempDir()
	in, outDir := filepath.Join(dir, "in.csv"), filepath.Join(dir, "out_ds")
	manifest := filepath.Join(outDir, "manifest.json")
	if err := os.WriteFile(in, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cmdArgs := []string{"import"}
	if !strings.Contains(strings.Join(args, " "), "yahoo-fetch") {
		cmdArgs = append(cmdArgs, "--input="+in)
	}
	cmdArgs = append(cmdArgs, "--out-dir="+outDir)
	rc, stderr := runCapturingStderr(t, append(cmdArgs, args...)...)
	if rc != 0 {
		wp6AssertAbsent(t, manifest)
		return rc, stderr, nil, forward.ManifestMeta{}
	}
	facts, meta := wp5ReadManifestFacts(t, manifest)
	return rc, stderr, facts, meta
}

func TestImportedIntradayBarsLoadWithTheirIntervalAndStart(t *testing.T) {
	const header = "date,open,high,low,close,volume\n"
	for name, tc := range map[string]struct {
		body   string
		args   []string
		starts []int64
	}{
		"kospi": {
			header + "2024-01-02 09:00,100,100,100,100,1\n2024-01-02 10:00,100,100,100,100,1\n",
			[]string{"--source=csv", "--asset-class=KRX_EQUITY", "--venue=KRX", "--market-type=equity", "--board=KOSPI", "--symbol=005930"},
			[]int64{1704153600000000, 1704157200000000},
		},
		"us": {
			header + "2024-01-02 09:30,100,100,100,100,1\n2024-01-02 10:30,100,100,100,100,1\n",
			[]string{"--source=yahoo-csv", "--asset-class=US_EQUITY", "--venue=US", "--market-type=equity", "--board=US", "--symbol=SPY"},
			[]int64{1704205800000000, 1704209400000000},
		},
		"us before the open": {
			header + "2024-01-02 04:00,100,100,100,100,1\n2024-01-02 05:00,100,100,100,100,1\n",
			[]string{"--source=csv", "--asset-class=US_EQUITY", "--venue=US", "--market-type=equity", "--board=US", "--symbol=SPY"},
			[]int64{1704186000000000, 1704189600000000},
		},
		"crypto": {
			header + "2024-01-02 22:00,100,100,100,100,1\n2024-01-02 23:00,100,100,100,100,1\n",
			[]string{"--source=csv", "--asset-class=CRYPTO_SPOT_PERP", "--venue=BINANCE", "--market-type=spot", "--board=SPOT", "--symbol=BTCUSDT"},
			[]int64{1704232800000000, 1704236400000000},
		},
		"kline": {
			"1704232800000,1,1,1,1,1,1704236399999,1,1,1,1,0\n1704236400000,1,1,1,1,1,1704239999999,1,1,1,1,0\n",
			[]string{"--source=binance-kline", "--asset-class=CRYPTO_SPOT_PERP", "--venue=BINANCE", "--market-type=perp", "--board=PERP", "--symbol=BTCUSDT"},
			[]int64{1704232800000000, 1704236400000000},
		},
		"one declared bar": {
			header + "2024-01-02 09:30,100,100,100,100,1\n",
			[]string{"--source=csv", "--asset-class=US_EQUITY", "--venue=US", "--market-type=equity", "--board=US", "--symbol=SPY", "--interval=1h"},
			[]int64{1704205800000000},
		},
	} {
		t.Run(name, func(t *testing.T) {
			rc, stderr, facts, meta := importedParquetBars(t, tc.body, tc.args...)
			if rc != 0 || len(facts) != len(tc.starts) {
				t.Fatalf("import exit=%d with %d facts, want 0 with %d:\n%s", rc, len(facts), len(tc.starts), stderr)
			}
			if meta.BarInterval != "1h" {
				t.Errorf("manifest bar_interval=%q, want 1h", meta.BarInterval)
			}
			for i, f := range facts {
				if f.TS.SourceEvent != tc.starts[i] {
					t.Errorf("fact %d: SourceEvent %d, want %d", i, f.TS.SourceEvent, tc.starts[i])
				}
			}
		})
	}
}

func TestImportRefusesAnIntervalItCannotUse(t *testing.T) {
	const oneTimedBar = "date,open,high,low,close,volume\n2024-01-02 09:30,100,100,100,100,1\n"
	const oneKline = "1704232800000,1,1,1,1,1,1704236399999,1,1,1,1,0\n"
	usArgs := []string{"--asset-class=US_EQUITY", "--venue=US", "--market-type=equity", "--board=US", "--symbol=SPY"}
	cryptoArgs := []string{"--asset-class=CRYPTO_SPOT_PERP", "--venue=BINANCE", "--market-type=perp", "--board=PERP", "--symbol=BTCUSDT"}
	for name, tc := range map[string]struct {
		body string
		args []string
		want int
	}{
		"not derivable":  {oneTimedBar, append([]string{"--source=csv"}, usArgs...), 1},
		"unknown":        {oneTimedBar, append([]string{"--source=csv", "--interval=30m"}, usArgs...), 2},
		"kline mismatch": {oneKline, append([]string{"--source=binance-kline", "--interval=1d"}, cryptoArgs...), 1},
		"yahoo download": {oneTimedBar, append([]string{"--source=yahoo-fetch", "--interval=1h"}, usArgs...), 2},
	} {
		rc, stderr, _, _ := importedParquetBars(t, tc.body, tc.args...)
		if rc != tc.want || !strings.Contains(stderr, "interval") {
			t.Errorf("%s: import exit=%d, want %d naming interval:\n%s", name, rc, tc.want, stderr)
		}
	}
}
