package data

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/instrument"
)

func TestBinanceFilesNeedACryptoMarket(t *testing.T) {
	klines := klineCSV(time.Date(2024, time.March, 4, 0, 0, 0, 0, time.UTC), time.Hour, 2, time.Millisecond)
	inputs := map[BinanceCSVKind]string{BinanceKlines: klines, BinanceFunding: "1709510400000,8,0.0001\n"}
	for _, market := range append([]instrument.Market{0}, everyMarket...) {
		crypto := market == instrument.MarketCryptoSpot || market == instrument.MarketCryptoPerp
		if _, err := LoadBinanceVisionKlines(strings.NewReader(klines), "BTCUSDT", market); crypto != (err == nil) || !crypto && !errors.Is(err, instrument.ErrInvalidMarket) {
			t.Errorf("klines of market %d: err = %v", market, err)
		}
		for kind, csv := range inputs {
			dir := t.TempDir()
			in, out := filepath.Join(dir, "in.csv"), filepath.Join(dir, "out.jsonl")
			if err := os.WriteFile(in, []byte(csv), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := ImportBinanceVisionCSV(BinanceImportConfig{InputPath: in, OutputPath: out, Symbol: "BTCUSDT", Market: market, Kind: kind})
			if crypto != (err == nil) || !crypto && !errors.Is(err, instrument.ErrInvalidMarket) {
				t.Errorf("import of kind %d for market %d: err = %v", kind, market, err)
			}
			if _, statErr := os.Stat(out); !crypto && !errors.Is(statErr, fs.ErrNotExist) {
				t.Errorf("a refused import of kind %d for market %d left %s", kind, market, out)
			}
		}
	}
}
