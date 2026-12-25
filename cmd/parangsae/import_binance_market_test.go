package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestImportOfABinanceFileNeedsACryptoTarget(t *testing.T) {
	inputs := map[string]string{
		"binance-kline":   "1704067200000,1,1,1,1,1,1704153599999,1,1,1,1,0\n",
		"binance-funding": "1704067200000,8,0.0001\n",
	}
	for source, body := range inputs {
		dir := t.TempDir()
		in, outDir := filepath.Join(dir, "in.csv"), filepath.Join(dir, "out_ds")
		if err := os.WriteFile(in, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, extra := range [][]string{
			{"--venue=US", "--market-type=equity", "--board=US"},
			{"--venue=KRX", "--market-type=etf", "--board=ETF"},
			{"--market-type=equity"},
		} {
			args := append([]string{
				"import", "--source=" + source, "--asset-class=CRYPTO_SPOT_PERP",
				"--input=" + in, "--out-dir=" + outDir, "--symbol=BTCUSDT",
			}, extra...)
			rc, stderr := runCapturingStderr(t, args...)
			if rc != 2 {
				t.Errorf("%s with %v exit=%d, want 2:\n%s", source, extra, rc, stderr)
			}
			wp6AssertAbsent(t, filepath.Join(outDir, "manifest.json"))
		}
	}
}
