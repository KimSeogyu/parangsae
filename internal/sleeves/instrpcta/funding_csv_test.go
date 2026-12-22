package instrpcta

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadFundingCSVRejectsMalformedNumbers(t *testing.T) {
	cases := []struct {
		name string
		row  string
	}{
		{name: "malformed mark price", row: "BTCUSDT,1766102400000,2025-12-19,0.0001000000,x"},
		{name: "malformed funding rate", row: "BTCUSDT,1766102400000,2025-12-19,x,88000.1000"},
		{name: "malformed funding time", row: "BTCUSDT,x,2025-12-19,0.0001000000,88000.1000"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "binance_funding_BTCUSDT.csv")
			body := "symbol,funding_time_ms,date,funding_rate,mark_price\n" + tc.row + "\n"
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatalf("write funding csv: %v", err)
			}
			pts, err := readFundingCSV(path, "BTCUSDT", false)
			if err == nil {
				t.Fatalf("malformed funding row must fail, got %+v", pts)
			}
		})
	}
}
