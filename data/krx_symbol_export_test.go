package data

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
)

func TestImportRefusesAKRXBarWhoseSymbolNoCommandCanRead(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.csv")
	if err := os.WriteFile(in, []byte("date,open,high,low,close,volume\n2024-01-02,100,100,100,100,1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, market := range everyMarket {
		for symbol, readable := range map[string]bool{"005930": true, "0098F0": true, "AAPL": !instrument.IsKRXExchangeMarket(market)} {
			out := filepath.Join(dir, marketName(t, market)+symbol+".jsonl")
			_, err := ImportOHLCVCSV(in, out, symbol, market)
			if readable != (err == nil) || !readable && !errors.Is(err, opendart.ErrInvalidKRXSymbol) {
				t.Errorf("%s %s: err = %v", marketName(t, market), symbol, err)
			}
			if _, statErr := os.Stat(out); !readable && !errors.Is(statErr, fs.ErrNotExist) {
				t.Errorf("a refused import left %s", out)
			}
		}
	}
}
