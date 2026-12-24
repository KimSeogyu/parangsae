package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportOfABinanceFileNeedsACryptoMarket(t *testing.T) {
	inputs := map[string]string{
		"binance-kline":   "1704067200000,1,1,1,1,1,1704153599999,1,1,1,1,0\n",
		"binance-funding": "1704067200000,8,0.0001\n",
	}
	for format, body := range inputs {
		dir := t.TempDir()
		in, out := filepath.Join(dir, "in.csv"), filepath.Join(dir, "out.jsonl")
		if err := os.WriteFile(in, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, market := range [][]string{nil, {"--market=US"}, {"--market=KRX_ETF"}} {
			rc, stderr := runCapturingStderr(t, append([]string{"import", "--format=" + format, "--input=" + in, "--output=" + out, "--symbol=BTCUSDT"}, market...)...)
			if rc != 1 || !strings.Contains(stderr, "CRYPTO_SPOT or CRYPTO_PERP") {
				t.Errorf("%s with %v exit=%d, want 1 naming the crypto markets:\n%s", format, market, rc, stderr)
			}
			wp6AssertAbsent(t, out)
		}
	}
}
