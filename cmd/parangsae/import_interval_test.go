package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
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

func TestImportMarkIndexAndFundingCSVsAndManifestBatch(t *testing.T) {
	markBody := "ts_utc,mark,index,underlying_ref_close\n" +
		"2026-04-01T14:29:00Z,119.0,118.75,118.5\n" +
		"2026-04-01T14:30:00Z,120.5,120.25,\n" +
		"2026-04-01T14:31:00Z,121.0,120.75,0\n"
	hlArgs := []string{"--asset-class=TOKENIZED_EQUITY", "--venue=HYPERLIQUID", "--market-type=perp", "--symbol=NVDA"}
	rc, stderr, mFacts, mMeta := importedParquetBars(t, markBody, append([]string{"--source=mark-index-csv"}, hlArgs...)...)
	if rc != 0 || len(mFacts) != 3 || mMeta.AssetClass != "TOKENIZED_EQUITY" {
		t.Fatalf("mark-index-csv exit=%d facts=%d meta=%+v:\n%s", rc, len(mFacts), mMeta, stderr)
	}
	wantRef0, _ := fixed.ParseInt128("118.5")
	p0, ok0 := mFacts[0].MarkIndex()
	p1, ok1 := mFacts[1].MarkIndex()
	p2, ok2 := mFacts[2].MarkIndex()
	if !ok0 || !ok1 || !ok2 || p0.UnderlyingRefClose != wantRef0 || !p1.UnderlyingRefClose.IsZero() || !p2.UnderlyingRefClose.IsZero() {
		t.Fatalf("mark-index payloads mismatch: %+v %+v %+v", p0, p1, p2)
	}

	fundingBody := "ts_utc,rate\n2026-04-01T14:00:00Z,0.0001\n2026-04-01T15:00:00Z,-0.000125\n"
	rc, stderr, fFacts, _ := importedParquetBars(t, fundingBody, append([]string{"--source=funding-csv"}, hlArgs...)...)
	if rc != 0 || len(fFacts) != 2 {
		t.Fatalf("funding-csv exit=%d facts=%d:\n%s", rc, len(fFacts), stderr)
	}
	r0, _, okF0 := fFacts[0].FundingRate()
	r1, _, okF1 := fFacts[1].FundingRate()
	if !okF0 || !okF1 || r0 != fixed.Int128FromRaw(100_000_000) || r1 != fixed.Int128FromRaw(-125_000_000) {
		t.Fatalf("funding rates mismatch: %v (%v), %v (%v)", r0, okF0, r1, okF1)
	}

	for name, tc := range map[string]struct {
		body string
		args []string
	}{
		"mark-index-csv explicit interval": {markBody, append([]string{"--source=mark-index-csv", "--interval=1h"}, hlArgs...)},
		"funding-csv explicit interval":    {fundingBody, append([]string{"--source=funding-csv", "--interval=1h"}, hlArgs...)},
		"funding-csv non-perp market":      {fundingBody, []string{"--source=funding-csv", "--asset-class=CRYPTO_SPOT_PERP", "--venue=BINANCE", "--market-type=spot", "--symbol=BTCUSDT"}},
	} {
		rc, stderr, _, _ := importedParquetBars(t, tc.body, tc.args...)
		if rc != 2 {
			t.Errorf("%s: exit=%d, want 2:\n%s", name, rc, stderr)
		}
	}

	dir := t.TempDir()
	barsPath := filepath.Join(dir, "bars.csv")
	markPath := filepath.Join(dir, "mark.csv")
	fundPath := filepath.Join(dir, "fund.csv")
	if err := os.WriteFile(barsPath, []byte("date,open,high,low,close,volume\n2026-04-01 14:00,119,121,118,120,100\n2026-04-01 15:00,120,122,119,121,100\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(markPath, []byte(markBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fundPath, []byte(fundingBody), 0o600); err != nil {
		t.Fatal(err)
	}
	writeManifest := func(path string, doc importManifestDoc) {
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	badMF := filepath.Join(dir, "bad_manifest.json")
	writeManifest(badMF, importManifestDoc{
		BarInterval: "1h",
		Inputs: []importInputSpec{
			{Source: "mark-index-csv", Venue: "HYPERLIQUID", MarketType: "perp", Symbol: "NVDA", Input: markPath, Interval: "1h"},
		},
	})
	badOut := filepath.Join(dir, "bad_out")
	if rc, stderr := runCapturingStderr(t, "import", "--inputs-manifest="+badMF, "--asset-class=TOKENIZED_EQUITY", "--out-dir="+badOut); rc != 2 {
		t.Fatalf("manifest mark-index-csv with interval: exit=%d want 2:\n%s", rc, stderr)
	}

	goodMF := filepath.Join(dir, "good_manifest.json")
	writeManifest(goodMF, importManifestDoc{
		BarInterval: "1h",
		Inputs: []importInputSpec{
			{Source: "csv", Venue: "HYPERLIQUID", MarketType: "perp", Board: "PERP", Symbol: "NVDA", Input: barsPath},
			{Source: "mark-index-csv", Venue: "HYPERLIQUID", MarketType: "perp", Symbol: "NVDA", Input: markPath},
			{Source: "funding-csv", Venue: "HYPERLIQUID", MarketType: "perp", Symbol: "NVDA", Input: fundPath},
		},
	})
	outDir := filepath.Join(dir, "out_ds")
	if rc, stderr := runCapturingStderr(t, "import", "--inputs-manifest="+goodMF, "--asset-class=TOKENIZED_EQUITY", "--out-dir="+outDir); rc != 0 {
		t.Fatalf("batch import exit=%d want 0:\n%s", rc, stderr)
	}
	allFacts, batchMeta := wp5ReadManifestFacts(t, filepath.Join(outDir, "manifest.json"))
	if batchMeta.BarInterval != "1h" || len(allFacts) != 7 {
		t.Fatalf("batch meta=%+v len(facts)=%d, want 1h and 7 facts", batchMeta, len(allFacts))
	}
}
